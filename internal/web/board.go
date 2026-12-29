package web

import (
	"cmp"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The day board: a table of agents, each with a strip of its runs in the last
// 24 hours, below the name of their scenario. The agents page and the page of a
// scenario show it. templates/_board.html draws it.

type board struct {
	Groups []boardGroup
	Hours  []string // four times and "now", under which the strips stand
	// What the legend has to explain.
	Made, None, Failed bool
}

type boardGroup struct {
	Name, URL string // "" for a board without groups
	Tag       tagView
	Rows      []boardRow
}

type boardRow struct {
	AgentRow
	Strip  runStrip
	Others []Ref // more scenarios it is in
}

// runStrip is a row of bars, one for each half hour. Each kind of bar is one path,
// which keeps a page of many agents small.
type runStrip struct {
	Made, None, Failed string
	Words              string
}

// The strip is 480 wide, 10 for each half hour.
const (
	stripLine = 27 // where the bars stand
	stripHigh = 24 // the tallest bar
)

func (s *server) loadBoard(r *http.Request, rows []AgentRow, links []Link, scenarios []ScenarioRow, in map[int64][]Ref) (*board, error) {
	from := time.Now().Add(-24 * time.Hour)
	slots, err := s.backend.RunHistories(r.Context(), from, historySlot)
	if err != nil {
		return nil, err
	}
	return newBoard(rows, links, scenarios, in, slots, from.In(s.zone())), nil
}

// newBoard groups the agents by the first of their scenarios, in the order of
// scenarios. Without scenarios there is one group. Within a group the agents
// stand in the order in which events pass them.
func newBoard(rows []AgentRow, links []Link, scenarios []ScenarioRow, in map[int64][]Ref, slots map[int64][]RunSlot, from time.Time) *board {
	b := &board{Hours: dayHours(from)}
	most := 0
	for _, a := range rows {
		for _, x := range slots[a.ID] {
			most = max(most, x.Created)
		}
	}
	group := make(map[int64]int, len(scenarios))
	for i, sc := range scenarios {
		group[sc.ID] = i
		b.Groups = append(b.Groups, boardGroup{Name: sc.Name, URL: scenarioURL(sc.ID), Tag: tagOf(sc.Name, sc.Colours)})
	}
	alone := len(scenarios)
	b.Groups = append(b.Groups, boardGroup{})
	for _, a := range rows {
		row := boardRow{AgentRow: a, Strip: drawStrip(slots[a.ID], most)}
		b.Made = b.Made || row.Strip.Made != ""
		b.None = b.None || row.Strip.None != ""
		b.Failed = b.Failed || row.Strip.Failed != ""
		at := alone
		if len(scenarios) > 0 {
			for k, sc := range in[row.ID] {
				if g, ok := group[sc.ID]; k == 0 && ok {
					at = g
				} else {
					row.Others = append(row.Others, sc)
				}
			}
		}
		b.Groups[at].Rows = append(b.Groups[at].Rows, row)
	}
	b.Groups = slices.DeleteFunc(b.Groups, func(g boardGroup) bool { return len(g.Rows) == 0 })
	for i, g := range b.Groups {
		agents := make([]AgentRow, len(g.Rows))
		for k, row := range g.Rows {
			agents[k] = row.AgentRow
		}
		ordered := make([]boardRow, 0, len(g.Rows))
		for _, k := range flowOrder(agents, links) {
			ordered = append(ordered, g.Rows[k])
		}
		b.Groups[i].Rows = ordered
	}
	if n := len(b.Groups); n > 1 && b.Groups[n-1].URL == "" {
		b.Groups[n-1].Name = "On their own"
		b.Groups[n-1].Tag = tagView{Name: "On their own"}
	}
	return b
}

// dayHours are the times below a chart of 24 hours.
func dayHours(from time.Time) []string {
	hours := make([]string, 5)
	for i := range hours {
		hours[i] = from.Add(time.Duration(i) * 6 * time.Hour).Format("15:04")
	}
	hours[4] = "now"
	return hours
}

// drawStrip draws the runs of one agent. Bars go up for new events, low bars mean
// a run without one, and failed runs hang below the line, so that no meaning
// depends on colour. most is the largest number of events in any bar of the board.
func drawStrip(slots []RunSlot, most int) runStrip {
	var made, none, failed strings.Builder
	bar := func(b *strings.Builder, slot, y, h int) {
		b.WriteByte('M')
		b.WriteString(strconv.Itoa(min(max(slot, 0), 47)*10 + 1))
		b.WriteByte(' ')
		b.WriteString(strconv.Itoa(y))
		b.WriteString("h8v")
		b.WriteString(strconv.Itoa(h))
		b.WriteString("h-8z")
	}
	var sum RunSlot
	for _, x := range slots {
		sum.Runs, sum.Failed, sum.Created = sum.Runs+x.Runs, sum.Failed+x.Failed, sum.Created+x.Created
		if x.Created > 0 {
			tall := 7 + int(math.Round((stripHigh-7)*math.Log1p(float64(x.Created))/math.Log1p(float64(max(most, x.Created)))))
			bar(&made, x.Slot, stripLine-tall, tall)
		} else if x.Runs > x.Failed {
			bar(&none, x.Slot, stripLine-4, 4)
		}
		if x.Failed > 0 {
			bar(&failed, x.Slot, stripLine+2, 8)
		}
	}
	words := "No runs in 24 hours"
	if sum.Runs > 0 {
		words = plural(sum.Runs, "run") + " in 24 hours, "
		if sum.Failed > 0 {
			words += number(sum.Failed) + " failed, "
		}
		words += plural(sum.Created, "event") + " made"
	}
	return runStrip{made.String(), none.String(), failed.String(), words}
}

// flowOrder returns the indexes of the agents so that those that events pass one
// after the other stand together, each after all that feed it unless they are in a
// loop. Otherwise the order of the rows stays.
func flowOrder(rows []AgentRow, links []Link) []int {
	joined, _ := mapInput{rows: rows, links: links}.join()
	next := make([][]int, len(rows))
	waits := make([]int, len(rows)) // for so many that feed it
	for _, l := range joined {
		if l.control || l.from == l.to {
			continue
		}
		next[l.from] = append(next[l.from], l.to)
		waits[l.to]++
	}
	order := make([]int, 0, len(rows))
	done := make([]bool, len(rows))
	var walk func(int)
	walk = func(i int) {
		if done[i] {
			return
		}
		done[i] = true
		order = append(order, i)
		slices.Sort(next[i])
		for _, j := range next[i] {
			if waits[j]--; waits[j] == 0 {
				walk(j)
			}
		}
	}
	for _, starts := range [2]bool{true, false} { // a loop has no start
		for i := range rows {
			if !starts || waits[i] == 0 && len(next[i]) > 0 {
				walk(i)
			}
		}
	}
	return order
}

// ---- A small flow, for the card of a scenario ----

type miniFlow struct {
	Width, Height int
	Lines         []miniLine
	Discs         []miniDisc
	More          int // agents left out
}

type miniLine struct{ Class, D string }

type miniDisc struct {
	X, Y        int
	Class, Icon string
}

const (
	miniR       = 18
	miniStep    = 88 // between columns, if they are few
	miniWidth   = 340
	miniColumns = 5
	miniRows    = 3
	miniMost    = 12
)

// layoutMini draws the agents of a scenario as signs only. order is that of
// flowOrder; what does not fit is left out from its end.
func layoutMini(rows []AgentRow, links []Link, order []int) *miniFlow {
	joined, _ := mapInput{rows: rows, links: links}.join()
	for n := min(len(order), miniMost); n > 0; n-- {
		if f := drawMini(rows, joined, order[:n]); f != nil {
			f.More = len(rows) - n
			return f
		}
	}
	return nil
}

// drawMini returns nil if the agents need too much room.
func drawMini(rows []AgentRow, links []mapLink, list []int) *miniFlow {
	at := make(map[int]int, len(list))
	for i, a := range list {
		at[a] = i
	}
	linked := make([]bool, len(list))
	var ends []*flowEnd
	for _, l := range links {
		from, ok1 := at[l.from]
		to, ok2 := at[l.to]
		if ok1 && ok2 && from != to {
			linked[from], linked[to] = true, true
			ends = append(ends, &flowEnd{from: from, to: to, control: l.control})
		}
	}
	items, chains, columns := arrange(linked, ends, 2*miniR)
	high := 0
	if len(columns) > 0 {
		high = placeColumns(columns, 10)
	}
	const room = miniRows*2*miniR + (miniRows-1)*10
	if high > room {
		return nil
	}
	// Agents without a line stand behind the others.
	var alone []int
	for i, l := range linked {
		if !l {
			alone = append(alone, i)
		}
	}
	deep := miniRows
	if len(columns)+len(alone) <= miniColumns {
		deep = 1
	}
	wide := len(columns) + (len(alone)+deep-1)/deep
	if wide > miniColumns {
		return nil
	}
	if len(alone) > 0 {
		k := min(deep, len(alone))
		high = max(high, k*2*miniR+(k-1)*10)
	}
	top := 3
	for _, e := range ends {
		if e.back {
			top = 20
		}
	}
	step := min(miniStep, (miniWidth-2*miniR-6)/max(wide-1, 1))
	x := func(layer int) int { return miniR + 3 + layer*step }
	f := &miniFlow{Width: x(wide-1) + miniR + 3, Height: top + high + 3}
	place := func(i, px, py int) {
		a := rows[list[i]]
		f.Discs = append(f.Discs, miniDisc{px, py, string(a.State), iconName(a.Type)})
	}
	for i, it := range items {
		if it != nil {
			place(i, x(it.layer), top+it.middle())
		}
	}
	for k, i := range alone {
		inColumn := min(deep, len(alone)-k/deep*deep)
		tall := inColumn*2*miniR + (inColumn-1)*10
		place(i, x(len(columns)+k/deep), top+(high-tall)/2+(k%deep)*(2*miniR+10)+miniR)
	}
	for i, e := range ends {
		var d strings.Builder
		a, b := items[e.from], items[e.to]
		if e.back {
			d.WriteString(curvePath(x(a.layer)-4, top+a.middle()-miniR, x(b.layer)+4, top+b.middle()-miniR, -18))
		} else {
			chain := chains[i]
			from := curveEnd{x(chain[0].layer) + miniR, top + chain[0].middle()}
			for k, it := range chain[1:] {
				to := curveEnd{x(it.layer), top + it.middle()}
				if k == len(chain)-2 {
					to.x -= miniR
				}
				c := from.to(to)
				if k == 0 {
					d.WriteString("M" + strconv.Itoa(c[0].x) + " " + strconv.Itoa(c[0].y))
				}
				d.WriteByte('C')
				for j, p := range c[1:] {
					if j > 0 {
						d.WriteByte(' ')
					}
					d.WriteString(strconv.Itoa(p.x) + " " + strconv.Itoa(p.y))
				}
				from = to
			}
		}
		f.Lines = append(f.Lines, miniLine{linkLine(rows[list[e.from]], rows[list[e.to]], e.control).Class, d.String()})
	}
	return f
}

// curvePath is an arc from a point to another, bent by rise.
func curvePath(x1, y1, x2, y2, rise int) string {
	n := strconv.Itoa
	return "M" + n(x1) + " " + n(y1) + "C" + n(x1) + " " + n(y1+rise) + " " + n(x2) + " " + n(y2+rise) + " " + n(x2) + " " + n(y2)
}

// ---- Events by day ----

type eventDay struct {
	Name string
	Rows []EventRow
}

// byDay parts a list of events, newest first, at midnight.
func byDay(rows []EventRow, now time.Time, zone *time.Location) []eventDay {
	var days []eventDay
	now = now.In(zone)
	today, yesterday := now.Format(time.DateOnly), now.AddDate(0, 0, -1).Format(time.DateOnly)
	last := ""
	for _, e := range rows {
		t := e.At.In(zone)
		if day := t.Format(time.DateOnly); day != last {
			name := t.Format("Monday, 2 January")
			switch {
			case day == today:
				name = "Today"
			case day == yesterday:
				name = "Yesterday"
			case t.Year() != now.Year():
				name = t.Format("Monday, 2 January 2006")
			}
			days = append(days, eventDay{Name: name})
			last = day
		}
		d := &days[len(days)-1]
		d.Rows = append(d.Rows, e)
	}
	return days
}

// ---- The cards of the scenarios ----

type scenarioCard struct {
	ScenarioRow
	Tag     tagView
	Flow    *miniFlow
	Names   []string   // the first few agents
	Members []AgentRow // the first agents, in the order of the flow
	More    int        // than Names
	Rest    int        // than Members
	States  []stateCount
	LastRun time.Time
}

func newCard(sc ScenarioRow, members []AgentRow, links []Link) scenarioCard {
	order := flowOrder(members, links)
	c := scenarioCard{ScenarioRow: sc, Tag: tagOf(sc.Name, sc.Colours), States: countStates(members), Flow: layoutMini(members, links, order)}
	for _, i := range order {
		a := members[i]
		if len(c.Names) < 4 {
			c.Names = append(c.Names, a.Name)
		}
		if len(c.Members) < 8 {
			c.Members = append(c.Members, a)
		}
		if a.LastRun.After(c.LastRun) {
			c.LastRun = a.LastRun
		}
	}
	c.More, c.Rest = len(members)-len(c.Names), len(members)-len(c.Members)
	return c
}

// sortCards puts scenarios that need a look first; the others keep their order.
func sortCards(cards []scenarioCard) {
	slices.SortStableFunc(cards, func(a, b scenarioCard) int { return cmp.Compare(min(b.Failing, 1), min(a.Failing, 1)) })
}
