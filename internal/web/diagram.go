package web

import (
	"cmp"
	"fmt"
	"html/template"
	"slices"
	"strings"
)

// The flow diagram is laid out here and drawn as SVG by templates/_flow.html.
// Agents stand in columns, events flow from left to right. ts/diagram.ts only
// adds pan, zoom and highlighting.

// Sizes in SVG units, which are CSS pixels at the normal zoom.
const (
	boxW     = 216
	boxH     = 70
	gapX     = 72
	gapY     = 24
	dummyH   = 14 // room for a line that passes a column
	flowPad  = 14
	backOff  = 14 // a line against the flow joins this far below the middle
	nameCols = 25 // characters on one line of a name
)

type flowText struct {
	Y    int
	Text string
}

type flowNode struct {
	ID                int64
	Name, Kind, Words string
	URL, Class        string
	Mark              template.HTML
	X, Y, W, H        int
	TextX, MarkY      int
	StateX, StateY    int
	Lines             []flowText
}

type flowEdge struct {
	From, To int64
	D        string
	Control  bool
}

// flowLink is one line of the diagram in words.
type flowLink struct {
	From, To Ref
	Control  bool
}

type flowView struct {
	Width, Height int
	Nodes         []flowNode
	Edges         []flowEdge
	Links         []flowLink
	Alone         []Ref // agents without a line
	Control       bool  // there is a dashed line to explain
}

// flowEnd is an edge between two agents, by their index.
type flowEnd struct {
	from, to      int
	control, back bool
}

// flowItem is a box, or a dummy that carries a long line through a column.
type flowItem struct {
	node     int // -1 for a dummy
	layer    int
	up, down []*flowItem
	pos      int // place in its column
	top, h   int
}

func (it *flowItem) middle() int { return it.top + it.h/2 }

// layoutFlow places the agents. Links to agents that are not in rows are left
// out.
func (s *server) layoutFlow(rows []AgentRow, links []Link) *flowView {
	v := &flowView{}
	n := len(rows)
	index := make(map[int64]int, n)
	for i, a := range rows {
		index[a.ID] = i
	}

	var ends []*flowEnd
	var loops []*flowEnd
	seen := map[Link]bool{}
	linked := make([]bool, n)
	for _, l := range links {
		from, ok1 := index[l.From]
		to, ok2 := index[l.To]
		if !ok1 || !ok2 || seen[l] {
			continue
		}
		seen[l] = true
		v.Links = append(v.Links, flowLink{Ref{l.From, rows[from].Name}, Ref{l.To, rows[to].Name}, l.Control})
		v.Control = v.Control || l.Control
		e := &flowEnd{from: from, to: to, control: l.Control}
		linked[from], linked[to] = true, true
		if from == to {
			loops = append(loops, e)
			continue
		}
		ends = append(ends, e)
	}
	slices.SortStableFunc(v.Links, func(a, b flowLink) int {
		return cmp.Compare(strings.ToLower(a.From.Name), strings.ToLower(b.From.Name))
	})

	items, chains, columns := arrange(linked, ends, boxH)
	height := placeColumns(columns, gapY)

	left := func(l int) int { return flowPad + l*(boxW+gapX) }
	at := make([][2]int, n) // top left corner of every box
	for u, it := range items {
		if it != nil {
			at[u] = [2]int{left(it.layer), flowPad + it.top}
		}
	}
	// Agents without a line stand in a grid below the rest.
	perRow := min(max(len(columns), 3), 5)
	gridTop := flowPad
	if height > 0 {
		gridTop += height + gapY + 12
	}
	alone := 0
	for u := range n {
		if linked[u] {
			continue
		}
		at[u] = [2]int{left(alone % perRow), gridTop + alone/perRow*(boxH+gapY)}
		v.Alone = append(v.Alone, Ref{rows[u].ID, rows[u].Name})
		alone++
	}

	for i, e := range ends {
		off := 0
		switch {
		case e.back:
			off = backOff
		case e.control:
			off = -backOff
		}
		chain := chains[i]
		var d strings.Builder
		x, y := left(chain[0].layer)+boxW, flowPad+chain[0].middle()+off
		points := [][4]int{} // x, y of the entry and x, y of the exit
		points = append(points, [4]int{x, y, x, y})
		for _, it := range chain[1 : len(chain)-1] {
			dy := flowPad + it.middle()
			points = append(points, [4]int{left(it.layer), dy, left(it.layer) + boxW, dy})
		}
		last := chain[len(chain)-1]
		x, y = left(last.layer), flowPad+last.middle()+off
		points = append(points, [4]int{x, y, x, y})
		if e.back { // draw from the right so that the arrow points back
			slices.Reverse(points)
			for k := range points {
				points[k] = [4]int{points[k][2], points[k][3], points[k][0], points[k][1]}
			}
		}
		fmt.Fprintf(&d, "M%d %d", points[0][2], points[0][3])
		for k := 1; k < len(points); k++ {
			x1, y1, x2, y2 := points[k-1][2], points[k-1][3], points[k][0], points[k][1]
			mid := (x1 + x2) / 2
			fmt.Fprintf(&d, "C%d %d %d %d %d %d", mid, y1, mid, y2, x2, y2)
			if k < len(points)-1 {
				fmt.Fprintf(&d, "H%d", points[k][2])
			}
		}
		v.Edges = append(v.Edges, flowEdge{rows[e.from].ID, rows[e.to].ID, d.String(), e.control})
	}
	for _, e := range loops {
		x, y := at[e.from][0]+boxW, at[e.from][1]+boxH
		d := fmt.Sprintf("M%d %dC%d %d %d %d %d %d", x-60, y, x-60, y+24, x-20, y+24, x-20, y)
		v.Edges = append(v.Edges, flowEdge{rows[e.from].ID, rows[e.from].ID, d, e.control})
	}

	for u, a := range rows {
		x, y := at[u][0], at[u][1]
		node := flowNode{
			ID: a.ID, Name: a.Name, Kind: kindWords(a.Type), Words: s.stateWords(a), URL: agentURL(a.ID),
			Class: string(a.State), Mark: stateMark(a), X: x, Y: y, W: boxW, H: boxH,
			TextX: x + 12, MarkY: y + 49, StateX: x + 28, StateY: y + 58,
		}
		lines := wrapName(a.Name, nameCols)
		top := y + 22
		if len(lines) == 1 {
			top = y + 30
		}
		for i, t := range lines {
			node.Lines = append(node.Lines, flowText{top + i*17, t})
		}
		v.Nodes = append(v.Nodes, node)
		v.Width = max(v.Width, x+boxW+flowPad)
		v.Height = max(v.Height, y+boxH+flowPad+18) // 18 for a line to itself
	}
	return v
}

