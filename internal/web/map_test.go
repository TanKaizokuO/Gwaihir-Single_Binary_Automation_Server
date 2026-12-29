package web

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// zoned is a backend that only knows its time zone.
type zoned struct{ Backend }

func (zoned) Zone() *time.Location { return time.UTC }

func mapOf(agents int, links ...Link) *mapView {
	in := mapInput{links: links}
	for i := range agents {
		in.rows = append(in.rows, AgentRow{ID: int64(i + 1), Name: fmt.Sprintf("Agent with a long name, number %d", i+1), Type: "RssAgent", State: Working, Events24h: i})
	}
	return (&server{backend: zoned{}}).layoutMap(in)
}

func TestMapFits(t *testing.T) {
	var fan, chains []Link
	for i := range int64(11) {
		fan = append(fan, Link{From: 1, To: i + 2})
	}
	for i := range int64(60) {
		if i%4 != 3 {
			chains = append(chains, Link{From: i + 1, To: i + 2})
		}
	}
	for _, c := range []struct {
		name   string
		agents int
		links  []Link
	}{
		{"one", 1, nil},
		{"chain", 4, chains[:3]},
		{"loop", 3, []Link{{From: 1, To: 2}, {From: 2, To: 3}, {From: 3, To: 1}, {From: 2, To: 2}}},
		{"five into one", 6, []Link{{From: 1, To: 6}, {From: 2, To: 6}, {From: 3, To: 6}, {From: 4, To: 6}, {From: 5, To: 6}}},
		{"fan", 12, fan},
		{"alone", 60, nil},
		{"sixty", 60, chains},
	} {
		t.Run(c.name, func(t *testing.T) {
			v := mapOf(c.agents, c.links...)
			if len(v.Nodes)+v.Hidden != c.agents || len(v.Nodes) == 0 || len(v.Nodes) > mapMost {
				t.Fatalf("%d agents shown and %d left out, of %d", len(v.Nodes), v.Hidden, c.agents)
			}
			if v.Height > mapTaller || v.Hidden > 0 && v.Height > mapTall {
				t.Errorf("height %d", v.Height)
			}
			shown := map[int64]bool{}
			for i, a := range v.Nodes {
				shown[a.ID] = true
				if a.X-a.R < 0 || a.X+a.R > v.Width || a.Y-a.R < 0 || a.SubY > v.Height {
					t.Errorf("%s stands at %d, %d, outside %dx%d", a.Name, a.X, a.Y, v.Width, v.Height)
				}
				for _, b := range v.Nodes[:i] {
					if dx, dy := a.X-b.X, a.Y-b.Y; dx*dx+dy*dy < (a.R+b.R)*(a.R+b.R) {
						t.Errorf("%s and %s overlap", a.Name, b.Name)
					}
				}
			}
			// The list for phones has every agent of the map once.
			listed := map[int64]int{}
			var walk func(steps []*mapStep)
			walk = func(steps []*mapStep) {
				for _, s := range steps {
					listed[s.ID]++
					walk(s.Next)
				}
			}
			for _, g := range v.Groups {
				walk(g.Steps)
			}
			for id := range shown {
				if listed[id] != 1 {
					t.Errorf("agent %d is %d times in the list", id, listed[id])
				}
			}
			if len(listed) != len(shown) {
				t.Errorf("%d agents in the list, %d on the map", len(listed), len(shown))
			}
		})
	}
}

// A large map keeps chains whole, and never leaves out one that fails.
func TestMapKeepsWhatMatters(t *testing.T) {
	in := mapInput{}
	for i := range 60 {
		in.rows = append(in.rows, AgentRow{ID: int64(i + 1), Name: fmt.Sprint("Agent ", i+1), State: Working, Events24h: 100 - i})
		if i%4 != 3 {
			in.links = append(in.links, Link{From: int64(i + 1), To: int64(i + 2)})
		}
	}
	in.rows[57].State = Failing
	v := (&server{backend: zoned{}}).layoutMap(in)
	shown := map[int64]bool{}
	for _, a := range v.Nodes {
		shown[a.ID] = true
	}
	if !shown[58] {
		t.Error("the failing agent is not on the map")
	}
	for _, l := range in.links {
		if shown[l.From] != shown[l.To] {
			t.Errorf("the map cuts the link from %d to %d", l.From, l.To)
		}
	}
}

func TestTerrain(t *testing.T) {
	s := &server{}
	get := func(url string) (*httptest.ResponseRecorder, error) {
		w := httptest.NewRecorder()
		return w, s.terrain(w, httptest.NewRequest("GET", url, nil))
	}
	w, err := get(mapOf(18).Terrain)
	if err != nil || !strings.HasPrefix(w.Body.String(), "<svg") || !strings.Contains(w.Header().Get("Cache-Control"), "immutable") {
		t.Errorf("terrain: %v, %.60s", err, w.Body)
	}
	for _, url := range []string{
		"/terrain.svg", "/terrain.svg?w=99999&h=400", "/terrain.svg?w=400&h=-1", "/terrain.svg?w=400&h=400&at=1.2",
		"/terrain.svg?w=400&h=400&at=1.2.x", "/terrain.svg?w=400&h=400&at=9999999.2.3",
		"/terrain.svg?w=400&h=400&at=" + strings.Repeat("1.2.3-", 500) + "1.2.3",
	} {
		if _, err := get(url); err != ErrNotFound {
			t.Errorf("%.60s: %v", url, err)
		}
	}
}
