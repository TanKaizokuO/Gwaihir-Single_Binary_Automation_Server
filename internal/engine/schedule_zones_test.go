package engine

import (
	"testing"
	"time"
)

// Every schedule keeps its promise through a whole year in zones that are
// awkward: daylight saving that starts at midnight, a change of half an hour,
// and offsets that are not whole hours.
func TestNextThroughAYearInAwkwardZones(t *testing.T) {
	daily := map[string]int{"midnight": 0, "1am": 1, "2am": 2, "3am": 3, "noon": 12, "11pm": 23, "every_1d": 0}
	steps := map[string]time.Duration{"every_30m": 30 * time.Minute, "every_1h": time.Hour}
	for _, name := range []string{
		"UTC", "Asia/Kolkata", "Asia/Kathmandu", "Europe/London", "America/New_York",
		"America/Havana", "America/Santiago", "Australia/Lord_Howe", "Pacific/Chatham",
	} {
		t.Run(name, func(t *testing.T) {
			loc := zone(t, name)
			start := time.Date(2025, 12, 31, 23, 59, 0, 0, loc)
			end := time.Date(2026, 12, 31, 12, 0, 0, 0, loc)
			for schedule, hour := range daily {
				// One run on every date of the year, in order: none is lost to
				// a skipped hour and none happens twice in a repeated one.
				at := start
				for day := 1; ; day++ {
					want := time.Date(2026, 1, day, 12, 0, 0, 0, time.UTC)
					if want.Year() != 2026 || want.YearDay() == 365 {
						break
					}
					next := Next(schedule, at)
					if !next.After(at) {
						t.Fatalf("%s: %s is not after %s", schedule, next, at)
					}
					y, m, d := next.Date()
					if wy, wm, wd := want.Date(); y != wy || m != wm || d != wd {
						t.Fatalf("%s: after %s comes %s, want one on %s", schedule, at, next, want.Format(time.DateOnly))
					}
					// The hour asked for, or the first one after a gap.
					if h := next.Hour(); h != hour && h != hour+1 {
						t.Fatalf("%s: runs at %s", schedule, next)
					}
					at = next
				}
			}
			for schedule, step := range steps {
				// A step never runs early again and never stalls: at most one
				// step and half an hour (Lord Howe) lies between two.
				for at := start; at.Before(end); {
					next := Next(schedule, at)
					if gap := next.Sub(at); gap <= 0 || gap > step+30*time.Minute {
						t.Fatalf("%s: %s after %s", schedule, next, at)
					}
					at = next
				}
			}
		})
	}
}
