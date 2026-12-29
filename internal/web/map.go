package web

import (
	"cmp"
	"fmt"
	"html/template"
	"math"
	"slices"
	"strings"
	"time"
)

// The map: agents as summits, with a line for each link. Home shows all agents
// on it, the agent page an agent with its neighbours. It is laid out here and
// drawn by templates/_map.html, on a phone as a list of chains.

// Sizes in SVG units, which are CSS pixels on a wide screen.
const (
	mapWidth  = 1280
	mapMargin = 240 // the land goes on this far at both sides
	mapTall   = 650 // a map of this height still fits below the head
	mapTaller = 900 // if that shows all of them
	mapMost   = 18  // agents on it
	mapGap    = 40  // between agents, one above the other
	denseGap  = 26
	nameLine  = 20
	subLine   = 19
)

type mapNode struct {
	ID         int64
	Name, Sub  string
	Label      string // everything in words
	URL        string // "" makes it no link
	Class      string
	Icon       string
	Mark       template.HTML
	X, Y, R    int
	IconAt     int // its size
	Lines      []flowText
	SubY       int
	Events     int
	EventWords string
	looped     bool // a line comes in from above
}

type mapEdge struct {
	From, To int64
	Class    string // "live", "cut", "idle" or "control"
	Width    string
	D        string
	Back     bool // needs an arrow: it runs against the flow
	Count    string
	X, Y     int // of the count
	W        int
}

type mapPlace struct {
	X, Y      int
	Name, URL string
}

// mapStep is an agent in a chain, with those it sends to below it.
type mapStep struct {
	*mapNode
	Link string // the class of the line that leads to it
	Next []*mapStep
	Also []Ref // agents it sends to that stand elsewhere in the list
	From []Ref // more agents that feed it, on the agent page
}

type mapGroup struct {
	Name, URL string
	Steps     []*mapStep
}

type mapView struct {
	Label         string
	Width, Height int
	Wide          int  // the least width at which it can be read
	Zoom          bool // ts/diagram.ts works on it
	Nodes         []*mapNode
	Edges         []mapEdge
	Places        []mapPlace
	Groups        []mapGroup
	Bird          *mapPlace
	Terrain       string
	LandX, LandY  int
	LandW, LandH  int
	Back, Front   string // the same summits from the side
	Ground        string
	Hidden        int // agents left out
	// What the legend has to explain.
	Live, Cut, Idle, Control bool
}

// mapLink is a link between two agents, by their index.
type mapLink struct {
	from, to int
	control  bool
}

// mapInput is what the map shows.
type mapInput struct {
	rows      []AgentRow
	links     []Link
	scenarios map[int64][]Ref
	latest    int64 // the agent that made the latest event
	label     string
}

// layoutMap places the agents. With too many for one screen it shows whole
// groups of linked agents, those with a failing agent first, then the busiest.
func (s *server) layoutMap(in mapInput) *mapView {
	links, near := in.join()
	shown, dense := chooseAgents(in.rows, links, near)
	v := s.drawMap(in, links, shown, dense)
	v.Hidden = len(in.rows) - len(shown)
	return v
}

// layoutAll places every agent, however large the map becomes. If one drawing of
// all is too high, each group of linked agents gets its own part of the map, two
// next to each other where they are short enough, and the others stand below.
func (s *server) layoutAll(in mapInput) *mapView {
	links, near := in.join()
	all := make([]int, len(in.rows))
	for i := range all {
		all[i] = i
	}
	if placeAgents(in.rows, links, all, mapWidth, false).height <= mapTall {
		return s.drawMap(in, links, all, false)
	}
	const half = mapWidth / 2
	v := &mapView{Label: in.label, Width: mapWidth}
	nodes := make(map[int]*mapNode, len(all))
	left, right := 0, 0 // the height that is used
	part := func(list []int) {
		x, y := 0, max(left, right)
		p := placeAgents(in.rows, links, list, half, true)
		if near[list[0]] == nil || p.width() > half {
			p = placeAgents(in.rows, links, list, mapWidth, true)
			left, right = y+p.height, y+p.height
		} else if left <= right {
			y = left
			left += p.height
		} else {
			x, y = half, right
			right += p.height
		}
		v.Width = max(v.Width, p.width())
		s.drawPart(v, in, p, list, nodes, x, y)
	}
	seen := make([]bool, len(all))
	var alone []int
	for i := range all {
		if near[i] == nil {
			alone = append(alone, i)
		} else if !seen[i] {
			part(group(i, near, seen))
		}
	}
	if len(alone) > 0 {
		part(alone)
	}
	v.Height = max(left, right)
	v.finish(in, links, all, nodes)
	return v
}

