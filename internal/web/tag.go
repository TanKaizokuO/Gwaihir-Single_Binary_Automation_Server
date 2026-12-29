package web

import (
	"regexp"
	"strings"
)

// Colours are those of a scenario's tag, as its file gave them.
type Colours struct{ Bg, Fg string }

// tagView is the name of a scenario with the colour that somebody chose for it.
// The colour stands beside the name as a dot, drawn as SVG because the content
// policy blocks inline styles.
type tagView struct{ Name, Colour string }

var hexColour = regexp.MustCompile(`^#(?:[0-9a-fA-F]{3}){1,2}$`)

// Huginn gives this colour to every scenario for which nobody chose one.
const huginnBlue = "#5bc0de"

func tagOf(name string, c Colours) tagView {
	if !hexColour.MatchString(c.Bg) || strings.EqualFold(c.Bg, huginnBlue) {
		return tagView{Name: name}
	}
	return tagView{name, c.Bg}
}
