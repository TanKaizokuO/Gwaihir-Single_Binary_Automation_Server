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
				line(4, "%s: here %s, in the file %s", d.Field, short(d.Mine), short(d.Theirs))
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

func short(s string) string {
	if s == "" {
		return "nothing"
	}
	if r := []rune(s); len(r) > 100 {
		return string(r[:100]) + "..."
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
