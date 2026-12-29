package web

// A scenario's tag: its name on the colours from its file. It is drawn as SVG,
// because the content policy blocks inline styles.

import (
	"math"
	"regexp"
	"strconv"
)

// Colours are those of a scenario's tag, as its file gave them.
type Colours struct{ Bg, Fg string }

// tagView is a tag to draw. Without Bg only the name is written.
type tagView struct {
	Name, Bg, Fg string
	Width, Text  int
}

const tagRunes = 40 // a longer name is cut

var hexColour = regexp.MustCompile(`^#(?:[0-9a-fA-F]{3}){1,2}$`)

func tagOf(name string, c Colours) tagView {
	bg, ok := luminance(c.Bg)
	if !ok {
		return tagView{Name: name}
	}
	fg := c.Fg
	// Text that would be hard to read is black or white instead.
	if l, ok := luminance(fg); !ok || contrast(bg, l) < 4.5 {
		fg = "#000"
		if contrast(bg, 1) > contrast(bg, 0) {
			fg = "#fff"
		}
	}
	text := []rune(name)
	if len(text) > tagRunes {
		text = append(text[:tagRunes-1], '…')
	}
	width := 0
	for _, r := range text {
		width += 7
		if r >= 0x2e80 { // wide characters
			width += 6
		}
	}
	return tagView{Name: string(text), Bg: c.Bg, Fg: fg, Width: width + 16, Text: width}
}

// luminance is the relative luminance of "#rgb" or "#rrggbb", as WCAG has it.
func luminance(colour string) (float64, bool) {
	if !hexColour.MatchString(colour) {
		return 0, false
	}
	hex := colour[1:]
	if len(hex) == 3 {
		hex = string([]byte{hex[0], hex[0], hex[1], hex[1], hex[2], hex[2]})
	}
	n, err := strconv.ParseUint(hex, 16, 32)
	if err != nil {
		return 0, false
	}
	out := 0.0
	for _, p := range []struct {
		shift  uint
		weight float64
	}{{16, 0.2126}, {8, 0.7152}, {0, 0.0722}} {
		v := float64(n>>p.shift&0xff) / 255
		if v <= 0.04045 {
			v /= 12.92
		} else {
			v = math.Pow((v+0.055)/1.055, 2.4)
		}
		out += p.weight * v
	}
	return out, true
}

func contrast(a, b float64) float64 { return (max(a, b) + 0.05) / (min(a, b) + 0.05) }
