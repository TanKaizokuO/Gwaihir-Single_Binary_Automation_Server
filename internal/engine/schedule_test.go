package engine

import (
	"testing"
	"time"
	_ "time/tzdata"
)

func zone(t *testing.T, name string) *time.Location {
	t.Helper()
	l, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

const layout = "2006-01-02 15:04 Mon"

func TestNextUsesUpstreamClockTimes(t *testing.T) {
	utc := time.UTC
	after := time.Date(2026, 3, 14, 15, 9, 26, 0, utc) // a Saturday
	for schedule, want := range map[string]string{
		"every_1m":  "2026-03-14 15:10 Sat",
		"every_2m":  "2026-03-14 15:10 Sat",
		"every_5m":  "2026-03-14 15:10 Sat",
		"every_10m": "2026-03-14 15:10 Sat",
		"every_30m": "2026-03-14 15:30 Sat",
		"every_1h":  "2026-03-14 16:00 Sat",
		"every_2h":  "2026-03-14 16:00 Sat",
		"every_5h":  "2026-03-14 20:00 Sat",
		"every_12h": "2026-03-15 00:00 Sun",
		"every_1d":  "2026-03-15 00:00 Sun",
		"every_2d":  "2026-03-15 00:00 Sun",
		"every_7d":  "2026-03-16 00:00 Mon",
		"midnight":  "2026-03-15 00:00 Sun",
		"noon":      "2026-03-15 12:00 Sun",
		"1am":       "2026-03-15 01:00 Sun",
		"11am":      "2026-03-15 11:00 Sun",
		"4pm":       "2026-03-14 16:00 Sat",
		"11pm":      "2026-03-14 23:00 Sat",
	} {
		if got := Next(schedule, after).Format(layout); got != want {
			t.Errorf("Next(%q) = %s, want %s", schedule, got, want)
		}
	}
	for _, schedule := range []string{"never", "", "12am", "13pm", "0am", "every_3m", "01am"} {
		if got := Next(schedule, after); !got.IsZero() {
			t.Errorf("Next(%q) = %s, want none", schedule, got)
		}
	}
}

func TestNextAtABoundaryMovesOn(t *testing.T) {
	at := time.Date(2026, 3, 14, 15, 0, 0, 0, time.UTC)
	for schedule, want := range map[string]time.Duration{"every_1m": time.Minute, "every_1h": time.Hour, "3pm": 24 * time.Hour} {
		if got := Next(schedule, at).Sub(at); got != want {
			t.Errorf("Next(%q) is %s later, want %s", schedule, got, want)
		}
	}
}

func TestNextEveryTwoDaysRunsOnOddDays(t *testing.T) {
	// The 31st and the 1st are both odd, as in upstream's */2.
	at := time.Date(2026, 3, 29, 12, 0, 0, 0, time.UTC)
	for _, want := range []int{31, 1, 3} {
		if at = Next("every_2d", at); at.Day() != want {
			t.Fatalf("day = %d, want %d", at.Day(), want)
		}
	}
}

func TestNextCountsStepsOnTheLocalClock(t *testing.T) {
	after := time.Date(2026, 3, 14, 15, 9, 26, 0, zone(t, "Asia/Kolkata"))
	for schedule, want := range map[string]string{"every_1h": "16:00", "every_30m": "15:30", "every_10m": "15:10"} {
		if got := Next(schedule, after).Format("15:04"); got != want {
			t.Errorf("Next(%q) = %s, want %s", schedule, got, want)
		}
	}
}

func TestNextAcrossDaylightSaving(t *testing.T) {
	ny := zone(t, "America/New_York")
	// 02:00 does not exist on 8 March 2026: it runs at 03:00.
	got := Next("2am", time.Date(2026, 3, 8, 0, 30, 0, 0, ny))
	if got.Format("01-02 15:04") != "03-08 03:00" {
		t.Errorf("skipped hour: got %s", got)
	}
	// 01:00 happens twice on 1 November 2026: it runs once.
	first := Next("1am", time.Date(2026, 11, 1, 0, 30, 0, 0, ny))
	if second := Next("1am", first); second.Day() != 2 {
		t.Errorf("repeated hour ran twice: %s then %s", first, second)
	}
	// Minute schedules keep going through the repeated hour.
	at := time.Date(2026, 11, 1, 0, 59, 0, 0, ny)
	for range 180 {
		next := Next("every_1m", at)
		if next.Sub(at) != time.Minute {
			t.Fatalf("every_1m jumped from %s to %s", at, next)
		}
		at = next
	}
}