// arrange puts the linked agents, by their index, into columns so that events
// flow from left to right with few crossings. Each agent is h high. A line that
// closes a loop gets back set. chains holds, for every line, what it passes from
// its left end to its right end.
func arrange(linked []bool, ends []*flowEnd, h int) (items []*flowItem, chains, columns [][]*flowItem) {
	n := len(linked)
	out := make([][]*flowEnd, n)
	indegree := make([]int, n)
	for _, e := range ends {
		out[e.from] = append(out[e.from], e)
		indegree[e.to]++
	}

	// Depth-first search, from the agents that nothing feeds first. A line back
	// to an agent on the current path closes a loop and is turned around.
	const unseen, open, closed = 0, 1, 2
	state := make([]byte, n)
	order := make([]int, 0, n)
	var visit func(int)
	visit = func(u int) {
		state[u] = open
		for _, e := range out[u] {
			switch state[e.to] {
			case unseen:
				visit(e.to)
			case open:
				e.back = true
			}
		}
		state[u] = closed
		order = append(order, u)
	}
	for u := range n {
		if indegree[u] == 0 && state[u] == unseen {
			visit(u)
		}
	}
	for u := range n {
		if state[u] == unseen {
			visit(u)
		}
	}
	slices.Reverse(order) // now every line, once turned, points forward

	ahead := make([][]int, n)
	behind := make([]int, n)
	for _, e := range ends {
		lo, hi := e.from, e.to
		if e.back {
			lo, hi = hi, lo
		}
		ahead[lo] = append(ahead[lo], hi)
		behind[hi]++
	}
	// Longest path, then pull each start close to what it feeds.
	layer := make([]int, n)
	for _, u := range order {
		for _, w := range ahead[u] {
			layer[w] = max(layer[w], layer[u]+1)
		}
	}
	for _, u := range slices.Backward(order) {
		if behind[u] > 0 || len(ahead[u]) == 0 {
			continue
		}
		nearest := layer[ahead[u][0]]
		for _, w := range ahead[u] {
			nearest = min(nearest, layer[w])
		}
		layer[u] = nearest - 1
	}

	add := func(it *flowItem) {
		for len(columns) <= it.layer {
			columns = append(columns, nil)
		}
		it.pos = len(columns[it.layer])
		columns[it.layer] = append(columns[it.layer], it)
	}
	items = make([]*flowItem, n)
	for _, u := range order {
		if linked[u] {
			items[u] = &flowItem{node: u, layer: layer[u], h: h}
			add(items[u])
		}
	}
	chains = make([][]*flowItem, len(ends))
	for i, e := range ends {
		lo, hi := items[e.from], items[e.to]
		if e.back {
			lo, hi = hi, lo
		}
		chain := []*flowItem{lo}
		for l := lo.layer + 1; l < hi.layer; l++ {
			d := &flowItem{node: -1, layer: l, h: dummyH}
			add(d)
			chain = append(chain, d)
		}
		chain = append(chain, hi)
		for k := 1; k < len(chain); k++ {
			chain[k-1].down = append(chain[k-1].down, chain[k])
			chain[k].up = append(chain[k].up, chain[k-1])
		}
		chains[i] = chain
	}

	orderColumns(columns)
	return items, chains, columns
}