// group returns an agent with all that lines join it to, the nearest first.
func group(start int, near [][]int, seen []bool) []int {
	list := []int{start}
	seen[start] = true
	for i := 0; i < len(list); i++ {
		for _, j := range near[list[i]] {
			if !seen[j] {
				seen[j] = true
				list = append(list, j)
			}
		}
	}
	return list
}

// join gives the links between the agents by their index, each once, and the
// neighbours of every agent.
func (in mapInput) join() (links []mapLink, near [][]int) {
	n := len(in.rows)
	index := make(map[int64]int, n)
	for i, a := range in.rows {
		index[a.ID] = i
	}
	near = make([][]int, n)
	seen := map[Link]bool{}
	for _, l := range in.links {
		from, ok1 := index[l.From]
		to, ok2 := index[l.To]
		if !ok1 || !ok2 || seen[l] {
			continue
		}
		seen[l] = true
		links = append(links, mapLink{from, to, l.Control})
		near[from], near[to] = append(near[from], to), append(near[to], from)
	}
	return links, near
}

// chooseAgents returns the agents that fit, in the order of the rows, and
// whether they have to stand close together.
func chooseAgents(rows []AgentRow, links []mapLink, near [][]int) (chosen []int, dense bool) {
	all := make([]int, len(rows))
	for i := range all {
		all[i] = i
	}
	fits := func(list []int) bool {
		return len(list) <= mapMost && placeAgents(rows, links, list, mapWidth, dense).height <= mapTall
	}
	if fits(all) {
		return all, false
	}
	dense = true
	if len(all) <= mapMost && placeAgents(rows, links, all, mapWidth, dense).height <= mapTaller {
		return all, true
	}
	// weight says how much an agent matters here.
	weight := func(i int) int {
		w := min(rows[i].Events24h, 1<<20)
		switch rows[i].State {
		case Failing:
			w += 1 << 22
		case Disabled, Unsupported:
			w -= 1 << 21
		}
		return w
	}
	slices.SortStableFunc(all, func(a, b int) int { return cmp.Compare(weight(b), weight(a)) })
	seen := make([]bool, len(rows))
	misses := 0
	for _, start := range all {
		if seen[start] {
			continue
		}
		// The whole group, from the agent that matters most outwards.
		group := group(start, near, seen)
		if len(chosen) == 0 { // too large even alone: keep what is nearest
			group = group[:min(len(group), mapMost)]
			for len(group) > 1 && !fits(group) {
				group = group[:len(group)-1]
			}
		}
		if with := slices.Concat(chosen, group); fits(with) {
			chosen = with
		} else if misses++; misses == 8 {
			break
		}
		if len(chosen) == mapMost {
			break
		}
	}
	slices.Sort(chosen)
	return chosen, true
}

// placed is where a set of agents stands.
type placed struct {
	across  int
	x, y    map[int]int
	ends    []*flowEnd
	chains  [][]*flowItem
	columns int
	r       int
	letters int // of a name on one line
	height  int
	drop    int // from the middle of an item to that of its circle
	top     int
	wave    []int
}

func (p *placed) column(l int) int {
	switch margin := p.margin(); {
	case p.columns == 1:
		return p.across / 2
	case p.columns < 4:
		margin = p.across / (2 * p.columns)
		return margin + l*(p.across-2*margin)/(p.columns-1)
	default:
		return margin + l*(p.width()-2*margin)/(p.columns-1)
	}
}

