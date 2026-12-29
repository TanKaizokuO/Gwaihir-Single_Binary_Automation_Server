package scenario

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/antchfx/xpath"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/extract"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/rubyre"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

// Existing is what the caller already has.
type Existing struct {
	// Agents are the stored agents. Those whose guid is in the file are
	// compared with it.
	Agents []Agent
	// Links and ControlLinks are those already stored between Agents, as
	// indexes into it.
	Links        []Link
	ControlLinks []ControlLink
	// Credentials are the names of the stored credentials.
	Credentials []string
	// TimeZone is the server's zone, in which schedules run.
	TimeZone string
}

// Status is what an imported agent will do.
type Status int

// The statuses.
const (
	Works Status = iota
	Changed
	NeedsYou
	NotSupported
)

func (s Status) String() string {
	return [...]string{"Works", "Changed", "Needs you", "Not supported"}[s]
}

// Change is a value the import rewrites.
type Change struct{ Field, Old, New string }

// AgentReport is the report of one agent.
type AgentReport struct {
	Name, Type, GUID string // Type has no "Agents::"
	Status           Status
	Changes          []Change
	Problems         []agent.Problem
	// Warnings do not stop the agent from working.
	Warnings []string
	// Unchecked are the fields that hold Liquid and are only known at run time.
	Unchecked []string
	// Links name, each in a sentence, the links from this agent that the
	// import adds.
	Links []string
	// Exists is set when an agent with this guid is already stored; Differences
	// is empty if the two are the same.
	Exists      bool
	Differences []Difference
}

// Report says what an import would do.
type Report struct {
	Scenario string
	Agents   []AgentReport
	// MissingCredentials are used by the file and not stored.
	MissingCredentials []string
	// Scheduled are the names of the agents that run on a schedule, in TimeZone.
	Scheduled []string
	TimeZone  string
	Warnings  []string
}

// Count returns the number of agents with a status.
func (r *Report) Count(s Status) int {
	n := 0
	for _, a := range r.Agents {
		if a.Status == s {
			n++
		}
	}
	return n
}

// OK reports whether every agent would work.
func (r *Report) OK() bool { return r.Count(NeedsYou)+r.Count(NotSupported) == 0 }

// Summary is the totals as one sentence, without a full stop.
func (r *Report) Summary() string {
	plural := func(n int, one, many string) string {
		if n == 1 {
			return one
		}
		return many
	}
	total := len(r.Agents)
	var parts []string
	for _, p := range []struct {
		s         Status
		one, many string
	}{{Works, "works", "work"}, {Changed, "changed", "changed"}, {NeedsYou, "needs you", "need you"}, {NotSupported, "not supported", "not supported"}} {
		if n := r.Count(p.s); n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, plural(n, p.one, p.many)))
		}
	}
	out := fmt.Sprintf("%d %s", total, plural(total, "agent", "agents"))
	if len(parts) > 0 {
		out += ": " + strings.Join(parts, ", ")
	}
	return out
}

var schedules = func() []string {
	s := strings.Fields("every_1m every_2m every_5m every_10m every_30m every_1h every_2h every_5h every_12h every_1d every_2d every_7d midnight noon never")
	for h := 1; h <= 11; h++ {
		s = append(s, fmt.Sprintf("%dam", h), fmt.Sprintf("%dpm", h))
	}
	return s
}()

// Check reports what importing a file would do. It changes nothing.
func Check(f *File, existing Existing) *Report {
	r := &Report{Scenario: f.Scenario.Name, TimeZone: existing.TimeZone}
	stored := byGUID(existing.Agents)
	missing := map[string]bool{}
	var addresses bool
	for _, a := range f.Agents {
		incoming, line := checkAgent(a, existing.Credentials, missing)
		if old, ok := stored[a.GUID]; ok {
			line.Exists = true
			line.Differences = Diff(old, fillAbsent(old, incoming))
		}
		if incoming.Schedule != "" && incoming.Schedule != "never" && !incoming.Placeholder {
			r.Scheduled = append(r.Scheduled, a.Name)
		}
		if t := line.Type; !incoming.Placeholder && (t == "WebhookAgent" || t == "DataOutputAgent") {
			addresses = true
		}
		r.Agents = append(r.Agents, line)
	}
	nameLinks(r, f, existing)
	for name := range missing {
		r.MissingCredentials = append(r.MissingCredentials, name)
	}
	slices.Sort(r.MissingCredentials)
	if addresses {
		r.Warnings = append(r.Warnings, "Webhook and feed addresses contain an agent number, so they change on import. Update whatever calls or reads them.")
	}
	return r
}

