package engine

import (
	"strconv"
	"strings"
	"time"
)

// Schedules with a fixed step shorter than a day's clock times.
var every = map[string]time.Duration{
	"every_1m": time.Minute, "every_2m": 2 * time.Minute, "every_5m": 5 * time.Minute,
	"every_10m": 10 * time.Minute, "every_30m": 30 * time.Minute, "every_1h": time.Hour,
}

// hours returns the hours of the day a schedule runs at, on the hour.
func hours(schedule string) []int {
	stepped := func(n int) (out []int) {
		for h := 0; h < 24; h += n {
			out = append(out, h)
		}
		return out
	}
	switch schedule {
	case "every_2h":
		return stepped(2)
	case "every_5h":
		return stepped(5) // 00, 05, 10, 15, 20, as upstream
	case "every_12h":
		return stepped(12)
	case "every_1d", "every_2d", "every_7d", "midnight":
		return []int{0}
	case "noon":
		return []int{12}
	}
	for suffix, offset := range map[string]int{"am": 0, "pm": 12} {
		if s, ok := strings.CutSuffix(schedule, suffix); ok {
			if h, err := strconv.Atoi(s); err == nil && h >= 1 && h <= 11 && s == strconv.Itoa(h) {
				return []int{h + offset}
			}
		}
	}
	return nil
}

// Next returns the first time after the given one at which a schedule is due,
// on the clock of after's zone. It is zero for "never" and unknown names.
//
// The times are upstream's: every_1d is midnight, every_2d the odd days of the
// month, every_7d Monday midnight.
func Next(schedule string, after time.Time) time.Time {
	if step, ok := every[schedule]; ok {
		// Steps are counted on the local clock, also in zones that are not a
		// whole number of hours from UTC. Counting in real time keeps them
		// going through a repeated hour.
		_, seconds := after.Zone()
		offset := time.Duration(seconds) * time.Second
		return after.Add(offset).Truncate(step).Add(step - offset)
	}
	at := hours(schedule)
	y, m, d := after.Date()
	for day := 0; at != nil && day <= 8; day++ {
		date := time.Date(y, m, d+day, 12, 0, 0, 0, after.Location())
		if schedule == "every_2d" && date.Day()%2 == 0 || schedule == "every_7d" && date.Weekday() != time.Monday {
			continue
		}
		for _, h := range at {
			// A time skipped by daylight saving moves to the next one that
			// exists; a repeated one happens once.
			t := time.Date(y, m, d+day, h, 0, 0, 0, after.Location())
			if t.Hour() != h {
				// Go may answer with the hour before the gap.
				t = time.Date(y, m, d+day, h+1, 0, 0, 0, after.Location())
			}
			if t.After(after) {
				return t
			}
		}
	}
	return time.Time{}
}
