package scenario

import (
	"strings"
	"testing"
)

func TestTextShowsWhereLongValuesDiffer(t *testing.T) {
	long := `"` + strings.Repeat("é", 300)
	for name, x := range map[string]struct{ mine, theirs, here, there string }{
		"at the end":    {long + `before"`, long + `after"`, `before"`, `after"`},
		"one is longer": {long, long + ` and more"`, "é", " and more"},
		"in the middle": {long + "before" + long, long + "after" + long, "before", "after"},
	} {
		r := &Report{Agents: []AgentReport{{Name: "a", Exists: true,
			Differences: []Difference{{Field: "options.x", Mine: x.mine, Theirs: x.theirs}}}}}
		_, line, _ := strings.Cut(r.Text(), "options.x: here ")
		line, _, _ = strings.Cut(line, "\n")
		mine, theirs, _ := strings.Cut(line, ", in the file ")
		if mine == theirs || !strings.Contains(mine, x.here) || !strings.Contains(theirs, x.there) {
			t.Errorf("%s: here %s, in the file %s", name, mine, theirs)
		}
		if len([]rune(line)) > 250 {
			t.Errorf("%s: not shortened: %d", name, len([]rune(line)))
		}
	}
}