// nameLinks notes every link that an import adds, on the agent it starts at.
// Links that are stored already are not new.
func nameLinks(r *Report, f *File, existing Existing) {
	type link struct {
		control  bool
		from, to string // guids
	}
	have := map[link]bool{}
	for _, l := range existing.Links {
		have[link{false, existing.Agents[l.Source].GUID, existing.Agents[l.Receiver].GUID}] = true
	}
	for _, l := range existing.ControlLinks {
		have[link{true, existing.Agents[l.Controller].GUID, existing.Agents[l.Target].GUID}] = true
	}
	add := func(control bool, from, to int, sentence string) {
		k := link{control, f.Agents[from].GUID, f.Agents[to].GUID}
		if !have[k] {
			have[k] = true // a file may hold a link twice
			r.Agents[from].Links = append(r.Agents[from].Links, fmt.Sprintf(sentence, f.Agents[to].Name))
		}
	}
	for _, l := range f.Links {
		add(false, l.Source, l.Receiver, "New link: its events will go to “%s”.")
	}
	for _, l := range f.ControlLinks {
		add(true, l.Controller, l.Target, "New link: it can control “%s”.")
	}
}

func byGUID(agents []Agent) map[string]Agent {
	m := map[string]Agent{}
	for _, a := range agents {
		if a.GUID != "" {
			m[a.GUID] = a
		}
	}
	return m
}

// checker collects what is found in one agent.
type checker struct {
	line *AgentReport
	// reported are the kinds of problem found here, so that the agent's own
	// Validate does not say them again.
	badPath, badRegexp bool
}

func (c *checker) problem(field, format string, args ...any) {
	c.line.Problems = append(c.line.Problems, agent.Problem{Field: field, Message: fmt.Sprintf(format, args...)})
}

func (c *checker) warn(format string, args ...any) {
	c.line.Warnings = append(c.line.Warnings, fmt.Sprintf(format, args...))
}

// literal returns a non-blank string value that can be checked now.
func (c *checker) literal(field string, v any) (string, bool) {
	s, ok := v.(string)
	if !ok || strings.TrimSpace(s) == "" {
		return "", false
	}
	if hasLiquid(s) {
		c.line.Unchecked = append(c.line.Unchecked, field)
		return "", false
	}
	return s, true
}

func hasLiquid(s string) bool { return strings.Contains(s, "{{") || strings.Contains(s, "{%") }

// path rewrites the JSONPath under key, if it is there.
func (c *checker) path(field string, m *value.Map, key string, legacy bool) {
	s, ok := c.literal(field, m.Get(key))
	if !ok {
		return
	}
	out, err := RewritePath(s)
	switch {
	case err != nil:
		c.badPath = true
		c.problem(field, "JSONPath %q cannot be rewritten safely: %v", s, err)
	case out != s:
		m.Set(key, out)
		c.line.Changes = append(c.line.Changes, Change{field, s, out})
	default:
		if why := legacyDoubt(s); why != "" {
			if legacy {
				c.problem(field, "check the JSONPath %q: %s", s, why)
			} else {
				c.warn("%s: check the JSONPath %q if it came from an older Huginn: %s", field, s, why)
			}
		}
	}
}

func (c *checker) regexp(field string, v any) {
	s, ok := c.literal(field, v)
	if !ok {
		return
	}
	if _, err := rubyre.Compile(s, false); err != nil {
		c.badRegexp = true
		c.problem(field, "regular expression cannot run here: %v", err)
	}
}

func (c *checker) xpath(field, expression string) {
	err := func() (err error) {
		defer func() {
			if p := recover(); p != nil {
				err = fmt.Errorf("%v", p)
			}
		}()
		_, err = xpath.Compile(expression)
		return err
	}()
	if err != nil {
		c.problem(field, "XPath %q cannot run here: %v", expression, err)
	}
}