// width grows with very long chains; the map then scrolls sideways.
func (p *placed) width() int { return max(p.across, 2*p.margin()+(p.columns-1)*146) }

func (p *placed) margin() int {
	if p.across < mapWidth {
		return 82
	}
	return 130
}

// A row of agents rises and falls a little, as land does.
var waves = []int{10, -8, 18, -2, 14, -6, 6}

// placeAgents gives each agent its place on a map that is across wide, or wider if
// the longest chain needs it.
func placeAgents(rows []AgentRow, links []mapLink, list []int, across int, dense bool) *placed {
	p := &placed{across: across, x: map[int]int{}, y: map[int]int{}, r: 30}
	gap := mapGap
	if dense {
		p.r, gap = 24, denseGap
	} else if len(list) <= 4 {
		p.r = 42
	} else if len(list) <= 8 {
		p.r = 35
	}
	at := make(map[int]int, len(list))
	for i, a := range list {
		at[a] = i
	}
	linked := make([]bool, len(list))
	back := false
	for _, l := range links {
		from, ok1 := at[l.from]
		to, ok2 := at[l.to]
		if !ok1 || !ok2 {
			continue
		}
		linked[from], linked[to] = true, true
		if from != to {
			p.ends = append(p.ends, &flowEnd{from: from, to: to, control: l.control})
		}
	}
	items, chains, columns := arrange(linked, p.ends, 1)
	p.chains = chains
	for _, e := range p.ends {
		back = back || e.back
	}
	alone := 0
	for _, l := range linked {
		if !l {
			alone++
		}
	}
	perRow := min(max(len(columns), 4), 6)
	if len(columns) == 0 {
		perRow = min(alone, 5)
	}
	p.columns = max(len(columns), 1)
	if len(columns) == 0 {
		p.columns = perRow
	}

	room := (p.width() - 2*p.margin()) / max(p.columns-1, 1)
	if p.columns < 4 {
		room = min(p.across/p.columns, 260)
	}
	p.letters = min(max((room-36)/9, 13), 27)
	// One row of a few agents has the page to itself: give it more land.
	calm := len(list) <= 4 && len(columns) != 0 && alone == 0 || len(list) == 1
	for _, c := range columns {
		calm = calm && len(c) == 1
	}
	if calm {
		p.r = 48
	}
	lines := 1
	for _, a := range list {
		if len([]rune(rows[a].Name)) > p.letters {
			lines = 2
		}
	}
	high := 2*p.r + 10 + lines*nameLine + subLine
	for _, it := range items {
		if it != nil {
			it.h = high
		}
	}
	p.top = 46
	if back {
		p.top = 84
	}
	if calm {
		p.top += 26
	}
	p.drop = high/2 - p.r
	height := placeColumns(columns, gap)
	p.wave = make([]int, p.columns)
	deep := 0
	if height > 0 || alone > 0 {
		for l := range p.wave {
			p.wave[l] = waves[l%len(waves)]
			if calm {
				p.wave[l] = 26 + p.wave[l]*2
			}
			if len(list) == 1 {
				p.wave[l] = 0
			}
			deep = max(deep, p.wave[l])
		}
	}
	for i, it := range items {
		if it != nil {
			p.x[list[i]] = p.column(it.layer)
			p.y[list[i]] = p.level(it)
		}
	}
	gridTop := 0
	if height > 0 {
		gridTop = height + gap
	}
	k := 0
	for i, a := range list {
		if linked[i] {
			continue
		}
		row, col := k/perRow, k%perRow
		inRow := min(perRow, alone-row*perRow)
		if row > 0 {
			inRow = perRow // under those of the first row
		}
		p.x[a] = (2*col + 1) * p.width() / (2 * inRow)
		p.y[a] = p.top + gridTop + row*(high+gap) + p.r + waves[(col+2)%len(waves)]
		if len(list) == 1 {
			p.y[a] = p.top + p.r
		}
		height = max(height, gridTop+row*(high+gap)+high)
		deep = max(deep, 18)
		k++
	}
	p.height = p.top + height + deep + 10
	if calm {
		p.height += 30
	}
	return p
}

