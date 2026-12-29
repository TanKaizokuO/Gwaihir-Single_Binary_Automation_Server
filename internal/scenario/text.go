package scenario

import (
	"fmt"
	"strings"
	"unicode"
)

// Text is the report for a terminal.
func (r *Report) Text() string {
	var b strings.Builder
	line := func(indent int, format string, args ...any) {
		b.WriteString(strings.Repeat(" ", indent))
		b.WriteString(printable(fmt.Sprintf(format, args...)))
		b.WriteByte('\n')
	}
	if r.Scenario != "" {
		line(0, "Scenario: %s", r.Scenario)
	}
	line(0, "%s", r.Summary())
	for _, a := range r.Agents {
		b.WriteByte('\n')
		line(0, "%s: %s (%s)", a.Status, a.Name, a.Type)
		for _, c := range a.Changes {
			line(2, "%s: %q becomes %q", c.Field, c.Old, c.New)
		}
		for _, p := range a.Problems {
			if p.Field != "" {
				line(2, "%s: %s", p.Field, p.Message)
			} else {
				line(2, "%s", p.Message)
			}
		}
		for _, w := range a.Warnings {
			line(2, "note: %s", w)
		}
		for _, l := range a.Links {
			line(2, "%s", l)
		}
		if len(a.Unchecked) > 0 {
			line(2, "not checked, they hold Liquid: %s", strings.Join(a.Unchecked, ", "))
		}
		switch {
		case !a.Exists:
		case len(a.Differences) == 0:
			line(2, "already here, with no differences")
		default:
			line(2, "already here; the file differs:")
			for _, d := range a.Differences {
				mine, theirs := Apart(d.Mine, d.Theirs, shortened)
				line(4, "%s: here %s, in the file %s", d.Field, short(mine), short(theirs))
			}
		}
	}
	b.WriteByte('\n')
	if len(r.MissingCredentials) > 0 {
		line(0, "Missing credentials: %s", strings.Join(r.MissingCredentials, ", "))
	}
	if len(r.Scheduled) > 0 {
		zone := r.TimeZone
		if zone == "" {
			zone = "the server's own zone"
		}
		line(0, "Schedules run in %s. The file carries no time zone (Huginn's default is US Pacific). Scheduled: %s", zone, strings.Join(r.Scheduled, ", "))
	}
	for _, w := range r.Warnings {
		line(0, "%s", w)
	}
	return strings.TrimRight(b.String(), "\n") + "\n"
}

// shortened is how much of a value the report shows.
const shortened = 100

// Apart prepares two differing values for a report that shows only the first
// most characters of each. If they differ so late that both would look the
// same, it returns the part of each around the first difference, at most most
// characters long; else it returns them as they are.
func Apart(a, b string, most int) (string, string) {
	const before, dots = 20, "..." // what is shown ahead of the difference
	x, y := []rune(a), []rune(b)
	same := 0
	for same < len(x) && same < len(y) && x[same] == y[same] {
		same++
	}
	if same < most-before {
		return a, b
	}
	part := func(r []rune) string {
		r = r[same-before:]
		if room := most - len(dots); len(r) > room {
			return dots + string(r[:room-len(dots)]) + dots
		}
		return dots + string(r)
	}
	return part(x), part(y)
}

func short(s string) string {
	if s == "" {
		return "nothing"
	}
	if r := []rune(s); len(r) > shortened {
		return string(r[:shortened]) + "..."
	}
	return s
}

// printable keeps text from a file from steering the terminal.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}