// checkAgent returns the agent as it would be imported, with old-style paths
// rewritten, and its report. Names of unknown credentials are added to missing.
func checkAgent(a Agent, credentials []string, missing map[string]bool) (Agent, AgentReport) {
	line := AgentReport{Name: a.Name, GUID: a.GUID, Type: strings.TrimPrefix(a.Type, "Agents::")}
	code, info, known := agent.Lookup(a.Type)
	if !known {
		a.Placeholder = true
		line.Status = NotSupported
		line.Warnings = []string{"Imported as a placeholder: it is shown, does nothing and is exported unchanged."}
		return a, line
	}
	a.Placeholder = false
	c := &checker{line: &line}
	opts := copyMap(a.Options)
	a.Options = opts
	legacy := agent.IsTrue(opts.Get("use_legacy_jsonpath"))
	if legacy {
		c.warn("use_legacy_jsonpath is on. Gwaihir always reads JSONPath as RFC 9535.")
	}

	switch line.Type {
	case "WebsiteAgent":
		c.website(opts, legacy)
	case "TriggerAgent":
		rules, _ := opts.Get("rules").([]any)
		for i, rule := range rules {
			m, ok := rule.(*value.Map)
			if !ok {
				continue
			}
			field := fmt.Sprintf("rules[%d]", i)
			c.path(field+".path", m, "path", legacy)
			if kind, _ := m.Get("type").(string); kind == "regex" || kind == "!regex" {
				if list, ok := m.Get("value").([]any); ok {
					for _, v := range list {
						c.regexp(field+".value", v)
					}
				} else {
					c.regexp(field+".value", m.Get("value"))
				}
			}
		}
	case "LlmAgent":
		if name, ok := c.literal("credential", opts.Get("credential")); ok && !slices.Contains(credentials, name) {
			missing[name] = true
			c.problem("credential", "the credential %q is missing: add it before enabling the agent", name)
		}
	case "WebhookAgent":
		c.path("payload_path", opts, "payload_path", legacy)
	case "EventFormattingAgent":
		// A matcher's path is a Liquid template, not a JSONPath.
		matchers, _ := opts.Get("matchers").([]any)
		for i, v := range matchers {
			if m, ok := v.(*value.Map); ok {
				c.regexp(fmt.Sprintf("matchers[%d].regexp", i), m.Get("regexp"))
			}
		}
	}
	c.unsupported(line.Type, opts)
	c.templates(opts, credentials, missing)

	if a.Schedule != "" && !slices.Contains(schedules, a.Schedule) {
		c.problem("schedule", "unknown schedule %q", a.Schedule)
	}
	switch {
	case line.Type == "EmailAgent" || line.Type == "EmailDigestAgent":
		c.warn("Sends mail once enabled.")
	case info.OneByOne || line.Type == "LlmAgent":
		c.warn("Calls an outside service once enabled.")
	}

	for _, p := range validate(code, opts) {
		if c.badPath && strings.HasPrefix(p.Message, "JSONPath must use") {
			continue
		}
		if c.badRegexp && strings.HasPrefix(p.Message, "invalid regexp") {
			continue
		}
		line.Problems = append(line.Problems, p)
	}

	switch {
	case len(line.Problems) > 0:
		line.Status = NeedsYou
	case len(line.Changes) > 0:
		line.Status = Changed
	}
	return a, line
}

func validate(code agent.Agent, opts *value.Map) (out []agent.Problem) {
	defer func() {
		if p := recover(); p != nil {
			out = []agent.Problem{{Message: fmt.Sprintf("the options cannot be read: %v", p)}}
		}
	}()
	return code.Validate(copyMap(opts))
}

// extractionType is the type WebsiteAgent reads a page as.
func extractionType(opts *value.Map) string {
	if t := opts.Get("type"); t != nil {
		return agent.Str(t)
	}
	url := strings.ToLower(agent.Str(opts.Get("url")))
	switch {
	case strings.HasSuffix(url, ".rss") || strings.HasSuffix(url, ".xml"):
		return "xml"
	case strings.HasSuffix(url, ".json"):
		return "json"
	case strings.HasSuffix(url, ".txt") || strings.HasSuffix(url, ".text"):
		return "text"
	}
	return "html"
}