// level is the height at which lines meet an item.
func (p *placed) level(it *flowItem) int {
	return p.top + it.middle() - p.drop + p.wave[it.layer]
}

func (s *server) drawMap(in mapInput, links []mapLink, list []int, dense bool) *mapView {
	p := placeAgents(in.rows, links, list, mapWidth, dense)
	v := &mapView{Label: in.label, Width: p.width(), Height: p.height}
	if v.Width > mapWidth {
		v.Wide = v.Width
	}
	nodes := make(map[int]*mapNode, len(list))
	s.drawPart(v, in, p, list, nodes, 0, 0)
	v.finish(in, links, list, nodes)
	return v
}

// drawPart adds agents and the lines between them to a map, at a place on it.
func (s *server) drawPart(v *mapView, in mapInput, p *placed, list []int, nodes map[int]*mapNode, left, top int) {
	for _, a := range list {
		node := s.mapNode(in.rows[a], left+p.x[a], top+p.y[a], p.r, p.letters)
		nodes[a] = node
		v.Nodes = append(v.Nodes, node)
	}

	// Lines between agents.
	for i, e := range p.ends {
		from, to := in.rows[list[e.from]], in.rows[list[e.to]]
		edge := linkLine(from, to, e.control)
		a, b := nodes[list[e.from]], nodes[list[e.to]]
		if e.back {
			// Against the flow: over the top.
			rise := 44 + (a.X-b.X)/12
			edge.Back, b.looped = true, true
			edge.D = fmt.Sprintf("M%d %dC%d %d %d %d %d %d", a.X-6, a.Y-p.r, a.X-20, a.Y-p.r-rise, b.X+20, b.Y-p.r-rise, b.X+8, b.Y-p.r-4)
			edge.X, edge.Y = (a.X+b.X)/2, (a.Y+b.Y)/2-p.r-rise*3/4
		} else {
			points := []curveEnd{{a.X + p.r, a.Y}}
			for _, it := range p.chains[i][1 : len(p.chains[i])-1] {
				x, y := left+p.column(it.layer), top+p.level(it)
				points = append(points, curveEnd{x - 40, y}, curveEnd{x + 40, y})
			}
			points = append(points, curveEnd{b.X - p.r - 4, b.Y})
			var d strings.Builder
			fmt.Fprintf(&d, "M%d %d", points[0].x, points[0].y)
			for k := 1; k < len(points); k += 2 {
				if k > 1 {
					fmt.Fprintf(&d, "H%d", points[k-1].x)
				}
				q := points[k-1].to(points[k])
				fmt.Fprintf(&d, "C%d %d %d %d %d %d", q[1].x, q[1].y, q[2].x, q[2].y, q[3].x, q[3].y)
			}
			edge.D = d.String()
			edge.X, edge.Y = points[0].to(points[1]).at(0.5)
			if points[1].x-points[0].x < 200 { // further from the name of the agent
				edge.X, edge.Y = points[0].to(points[1]).at(0.6)
			}
			if from.ID == in.latest && v.Bird == nil && edge.Class != "control" {
				x, y := points[len(points)-2].to(points[len(points)-1]).at(0.72)
				v.Bird = &mapPlace{X: x - 32, Y: y - 36}
			}
		}
		v.add(from.ID, to.ID, edge)
	}
}

// loop draws the line of an agent that feeds itself.
func (v *mapView) loop(row AgentRow, a *mapNode, control bool) {
	edge := linkLine(row, row, control)
	edge.Back, edge.Count = true, ""
	edge.D = fmt.Sprintf("M%d %dc6 -44 58 -36 %d %d", a.X+a.R/2, a.Y-a.R*7/8, a.R/2+2, a.R/2+2)
	v.add(a.ID, a.ID, edge)
}

