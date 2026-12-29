package web

import (
	"fmt"
	"html/template"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

// ---- Times ----

func (s *server) zone() *time.Location {
	if z := s.backend.Zone(); z != nil {
		return z
	}
	return time.Local
}

// zoneName is what the foot of the page shows, such as "Europe/Vienna, UTC+01:00".
func (s *server) zoneName() string {
	z := s.zone()
	offset := "UTC" + time.Now().In(z).Format("-07:00")
	name := z.String()
	if name == "Local" || name == "" {
		return "server time, " + offset
	}
	if name == "UTC" {
		return "UTC"
	}
	return name + ", " + offset
}

const exactLayout = "Mon 2 Jan 2006, 15:04:05 MST"

func (s *server) exact(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return t.In(s.zone()).Format(exactLayout)
}

// relative writes a time as "4 min ago" with the exact time in the title.
func (s *server) relative(t time.Time) template.HTML {
	if t.IsZero() {
		return `<span class="none">never</span>`
	}
	local := t.In(s.zone())
	return template.HTML(`<time datetime="` + t.UTC().Format(time.RFC3339) +
		`" title="` + template.HTMLEscapeString(local.Format(exactLayout)) + `">` +
		relativeWords(time.Now(), local) + `</time>`)
}

func relativeWords(now, t time.Time) string {
	d := now.Sub(t)
	past := d >= 0
	if !past {
		d = -d
	}
	var n string
	switch {
	case d < 45*time.Second:
		if past {
			return "just now"
		}
		return "in a moment"
	case d < time.Hour:
		n = strconv.Itoa(max(1, int(d.Round(time.Minute).Minutes()))) + " min"
	case d < 24*time.Hour:
		n = strconv.Itoa(int(d.Hours())) + " h"
	case d < 7*24*time.Hour:
		n = plural(int(d.Hours()/24), "day")
	case t.Year() == now.In(t.Location()).Year():
		return t.Format("2 Jan")
	default:
		return t.Format("2 Jan 2006")
	}
	if past {
		return n + " ago"
	}
	return "in " + n
}

// clock is the short form after "since": 09:00, Mon 09:00 or 12 Dec.
func (s *server) clock(t time.Time) string {
	now := time.Now().In(s.zone())
	t = t.In(s.zone())
	switch d := now.Sub(t); {
	case d < 24*time.Hour && t.YearDay() == now.YearDay():
		return t.Format("15:04")
	case d < 6*24*time.Hour:
		return t.Format("Mon 15:04")
	case t.Year() == now.Year():
		return t.Format("2 Jan")
	}
	return t.Format("2 Jan 2006")
}

// took is the length of a run.
func took(d time.Duration) string {
	switch {
	case d <= 0:
		return ""
	case d < time.Millisecond:
		return "under 1 ms"
	case d < time.Second:
		return strconv.Itoa(int(d.Milliseconds())) + " ms"
	case d < time.Minute:
		return strconv.FormatFloat(d.Seconds(), 'f', 1, 64) + " s"
	}
	return fmt.Sprintf("%d min %d s", int(d.Minutes()), int(d.Seconds())%60)
}

// span is a long time in whole units: "7 days", "12 hours". 0 is "forever".
func span(d time.Duration) string {
	const day = 24 * time.Hour
	switch {
	case d <= 0:
		return "forever"
	case d >= day && d%day == 0:
		return plural(int(d/day), "day")
	case d >= time.Hour:
		return plural(int(d.Hours()), "hour")
	}
	return plural(int(d.Minutes()), "minute")
}

// ---- Numbers and text ----

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return number(n) + " " + word + "s"
}

// number groups digits: 12 345.
func number(n int) string {
	s := strconv.Itoa(n)
	start := 0
	if n < 0 {
		start = 1
	}
	for i := len(s) - 3; i > start; i -= 3 {
		s = s[:i] + "\u202f" + s[i:]
	}
	return s
}