func (c *checker) website(opts *value.Map, legacy bool) {
	kind := extractionType(opts)
	extractions := agent.Map(opts.Get("extract"))
	for _, name := range extractions.Keys() {
		d := agent.Map(extractions.Get(name))
		if d == nil {
			continue
		}
		field := "extract." + name + "."
		switch {
		case hasLiquid(kind):
			c.line.Unchecked = append(c.line.Unchecked, "extract."+name)
		case kind == "json":
			c.path(field+"path", d, "path", legacy)
		case kind == "text":
			c.regexp(field+"regexp", d.Get("regexp"))
		default:
			if css, ok := c.literal(field+"css", d.Get("css")); ok {
				if x, err := extract.CSSToXPath(css, ""); err != nil {
					c.problem(field+"css", "CSS selector %q cannot run here: %v", css, err)
				} else {
					c.xpath(field+"css", x)
				}
			} else if x, ok := c.literal(field+"xpath", d.Get("xpath")); ok && d.Get("css") == nil {
				c.xpath(field+"xpath", x)
			}
			if v, ok := c.literal(field+"value", d.Get("value")); ok {
				c.xpath(field+"value", v)
			}
		}
	}
}

// unsupported names what Huginn acts on, or saves without a word, and Gwaihir's
// own validation lets pass.
func (c *checker) unsupported(kind string, opts *value.Map) {
	if kind == "WebsiteAgent" && !agent.Present(opts.Get("mode")) {
		c.problem("mode", "without a mode every run fails, in Huginn too: set it to on_change, merge or all")
	}
}

var (
	credentialTag    = regexp.MustCompile(`\{%-?\s*credential\s+(.*?)\s*-?%\}`)
	credentialFilter = regexp.MustCompile(`\{\{-?\s*(?:'([^']*)'|"([^"]*)")\s*\|\s*credential\b`)
	regexFilter      = regexp.MustCompile(`\|\s*(?:regex_replace|regex_replace_first|regex_extract)\s*:\s*(?:'([^']*)'|"([^"]*)")`)
	regexTag         = regexp.MustCompile(`\{%-?\s*regex_replace(?:_first)?\s+(?:'([^']*)'|"([^"]*)")\s+in\b`)
	oldPlaceholder   = regexp.MustCompile(`<\$\.[^<>]*>`)
)

// templates looks through every string of the options for what Liquid will
// need when it runs.
func (c *checker) templates(opts *value.Map, credentials []string, missing map[string]bool) {
	seen := map[string]bool{}
	var walk func(field string, v any)
	walk = func(field string, v any) {
		switch x := v.(type) {
		case *value.Map:
			for _, k := range x.Keys() {
				walk(strings.TrimPrefix(field+"."+k, "."), x.Get(k))
			}
		case []any:
			for i, e := range x {
				walk(fmt.Sprintf("%s[%d]", field, i), e)
			}
		case string:
			if oldPlaceholder.MatchString(x) {
				c.warn("%s: %q is the syntax from before Liquid and is used as written.", field, oldPlaceholder.FindString(x))
			}
			if !hasLiquid(x) {
				return
			}
			for _, re := range []*regexp.Regexp{credentialTag, credentialFilter} {
				for _, m := range re.FindAllStringSubmatch(x, -1) {
					name := strings.TrimSpace(strings.Join(m[1:], ""))
					if slices.Contains(credentials, name) || seen[name] {
						continue
					}
					seen[name] = true
					missing[name] = true
					c.problem(field, "the credential %q is missing: add it before enabling the agent", name)
				}
			}
			for _, re := range []*regexp.Regexp{regexFilter, regexTag} {
				for _, m := range re.FindAllStringSubmatch(x, -1) {
					if _, err := rubyre.Compile(m[1]+m[2], false); err != nil {
						c.badRegexp = true
						c.problem(field, "regular expression cannot run here: %v", err)
					}
				}
			}
		}
	}
	walk("", opts)
}

// copyMap copies the maps and lists of m, so that a rewrite leaves m alone.
func copyMap(m *value.Map) *value.Map {
	out, _ := deepCopy(m).(*value.Map)
	if out == nil {
		out = value.NewMap()
	}
	return out
}

func deepCopy(v any) any {
	switch x := v.(type) {
	case *value.Map:
		if x == nil {
			return value.NewMap()
		}
		out := value.NewMap()
		for _, k := range x.Keys() {
			out.Set(k, deepCopy(x.Get(k)))
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = deepCopy(e)
		}
		return out
	}
	return v
}