// finish adds what depends on the whole map.
func (v *mapView) finish(in mapInput, links []mapLink, list []int, nodes map[int]*mapNode) {
	for _, l := range links {
		if a := nodes[l.from]; l.from == l.to && a != nil {
			v.loop(in.rows[l.from], a, l.control)
		}
	}
	if v.Bird == nil {
		for _, a := range v.Nodes {
			if a.ID == in.latest {
				v.Bird = &mapPlace{X: a.X + a.R/2, Y: a.Y - a.R - 18}
			}
		}
	}

	v.land()
	v.places(in, list, nodes)
	v.groups(in, links, list, nodes)
}

func (v *mapView) add(from, to int64, e mapEdge) {
	e.From, e.To = from, to
	v.Edges = append(v.Edges, e)
	switch e.Class {
	case "live":
		v.Live = true
	case "cut":
		v.Cut = true
	case "idle":
		v.Idle = true
	case "control":
		v.Control = true
	}
}

// land sets the summits below the agents, seen from above and from the side.
func (v *mapView) land() {
	v.LandX, v.LandY = -mapMargin, -70
	v.LandW, v.LandH = v.Width+2*mapMargin, v.Height+130
	middle := 0
	for _, a := range v.Nodes {
		middle += a.Y
	}
	middle /= max(len(v.Nodes), 1)
	above := make([]summit, 0, len(v.Nodes))
	var back, front []summit
	level := slices.MaxFunc(append([]*mapNode{{}}, v.Nodes...), func(a, b *mapNode) int { return cmp.Compare(a.Y, b.Y) }).Y -
		slices.MinFunc(append([]*mapNode{{Y: math.MaxInt32}}, v.Nodes...), func(a, b *mapNode) int { return cmp.Compare(a.Y, b.Y) }).Y
	for i, a := range v.Nodes {
		t := summit{a.X, a.Y, 3 + int(max(a.ID, -a.ID)%4)}
		above = append(above, summit{t.X - v.LandX, t.Y - v.LandY, t.Rise})
		// In a single row every other one stands behind.
		if behind := a.Y < middle; level < 60 && i%2 == 0 || level >= 60 && behind {
			back = append(back, t)
		} else {
			front = append(front, t)
		}
	}
	v.Terrain = terrainURL(v.LandW, v.LandH, above)
	shift := (sceneWidth - mapWidth) / 2
	v.Back, v.Front = ridge(back, shift, 8, 30, 96), ridge(front, shift, 21, 12, 66)
	v.Ground = ridge(nil, shift, 5, 0, 22)
}

type curveEnd struct{ x, y int }

type curve [4]curveEnd

func (a curveEnd) to(b curveEnd) curve {
	bend := (b.x - a.x) * 45 / 100
	return curve{a, {a.x + bend, a.y}, {b.x - bend, b.y}, b}
}

func (c curve) at(t float64) (x, y int) {
	u := 1 - t
	weigh := func(a, b, c, d int) int {
		return int(math.Round(u*u*u*float64(a) + 3*u*u*t*float64(b) + 3*u*t*t*float64(c) + t*t*t*float64(d)))
	}
	return weigh(c[0].x, c[1].x, c[2].x, c[3].x), weigh(c[0].y, c[1].y, c[2].y, c[3].y)
}

func sleeps(a AgentRow) bool { return a.State == Disabled || a.State == Unsupported }

// linkLine says how the line between two agents looks. Its thickness follows
// the events that the source made in 24 hours.
func linkLine(from, to AgentRow, control bool) mapEdge {
	e := mapEdge{Class: "live"}
	switch {
	case control:
		e.Class = "control"
		return e
	case sleeps(from) || sleeps(to):
		e.Class = "idle"
		return e
	case from.State == Failing:
		e.Class = "cut"
	}
	e.Width = fmt.Sprintf("%.1f", min(1.6+math.Log2(1+float64(from.Events24h))*0.95, 10))
	if from.Events24h > 0 {
		e.Count = shortNumber(from.Events24h)
		e.W = 18 + 8*len([]rune(e.Count))
	}
	return e
}

