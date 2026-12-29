package web

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestFlowOrder(t *testing.T) {
	rows := []AgentRow{{ID: 1}, {ID: 2}, {ID: 3}, {ID: 4}, {ID: 5}}
	for name, c := range map[string]struct {
		links []Link
		want  []int
	}{
		"no links":            {nil, []int{0, 1, 2, 3, 4}},
		"after all its feeds": {[]Link{{From: 1, To: 2}, {From: 3, To: 4}, {From: 4, To: 2}}, []int{0, 2, 3, 1, 4}},
		"a loop":              {[]Link{{From: 2, To: 3}, {From: 3, To: 2}, {From: 3, To: 3}}, []int{0, 1, 2, 3, 4}},
		"control is no flow":  {[]Link{{From: 5, To: 1, Control: true}}, []int{0, 1, 2, 3, 4}},
		"not in the list":     {[]Link{{From: 9, To: 1}, {From: 5, To: 9}}, []int{0, 1, 2, 3, 4}},
	} {
		if got := flowOrder(rows, c.links); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, not %v", name, got, c.want)
		}
	}
}

func TestBoardShowsEachAgentOnce(t *testing.T) {
	news, jobs := Ref{ID: 1, Name: "News"}, Ref{ID: 2, Name: "Jobs"}
	rows := []AgentRow{{ID: 1, Name: "Both"}, {ID: 2, Name: "Job board"}, {ID: 3, Name: "Lone"}}
	in := map[int64][]Ref{1: {news, jobs}, 2: {jobs}}
	slots := map[int64][]RunSlot{
		1: {{Slot: 0, Runs: 2, Created: 5}, {Slot: 1, Runs: 1}},
		2: {{Slot: 47, Runs: 3, Failed: 3}},
	}
	from := time.Date(2026, 5, 1, 9, 30, 0, 0, time.UTC)
	b := newBoard(rows, nil, []ScenarioRow{{ID: 1, Name: "News"}, {ID: 2, Name: "Jobs"}, {ID: 3, Name: "Empty"}}, in, slots, from)
	if len(b.Groups) != 3 || b.Groups[0].Name != "News" || b.Groups[1].Name != "Jobs" || b.Groups[2].Name != "On their own" {
		t.Fatalf("groups %+v", b.Groups)
	}
	seen := 0
	for _, g := range b.Groups {
		seen += len(g.Rows)
	}
	first := b.Groups[0].Rows[0]
	if seen != 3 || len(first.Others) != 1 || first.Others[0] != jobs {
		t.Errorf("%d rows, the first is also in %v", seen, first.Others)
	}
	// Events, a run without one and failures differ in place and height.
	if s := first.Strip; !strings.HasPrefix(s.Made, "M1 3h8v24") || s.None != "M11 23h8v4h-8z" || s.Failed != "" || s.Words != "3 runs in 24 hours, 5 events made" {
		t.Errorf("strip %+v", s)
	}
	if s := b.Groups[1].Rows[0].Strip; s.Made+s.None != "" || s.Failed != "M471 29h8v8h-8z" || !strings.Contains(s.Words, "3 failed") {
		t.Errorf("failed strip %+v", s)
	}
	if !slices.Equal(b.Hours, []string{"09:30", "15:30", "21:30", "03:30", "now"}) {
		t.Errorf("hours %v", b.Hours)
	}
}

func TestMiniFlowFits(t *testing.T) {
	var rows []AgentRow
	var fan, chain []Link
	for i := range int64(40) {
		rows = append(rows, AgentRow{ID: i + 1, Type: "RssAgent", State: Working})
		if i > 0 {
			fan = append(fan, Link{From: 1, To: i + 1})
			chain = append(chain, Link{From: i, To: i + 1})
		}
	}
	loop := []Link{{From: 1, To: 2}, {From: 2, To: 1}}
	for name, links := range map[string][]Link{"alone": nil, "fan": fan, "chain": chain, "loop": loop} {
		for _, n := range []int{1, 2, 5, 40} {
			some := rows[:n]
			f := layoutMini(some, links, flowOrder(some, links))
			if f == nil || len(f.Discs) == 0 || len(f.Discs)+f.More != n {
				t.Fatalf("%s of %d: %+v", name, n, f)
			}
			for _, d := range f.Discs {
				if d.X < miniR || d.X+miniR > f.Width || d.Y < miniR || d.Y+miniR > f.Height || f.Width > miniWidth+2 {
					t.Errorf("%s of %d: a disc at %d, %d of %dx%d", name, n, d.X, d.Y, f.Width, f.Height)
				}
			}
		}
	}
}

func TestDiagramShowsEveryAgent(t *testing.T) {
	in := mapInput{}
	for i := range int64(60) {
		in.rows = append(in.rows, AgentRow{ID: i + 1, Name: "Agent", Type: "RssAgent", State: Working})
		if i%6 != 5 && i < 48 {
			in.links = append(in.links, Link{From: i + 1, To: i + 2})
		}
	}
	in.links = append(in.links, Link{From: 7, To: 7})
	f := (&server{backend: zoned{}}).layoutFlow(in)
	at := map[[2]int]bool{}
	for _, n := range f.Map.Nodes {
		if n.X-n.R < 0 || n.X+n.R > f.Map.Width || n.Y-n.R < 0 || n.SubY > f.Map.Height || at[[2]int{n.X, n.Y}] {
			t.Errorf("agent %d at %d, %d of %dx%d", n.ID, n.X, n.Y, f.Map.Width, f.Map.Height)
		}
		at[[2]int{n.X, n.Y}] = true
	}
	if len(f.Map.Nodes) != 60 || len(f.Map.Edges) != len(in.links) || len(f.Links) != len(in.links) || len(f.Alone) != 12 {
		t.Errorf("%d agents, %d lines of %d, %d alone", len(f.Map.Nodes), len(f.Map.Edges), len(in.links), len(f.Alone))
	}
}

func TestEventsByDay(t *testing.T) {
	zone := time.FixedZone("here", 2*3600)
	now := time.Date(2026, 1, 2, 1, 0, 0, 0, zone)
	at := func(back time.Duration) EventRow { return EventRow{At: now.Add(-back)} }
	days := byDay([]EventRow{at(0), at(30 * time.Minute), at(2 * time.Hour), at(30 * time.Hour)}, now, zone)
	if len(days) != 3 || days[0].Name != "Today" || len(days[0].Rows) != 2 || days[1].Name != "Yesterday" || days[2].Name != "Wednesday, 31 December 2025" {
		t.Errorf("%+v", days)
	}
}