// countWord writes small numbers as words, for running text.
func countWord(n int) string {
	words := []string{"no", "one", "two", "three", "four", "five", "six", "seven", "eight", "nine", "ten", "eleven", "twelve"}
	if n >= 0 && n < len(words) {
		return words[n]
	}
	return number(n)
}

func sizeOf(n int) string {
	switch {
	case n < 1000:
		return plural(n, "byte")
	case n < 1000*1000:
		return strconv.FormatFloat(float64(n)/1000, 'f', 1, 64) + " kB"
	}
	return strconv.FormatFloat(float64(n)/1e6, 'f', 1, 64) + " MB"
}

// cut shortens text to at most n bytes at a character border.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return strings.TrimRightFunc(s[:n], unicode.IsSpace) + "…"
}

// isLink reports whether text is an address that is safe to link to.
func isLink(s string) bool {
	if len(s) > 2000 || !strings.HasPrefix(s, "http://") && !strings.HasPrefix(s, "https://") {
		return false
	}
	if strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return false
	}
	u, err := url.Parse(s)
	return err == nil && u.Host != ""
}

const summaryLength = 140

// Summarize gives one line about a payload for a list: its title or whatever
// comes closest, else the first fields. Backends use it for EventRow.Summary.
func Summarize(p *value.Map) string {
	for _, key := range []string{"title", "subject", "name", "headline", "message", "text", "summary", "description", "url"} {
		if s, ok := p.Get(key).(string); ok {
			if s = oneLine(s); s != "" {
				return cut(s, summaryLength)
			}
		}
	}
	var b strings.Builder
	for _, key := range p.Keys() {
		if b.Len() > summaryLength {
			break
		}
		var v string
		switch x := p.Get(key).(type) {
		case *value.Map:
			v = plural(x.Len(), "field")
		case []any:
			v = plural(len(x), "item")
		case nil:
			continue
		default:
			v = oneLine(value.ToS(x))
		}
		if b.Len() > 0 {
			b.WriteString(", ")
		}
		b.WriteString(key + ": " + cut(v, 60))
	}
	if b.Len() == 0 {
		return "Empty event"
	}
	return cut(b.String(), summaryLength)
}

func oneLine(s string) string {
	if len(s) > 4*summaryLength {
		s = cut(s, 4*summaryLength)
	}
	return strings.Join(strings.Fields(s), " ")
}

// ---- States ----

// The marks. Each has its own shape, and words always stand beside it.
var marks = map[string]template.HTML{
	"ok":     `<svg class="mark ok" viewBox="0 0 10 10" aria-hidden="true"><circle cx="5" cy="5" r="4"/></svg>`,
	"bad":    `<svg class="mark bad" viewBox="0 0 10 10" aria-hidden="true"><path d="M5 .8 9.600 9H.4z"/></svg>`,
	"warn":   `<svg class="mark warn" viewBox="0 0 10 10" aria-hidden="true"><path d="M5 .3 9.700 5 5 9.700.3 5z"/></svg>`,
	"off":    `<svg class="mark off" viewBox="0 0 10 10" aria-hidden="true"><path d="M1 4h8v2H1z"/></svg>`,
	"wait":   `<svg class="mark wait" viewBox="0 0 10 10" aria-hidden="true"><circle cx="5" cy="5" r="3.200"/></svg>`,
	"active": `<svg class="mark active" viewBox="0 0 10 10" aria-hidden="true"><path d="M2 .8 9.200 5 2 9.200z"/></svg>`,
}

// mark is a small coloured sign: ok, bad, warn, off, wait or active.
func mark(kind string) template.HTML { return marks[kind] }

func (s *server) stateWords(a AgentRow) string {
	if a.Running {
		return "Running now"
	}
	switch a.State {
	case Working:
		return "Working"
	case Failing:
		if a.Since.IsZero() {
			return "Failing"
		}
		return "Failing since " + s.clock(a.Since)
	case Disabled:
		return "Disabled"
	case Unsupported:
		return "Not supported"
	case Waiting:
		return "Not run yet"
	}
	return "Unknown"
}