// shortNumber fits into a small label: 940, 1.2k, 38k.
func shortNumber(n int) string {
	switch {
	case n < 1000:
		return fmt.Sprint(n)
	case n < 9950:
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	case n < 1000000:
		return fmt.Sprintf("%dk", (n+500)/1000)
	}
	return fmt.Sprintf("%.1fM", float64(n)/1000000)
}

// brief says in two or three words how an agent does.
func (s *server) brief(a AgentRow) string {
	now := time.Now()
	switch {
	case a.Running || a.State == Failing || sleeps(a):
		return s.stateWords(a)
	case !a.NextRun.IsZero() && a.NextRun.Before(now):
		return "checks now"
	case !a.NextRun.IsZero():
		return "checks " + relativeWords(now, a.NextRun.In(s.zone()))
	case a.LastRun.IsZero():
		return s.stateWords(a)
	}
	return "ran " + relativeWords(now, a.LastRun.In(s.zone()))
}

func (s *server) mapNode(a AgentRow, x, y, r, letters int) *mapNode {
	n := &mapNode{
		ID: a.ID, Name: a.Name, Sub: s.brief(a), Class: string(a.State), Icon: iconName(a.Type),
		X: x, Y: y, R: r, IconAt: r * 9 / 10, Events: a.Events24h, EventWords: plural(a.Events24h, "event") + " in 24 h",
	}
	if a.ID > 0 {
		n.URL = agentURL(a.ID)
	}
	if a.State == Failing || a.State == Unsupported || a.Running {
		n.Mark = stateMark(a)
	}
	if a.Running {
		n.Class += " running"
	}
	n.Label = a.Name + ", " + kindWords(a.Type) + ": " + s.stateWords(a) + ", " + n.EventWords
	if a.ID < 0 { // an example
		n.Sub, n.Label, n.EventWords = kindWords(a.Type), a.Name, ""
	}
	lines := wrapName(a.Name, letters)
	for i, t := range lines {
		n.Lines = append(n.Lines, flowText{y + r + 24 + i*nameLine, t})
	}
	n.SubY = y + r + 24 + (len(lines)-1)*nameLine + subLine
	return n
}

// places writes the name of each scenario over its first agent, like the name
// of a region.
func (v *mapView) places(in mapInput, list []int, nodes map[int]*mapNode) {
	first := map[int64]*mapNode{}
	count := map[int64]int{}
	names := map[int64]string{}
	for _, a := range list {
		for _, sc := range in.scenarios[in.rows[a].ID] {
			n := nodes[a]
			names[sc.ID] = sc.Name
			count[sc.ID]++
			if f := first[sc.ID]; f == nil || cmp.Or(cmp.Compare(n.X, f.X), cmp.Compare(n.Y, f.Y)) < 0 {
				first[sc.ID] = n
			}
		}
	}
	taken := map[*mapNode]bool{}
	ids := make([]int64, 0, len(first))
	for id := range first {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		n := first[id]
		if count[id] < 2 || taken[n] {
			continue
		}
		taken[n] = true
		name, x := cut(names[id], 30), n.X
		if n.looped { // beside the arrow
			half := len([]rune(name)) * 9 / 2
			x = max(x-4-half, half)
		}
		y := n.Y - n.R - 15
		for _, a := range list {
			above, half := nodes[a], len([]rune(name))*9/2
			near := above.SubY < n.Y && above.SubY > y-18 && max(above.X-n.X, n.X-above.X) < 140
			if left := n.X - n.R - 14 - half; near && left > half {
				x, y = left, n.Y+5 // no room below the agent above
			}
		}
		v.Places = append(v.Places, mapPlace{X: x, Y: y, Name: name, URL: fmt.Sprintf("/scenarios/%d", id)})
	}
}

