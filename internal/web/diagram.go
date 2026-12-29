package web

import (
	"cmp"
	"slices"
	"strings"
)

// The flow diagram shows every agent on a map like that of Home. This file also
// puts agents into columns, for all maps. ts/diagram.ts only adds pan, zoom and
// highlighting.

const dummyH = 14 // room for a line that passes a column

type flowText struct {
	Y    int
	Text string
}

// flowLink is one line of the diagram in words.
type flowLink struct {
	From, To Ref
	Control  bool
}

type flowView struct {
	Map   *mapView
	Links []flowLink
	Alone []Ref // agents without a line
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

// layoutFlow places the agents and names their links. Links to agents that are
// not in rows are left out.
func (s *server) layoutFlow(in mapInput) *flowView {
	v := &flowView{Map: s.layoutAll(in)}
	v.Map.Zoom, v.Map.Wide = true, v.Map.Width
	links, near := in.join()
	for _, l := range links {
		from, to := in.rows[l.from], in.rows[l.to]
		v.Links = append(v.Links, flowLink{Ref{from.ID, from.Name}, Ref{to.ID, to.Name}, l.control})
	}
	slices.SortStableFunc(v.Links, func(a, b flowLink) int {
		return cmp.Compare(strings.ToLower(a.From.Name), strings.ToLower(b.From.Name))
	})
	for i, a := range in.rows {
		if len(near[i]) == 0 {
			v.Alone = append(v.Alone, Ref{a.ID, a.Name})
		}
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