func stateMark(a AgentRow) template.HTML {
	if a.Running {
		return marks["active"]
	}
	switch a.State {
	case Working:
		return marks["ok"]
	case Failing:
		return marks["bad"]
	case Unsupported:
		return marks["warn"]
	case Disabled:
		return marks["off"]
	}
	return marks["wait"]
}

func runWords(st RunStatus) string {
	switch st {
	case RunQueued:
		return "Waiting to start"
	case RunRunning:
		return "Running"
	case RunOK:
		return "Finished"
	case RunRetrying:
		return "Failed, will retry"
	case RunFailed:
		return "Failed"
	}
	return "Unknown"
}

// runMark warns for a run that finished but found nothing.
func runMark(r RunRow) template.HTML {
	switch r.Status {
	case RunRunning:
		return marks["active"]
	case RunOK:
		if r.Warning != "" {
			return marks["warn"]
		}
		return marks["ok"]
	case RunRetrying, RunFailed:
		return marks["bad"]
	}
	return marks["wait"]
}

func triggerWords(t string) string {
	switch t {
	case "check":
		return "Check"
	case "receive":
		return "Events received"
	case "web":
		return "Web request"
	}
	return t
}

func matchWords(ms []Match) string {
	parts := make([]string, len(ms))
	for i, m := range ms {
		parts[i] = m.Name + " " + number(m.Count)
	}
	return strings.Join(parts, ", ")
}

// kindWords puts spaces into a type name: "WebsiteAgent" becomes "Website".
func kindWords(t string) string {
	switch t {
	case "RssAgent":
		return "RSS"
	case "LlmAgent":
		return "AI step"
	case "DeDuplicationAgent":
		return "Deduplication"
	}
	short := strings.TrimSuffix(t, "Agent")
	if short == "" {
		return t
	}
	var b strings.Builder
	for i, r := range short {
		if i > 0 && unicode.IsUpper(r) && !unicode.IsUpper(rune(short[i-1])) {
			b.WriteByte(' ')
			r = unicode.ToLower(r)
		}
		b.WriteRune(r)
	}
	return b.String()
}

// ---- Schedules ----

// Schedule is one of Huginn's fixed schedules.
type Schedule struct{ Name, Words string }

// Schedules lists every schedule in the order of the form.
var Schedules = buildSchedules()

var scheduleByName = func() map[string]string {
	m := map[string]string{}
	for _, s := range Schedules {
		m[s.Name] = s.Words
	}
	return m
}()

func buildSchedules() []Schedule {
	all := []Schedule{{"never", "Never"}}
	for _, n := range []int{1, 2, 5, 10, 30} {
		all = append(all, Schedule{fmt.Sprintf("every_%dm", n), "Every " + unit(n, "minute")})
	}
	for _, n := range []int{1, 2, 5, 12} {
		all = append(all, Schedule{fmt.Sprintf("every_%dh", n), "Every " + unit(n, "hour")})
	}
	all = append(all,
		Schedule{"every_1d", "Every day at midnight"},
		Schedule{"every_2d", "Every 2 days"},
		Schedule{"every_7d", "Every Monday at midnight"},
		Schedule{"midnight", "Daily at 00:00"})
	for h := 1; h < 24; h++ {
		name := fmt.Sprintf("%dam", h)
		switch {
		case h == 12:
			name = "noon"
		case h > 12:
			name = fmt.Sprintf("%dpm", h-12)
		}
		all = append(all, Schedule{name, fmt.Sprintf("Daily at %02d:00", h)})
	}
	return all
}

func unit(n int, word string) string {
	if n == 1 {
		return word
	}
	return plural(n, word)
}

// scheduleWords puts a schedule's name into words. "" is no schedule.
func scheduleWords(name string) string {
	if name == "" {
		return "No schedule"
	}
	if w, ok := scheduleByName[name]; ok {
		return w
	}
	return name
}