// groups turns the map into chains to read from top to bottom, and says in each
// agent's label where its events go.
func (v *mapView) groups(in mapInput, links []mapLink, list []int, nodes map[int]*mapNode) {
	next := map[int][]int{}
	near := map[int][]int{}
	fed := map[int]bool{}
	for _, l := range links {
		if nodes[l.from] == nil || nodes[l.to] == nil {
			continue
		}
		if l.control {
			nodes[l.from].Label += ". Can run or disable " + nodes[l.to].Name
			continue
		}
		next[l.from] = append(next[l.from], l.to)
		near[l.from], near[l.to] = append(near[l.from], l.to), append(near[l.to], l.from)
		if l.from != l.to {
			fed[l.to] = true
		}
	}
	for _, a := range list {
		for i, b := range next[a] {
			if i == 0 {
				nodes[a].Label += ". Sends events to " + nodes[b].Name
			} else {
				nodes[a].Label += ", " + nodes[b].Name
			}
		}
	}

	done := map[int]bool{}
	var walk func(a int, link string) *mapStep
	walk = func(a int, link string) *mapStep {
		done[a] = true
		step := &mapStep{mapNode: nodes[a], Link: link}
		for _, b := range next[a] {
			if done[b] {
				step.Also = append(step.Also, Ref{in.rows[b].ID, in.rows[b].Name})
				continue
			}
			step.Next = append(step.Next, walk(b, linkLine(in.rows[a], in.rows[b], false).Class))
		}
		return step
	}
	grouped := map[int]bool{}
	var alone mapGroup
	for _, a := range list {
		if grouped[a] {
			continue
		}
		members := []int{a}
		grouped[a] = true
		for i := 0; i < len(members); i++ {
			for _, b := range near[members[i]] {
				if !grouped[b] {
					grouped[b] = true
					members = append(members, b)
				}
			}
		}
		if len(members) == 1 && len(next[a]) == 0 {
			alone.Steps = append(alone.Steps, walk(a, ""))
			continue
		}
		// Chains that start in the same scenario stand together below its name.
		var parts []mapGroup
		put := func(m int) {
			name, url := groupName(in, members, m)
			i := slices.IndexFunc(parts, func(g mapGroup) bool { return g.URL == url })
			if i < 0 {
				i = len(parts)
				parts = append(parts, mapGroup{Name: name, URL: url})
			}
			parts[i].Steps = append(parts[i].Steps, walk(m, ""))
		}
		slices.SortStableFunc(members, func(a, b int) int {
			return cmp.Or(cmp.Compare(nodes[a].X, nodes[b].X), cmp.Compare(nodes[a].Y, nodes[b].Y))
		})
		for _, feeds := range [2]bool{true, false} { // a loop has no start
			for _, m := range members {
				if !done[m] && (!feeds || !fed[m]) {
					put(m)
				}
			}
		}
		v.Groups = append(v.Groups, parts...)
	}
	if len(alone.Steps) > 0 {
		if len(v.Groups) > 0 {
			alone.Name = "On their own"
		}
		v.Groups = append(v.Groups, alone)
	}
}

// groupName is the scenario of an agent, if others of these agents are in it.
func groupName(in mapInput, members []int, a int) (name, url string) {
	for _, sc := range in.scenarios[in.rows[a].ID] {
		for _, m := range members {
			if m != a && slices.Contains(in.scenarios[in.rows[m].ID], sc) {
				return sc.Name, fmt.Sprintf("/scenarios/%d", sc.ID)
			}
		}
	}
	return "", ""
}

// ---- One agent with its neighbours ----

const (
	stripWidth = 680
	stripSide  = 3 // neighbours shown on each side
	stripStep  = 118
)

