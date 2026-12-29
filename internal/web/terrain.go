package web

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
)

// The mountains. Every agent on a map stands on a summit. The head of Home
// shows these summits from the side, and the map below it shows the same ones
// from above, as contour lines.
//
// The contour lines are a picture of their own. Its address holds the summits,
// so it needs no state here, and the browser keeps it until an agent is added
// or moves on the map.

// summit is a mountain top. Rise is its height, 1 to 9.
type summit struct{ X, Y, Rise int }

const (
	terrainVersion = 1  // raise it when the drawing changes
	maxSummits     = 80 // of one picture
	maxTerrain     = 4800
	terrainStep    = 16 // between the points where the height is worked out
)

func terrainURL(w, h int, tops []summit) string {
	var b strings.Builder
	fmt.Fprintf(&b, "/terrain.svg?v=%d&w=%d&h=%d&at=", terrainVersion, w, h)
	for i, t := range tops[:min(len(tops), maxSummits)] {
		if i > 0 {
			b.WriteByte('-')
		}
		fmt.Fprintf(&b, "%d.%d.%d", max(t.X, 0), max(t.Y, 0), t.Rise)
	}
	return b.String()
}

// terrain serves the contour lines around the summits named in the address.
func (s *server) terrain(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	size := func(name string) int {
		n, err := strconv.Atoi(q.Get(name))
		if err != nil || n < 4*terrainStep || n > maxTerrain {
			return 0
		}
		return n
	}
	width, height := size("w"), size("h")
	if width == 0 || height == 0 {
		return ErrNotFound
	}
	var tops []summit
	if at := q.Get("at"); at != "" {
		for part := range strings.SplitSeq(at, "-") {
			var n [3]int
			fields := strings.Split(part, ".")
			if len(fields) != 3 || len(tops) == maxSummits {
				return ErrNotFound
			}
			for i, f := range fields {
				v, err := strconv.Atoi(f)
				if err != nil || v < 0 || v > maxTerrain {
					return ErrNotFound
				}
				n[i] = v
			}
			tops = append(tops, summit{n[0], n[1], min(n[2], 9)})
		}
	}
	body := contours(width, height, tops)
	h := w.Header()
	h.Set("Content-Type", "image/svg+xml")
	h.Set("Cache-Control", "private, max-age=31536000, immutable")
	h.Set("Vary", "Accept-Encoding")
	if acceptsGzip(r) {
		var packed bytes.Buffer
		z := zippers.Get().(*gzip.Writer)
		z.Reset(&packed)
		_, _ = z.Write(body)
		_ = z.Close()
		zippers.Put(z)
		h.Set("Content-Encoding", "gzip")
		body = packed.Bytes()
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
	return nil
}

// contours draws the lines of equal height. One colour of middle brightness
// serves light and dark pages; the lines fade out towards the border.
func contours(width, height int, tops []summit) []byte {
	nx, ny := width/terrainStep+1, height/terrainStep+1
	field := make([]float64, nx*ny)
	hill := func(x, y, rise, wide, long float64) {
		// Beyond three times its size a hill adds nothing that shows.
		x0, x1 := max(0, int((x-3*wide)/terrainStep)), min(nx-1, int((x+3*wide)/terrainStep))
		y0, y1 := max(0, int((y-3*long)/terrainStep)), min(ny-1, int((y+3*long)/terrainStep))
		for j := y0; j <= y1; j++ {
			dy := (float64(j*terrainStep) - y) / long
			for i := x0; i <= x1; i++ {
				dx := (float64(i*terrainStep) - x) / wide
				field[j*nx+i] += rise * math.Exp(-dx*dx-dy*dy)
			}
		}
	}
	for _, t := range tops {
		rise := float64(t.Rise)
		hill(float64(t.X), float64(t.Y), 0.8+rise*0.22, 88+rise*9, 62+rise*6)
	}
	// Low ground around the summits, always the same.
	r := rand.New(rand.NewPCG(4, 11))
	for range width * height / 34000 {
		size := 70 + r.Float64()*120
		hill(r.Float64()*float64(width+160)-80, r.Float64()*float64(height+120)-60, r.Float64()*0.7-0.25, size*1.5, size)
	}
	low, high := math.Inf(1), math.Inf(-1)
	for _, v := range field {
		low, high = min(low, v), max(high, v)
	}

	var b bytes.Buffer
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d"><defs>`, width, height)
	const stops = `<stop stop-color="#000"/><stop offset=".12" stop-color="#fff"/><stop offset=".88" stop-color="#fff"/><stop offset="1" stop-color="#000"/></linearGradient>`
	b.WriteString(`<linearGradient id="x">` + stops + `<linearGradient id="y" x2="0" y2="1">` + stops)
	fmt.Fprintf(&b, `<mask id="mx"><path fill="url(#x)" d="M0 0h%dv%dH0z"/></mask><mask id="my"><path fill="url(#y)" d="M0 0h%[1]dv%[2]dH0z"/></mask>`, width, height)
	b.WriteString(`</defs><g mask="url(#mx)"><g mask="url(#my)" fill="none" stroke="#b5654f">`)
	const levels = 13
	trace := newTracer(field, nx, ny)
	for i := range levels {
		level := low + (high-low)*(float64(i)+0.7)/levels
		if i%4 == 0 {
			b.WriteString(`<path stroke-width="1.5" stroke-opacity=".5" d="`)
		} else {
			b.WriteString(`<path stroke-opacity=".3" d="`)
		}
		trace.level(&b, level)
		b.WriteString(`"/>`)
	}
	b.WriteString(`</g></g></svg>`)
	return b.Bytes()
}

// tracer follows a line of equal height through the grid. A crossing is named
// by the grid edge it lies on: 2*point for the edge to the right of a point,
// 2*point+1 for the edge below it.
type tracer struct {
	field  []float64
	nx, ny int
	next   [][2]int32 // the crossings joined to this one, -1 for none
}

func newTracer(field []float64, nx, ny int) *tracer {
	return &tracer{field: field, nx: nx, ny: ny, next: make([][2]int32, 2*len(field))}
}

func (t *tracer) join(a, b int) {
	for _, p := range [2][2]int{{a, b}, {b, a}} {
		n := &t.next[p[0]]
		if n[0] < 0 {
			n[0] = int32(p[1])
		} else {
			n[1] = int32(p[1])
		}
	}
}

// point is where the line crosses an edge.
func (t *tracer) point(edge int, level float64) (x, y float64) {
	p := edge / 2
	x, y = float64(p%t.nx), float64(p/t.nx)
	other := p + 1
	if edge%2 == 1 {
		other = p + t.nx
	}
	part := (level - t.field[p]) / (t.field[other] - t.field[p])
	if edge%2 == 1 {
		y += part
	} else {
		x += part
	}
	return x * terrainStep, y * terrainStep
}

func (t *tracer) level(b *bytes.Buffer, level float64) {
	for i := range t.next {
		t.next[i] = [2]int32{-1, -1}
	}
	for j := range t.ny - 1 {
		for i := range t.nx - 1 {
			p := j*t.nx + i
			top, right, bottom, left := 2*p, 2*(p+1)+1, 2*(p+t.nx), 2*p+1
			kind := 0
			for k, q := range [4]int{p, p + 1, p + t.nx + 1, p + t.nx} {
				if t.field[q] > level {
					kind |= 1 << k
				}
			}
			switch kind {
			case 1, 14:
				t.join(left, top)
			case 2, 13:
				t.join(top, right)
			case 3, 12:
				t.join(left, right)
			case 4, 11:
				t.join(right, bottom)
			case 6, 9:
				t.join(top, bottom)
			case 7, 8:
				t.join(left, bottom)
			case 5, 10: // a saddle: either way is right
				t.join(left, top)
				t.join(right, bottom)
			}
		}
	}
	// Open lines first, from an end; what is left are rings.
	for _, open := range [2]bool{true, false} {
		for e := range t.next {
			if t.next[e][0] < 0 || open && t.next[e][1] >= 0 {
				continue
			}
			t.follow(b, e, level)
		}
	}
}

// follow writes the line through one crossing and takes it out of the grid.
func (t *tracer) follow(b *bytes.Buffer, start int, level float64) {
	var xs, ys []float64
	closed := false
	for at, from := start, -1; ; {
		x, y := t.point(at, level)
		xs, ys = append(xs, x), append(ys, y)
		n := t.next[at]
		t.next[at] = [2]int32{-1, -1}
		to := int(n[0])
		if to == from || to < 0 {
			to = int(n[1])
		}
		if to < 0 {
			break
		}
		if to == start {
			closed = true
			break
		}
		if t.next[to][0] < 0 {
			break
		}
		at, from = to, at
	}
	if len(xs) < 7 {
		return // a speck
	}
	// Every third crossing steers a curve that passes halfway between them.
	var px, py []int
	for i := 0; i < len(xs); i += 3 {
		px, py = append(px, int(math.Round(xs[i]))), append(py, int(math.Round(ys[i])))
	}
	last := len(px) - 1
	middle := func(i, j int) (int, int) { return (px[i] + px[j]) / 2, (py[i] + py[j]) / 2 }
	if closed {
		x, y := middle(last, 0)
		fmt.Fprintf(b, "M%d %d", x, y)
		for i := range px {
			nx, ny := middle(i, (i+1)%len(px))
			fmt.Fprintf(b, "q%d %d %d %d", px[i]-x, py[i]-y, nx-x, ny-y)
			x, y = nx, ny
		}
		b.WriteByte('z')
		return
	}
	x, y := px[0], py[0]
	fmt.Fprintf(b, "M%d %d", x, y)
	for i := 1; i < last; i++ {
		nx, ny := middle(i, i+1)
		fmt.Fprintf(b, "q%d %d %d %d", px[i]-x, py[i]-y, nx-x, ny-y)
		x, y = nx, ny
	}
}

// ---- From the side ----

// The side view is this wide, with the map's middle in its middle, so that a
// mountain stands straight above its own contour lines on every screen.
const (
	sceneWidth  = 2560
	sceneHeight = 200
)

// ridge is the outline of some summits seen from the side, over a low range
// that never ends. rise is how high a summit of the usual size reaches.
func ridge(tops []summit, shift int, seed uint64, base, rise float64) string {
	const step = 16
	r := rand.New(rand.NewPCG(seed, 7))
	type peak struct{ x, high, wide float64 }
	var peaks []peak
	for x := -60.0; x < sceneWidth+100; x += 130 + r.Float64()*130 {
		peaks = append(peaks, peak{x, rise * (0.25 + r.Float64()*0.35), 150 + r.Float64()*90})
	}
	for _, t := range tops {
		peaks = append(peaks, peak{float64(t.X + shift), rise * (0.82 + float64(t.Rise)*0.045), 170})
	}
	var b strings.Builder
	y := 0
	for x := 0; x <= sceneWidth; x += step {
		high := 0.0
		for _, p := range peaks {
			high = max(high, p.high*(1-math.Abs(float64(x)-p.x)/p.wide))
		}
		// The words stand on the left, so the land stays low there.
		calm := min(1, max(0.34, 0.34+0.66*(float64(x-shift)-420)/380))
		at := sceneHeight - int(math.Round(base+high*calm+r.Float64()*7*calm))
		if x == 0 {
			fmt.Fprintf(&b, "M0 %dV%d", sceneHeight, at)
		} else {
			fmt.Fprintf(&b, "l%d %d", step, at-y)
		}
		y = at
	}
	fmt.Fprintf(&b, "V%dz", sceneHeight)
	return b.String()
}