// orderColumns reduces crossings: each column is sorted by the average place of
// the neighbours in the column before it, forwards and backwards a few times.
func orderColumns(columns [][]*flowItem) {
	sweep := func(column []*flowItem, neighbours func(*flowItem) []*flowItem) {
		weight := make(map[*flowItem]float64, len(column))
		for _, it := range column {
			near := neighbours(it)
			if len(near) == 0 {
				weight[it] = float64(it.pos)
				continue
			}
			sum := 0
			for _, o := range near {
				sum += o.pos
			}
			weight[it] = float64(sum) / float64(len(near))
		}
		slices.SortStableFunc(column, func(a, b *flowItem) int { return cmp.Compare(weight[a], weight[b]) })
		for i, it := range column {
			it.pos = i
		}
	}
	for range 4 {
		for i := 1; i < len(columns); i++ {
			sweep(columns[i], func(it *flowItem) []*flowItem { return it.up })
		}
		for i := len(columns) - 2; i >= 0; i-- {
			sweep(columns[i], func(it *flowItem) []*flowItem { return it.down })
		}
	}
}

// placeColumns sets the height of every item near that of its neighbours
// without changing the order, at least gap apart, and returns the height of the whole.
func placeColumns(columns [][]*flowItem, gap int) int {
	for _, column := range columns {
		y := 0
		for _, it := range column {
			it.top = y
			y += it.h + gap
		}
	}
	settle := func(column []*flowItem, neighbours func(*flowItem) []*flowItem) {
		bottom, off, count := 0, 0, 0
		for i, it := range column {
			want, near := it.top, neighbours(it)
			if len(near) > 0 {
				sum := 0
				for _, o := range near {
					sum += o.middle()
				}
				want = sum/len(near) - it.h/2
			}
			it.top = want
			if i > 0 {
				it.top = max(want, bottom+gap)
			}
			bottom = it.top + it.h
			if len(near) > 0 {
				off += it.top - want
				count++
			}
		}
		if count > 0 {
			for _, it := range column {
				it.top -= off / count
			}
		}
	}
	for range 3 {
		for i := 1; i < len(columns); i++ {
			settle(columns[i], func(it *flowItem) []*flowItem { return it.up })
		}
		for i := len(columns) - 2; i >= 0; i-- {
			settle(columns[i], func(it *flowItem) []*flowItem { return it.down })
		}
	}
	lowest, highest, first := 0, 0, true
	for _, column := range columns {
		for _, it := range column {
			if first || it.top < lowest {
				lowest = it.top
			}
			if first || it.top+it.h > highest {
				highest = it.top + it.h
			}
			first = false
		}
	}
	for _, column := range columns {
		for _, it := range column {
			it.top -= lowest
		}
	}
	return highest - lowest
}

// wrapName breaks a name into one or two lines of about n characters.
func wrapName(name string, n int) []string {
	r := []rune(strings.Join(strings.Fields(name), " "))
	if len(r) <= n {
		return []string{string(r)}
	}
	at := n
	for i := n; i > n/2; i-- {
		if r[i] == ' ' {
			at = i
			break
		}
	}
	first, rest := strings.TrimSpace(string(r[:at])), []rune(strings.TrimSpace(string(r[at:])))
	if len(rest) > n {
		rest = append(rest[:n-1], '…')
	}
	return []string{first, string(rest)}
}