// layoutStrip draws an agent between those that feed it and those it feeds.
func (s *server) layoutStrip(a AgentView) *mapView {
	v := &mapView{Label: "What feeds this agent, and what it feeds", Width: stripWidth}
	rows := func(list []AgentRow) int { return min(len(list), stripSide) }
	most := max(rows(a.Sources), rows(a.Receivers), 1)
	v.Height = 184 + (most-1)*stripStep
	middle := 80 + (most-1)*stripStep/2
	x := stripWidth / 2
	switch {
	case len(a.Sources) == 0 && len(a.Receivers) > 0:
		x = 200
	case len(a.Sources) > 0 && len(a.Receivers) == 0:
		x = stripWidth - 200
	}
	const big, small = 48, 27
	self := s.mapNode(a.AgentRow, x, middle, big, 24)
	self.Class += " self"
	self.URL, self.Lines, self.SubY = "", nil, middle+big+24
	root := &mapStep{mapNode: self}
	top := root

	// side places the neighbours of one side and joins them to the agent.
	side := func(list []AgentRow, at int, link func(AgentRow) mapEdge, before bool) (steps []*mapStep) {
		n := rows(list)
		for i := range n {
			y := middle + (2*i-n+1)*stripStep/2
			if n == 1 {
				y += 8
			}
			row := list[i]
			node := s.mapNode(row, at, y, small, 22)
			if i == n-1 && len(list) > stripSide { // the last one stands for the rest
				rest := len(list) - stripSide + 1
				words := number(rest) + " more"
				node = &mapNode{Name: words, Label: words + " agents", URL: agentURL(a.ID) + "/links", Class: "more", Icon: "more",
					X: at, Y: y, R: small, IconAt: 24, Lines: []flowText{{y + small + 24, words}}, SubY: y + small + 42}
				row = AgentRow{State: Working}
			}
			edge := link(row)
			p, q := curveEnd{at + small, y}, curveEnd{x - big - 5, middle}
			if !before {
				p, q = curveEnd{x + big, middle}, curveEnd{at - small - 4, y}
			}
			c := p.to(q)
			edge.D = fmt.Sprintf("M%d %dC%d %d %d %d %d %d", c[0].x, c[0].y, c[1].x, c[1].y, c[2].x, c[2].y, c[3].x, c[3].y)
			edge.X, edge.Y = c.at(0.5)
			if before {
				v.add(node.ID, a.ID, edge)
			} else {
				v.add(a.ID, node.ID, edge)
			}
			v.Nodes = append(v.Nodes, node)
			steps = append(steps, &mapStep{mapNode: node, Link: edge.Class})
		}
		return steps
	}
	from := side(a.Sources, 110, func(o AgentRow) mapEdge { return linkLine(o, a.AgentRow, false) }, true)
	root.Next = side(a.Receivers, stripWidth-110, func(o AgentRow) mapEdge { return linkLine(a.AgentRow, o, false) }, false)
	v.Nodes = append(v.Nodes, self)
	if len(from) > 0 {
		root.Link = from[0].Link
		from[0].Link = ""
		from[0].Next = []*mapStep{root}
		top = from[0]
		for _, f := range from[1:] {
			root.From = append(root.From, Ref{f.ID, f.Name})
		}
	}
	v.Groups = []mapGroup{{Steps: []*mapStep{top}}}
	v.LandX, v.LandY = -60, -110
	v.LandW, v.LandH = v.Width+420, v.Height+190
	above := make([]summit, 0, len(v.Nodes))
	for _, n := range v.Nodes {
		rise := 2 + int(n.ID%3)
		if n == self {
			rise = 6
		}
		above = append(above, summit{n.X - v.LandX, n.Y - v.LandY, rise})
	}
	v.Terrain = terrainURL(v.LandW, v.LandH, above)
	return v
}

// ---- Icons ----

// iconName is the sign of an agent type in static/art.svg.
func iconName(kind string) string {
	switch kind {
	case "RssAgent":
		return "feed"
	case "WebsiteAgent":
		return "web"
	case "DeDuplicationAgent":
		return "once"
	case "EventFormattingAgent":
		return "format"
	case "EmailDigestAgent":
		return "digest"
	case "EmailAgent":
		return "mail"
	case "TriggerAgent":
		return "filter"
	case "PostAgent":
		return "send"
	case "WebhookAgent":
		return "hook"
	case "DataOutputAgent":
		return "publish"
	case "LlmAgent":
		return "ai"
	}
	return "unknown"
}
