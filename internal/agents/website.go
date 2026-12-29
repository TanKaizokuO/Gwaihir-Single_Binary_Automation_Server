package agents

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/extract"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/fetch"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/liquid"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/rubyre"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

// Website is Huginn's WebsiteAgent.
type Website struct{}

func init() {
	agent.Register(agent.TypeInfo{
		Name: "WebsiteAgent", Summary: "Reads a web page, XML, JSON or text and makes events from what it finds.",
		Schedule: true, Receives: true, Creates: true, OneByOne: false,
		DefaultSchedule: "every_12h",
		DefaultOptions:  `{"url":"https://example.com/","type":"html","mode":"on_change","expected_update_period_in_days":2,"extract":{"title":{"css":"h1","value":"string(.)"}}}`,
	}, Website{})
}

const (
	uniquenessLookBack = 200
	uniquenessFactor   = 3
	userAgent          = "Gwaihir - https://github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server"
)

var (
	positive  = regexp.MustCompile(`^\s*\+?0*[1-9][0-9]*\s*$`)
	digits    = regexp.MustCompile(`^\d+$`)
	httpURL   = regexp.MustCompile(`(?i)^https?://`)
	xmlSuffix = regexp.MustCompile(`(?i)\.(rss|xml)$`)
	jsonExt   = regexp.MustCompile(`(?i)\.json$`)
	textExt   = regexp.MustCompile(`(?i)\.(txt|text)$`)
)

func extractionType(opts *value.Map) string {
	if t := opts.Get("type"); t != nil {
		return agent.Str(t)
	}
	url := agent.Str(opts.Get("url"))
	switch {
	case xmlSuffix.MatchString(url):
		return "xml"
	case jsonExt.MatchString(url):
		return "json"
	case textExt.MatchString(url):
		return "text"
	}
	return "html"
}

// wholeDays takes a number of days above zero: 2, 2.0 or "2".
func wholeDays(v any) bool {
	switch v.(type) {
	case float64, value.Float:
		f := value.ToF(v)
		return f >= 1 && f == math.Trunc(f)
	}
	return positive.MatchString(agent.Str(v))
}

// pageAddress is the address that is asked for, with the characters a URI
// cannot hold percent-encoded. With plain, from disable_url_encoding, the query
// stays as written but for its spaces, as PostAgent sends its data.
func pageAddress(address string, plain bool) (*url.URL, error) {
	u, err := liquid.NormalizeURI(address)
	if err != nil || !plain {
		return u, err
	}
	before, _, _ := strings.Cut(address, "#")
	if _, query, ok := strings.Cut(before, "?"); ok {
		u.RawQuery = strings.ReplaceAll(query, " ", "%20")
	}
	return u, nil
}

// Validate is Huginn's validate_options for this type.
func (Website) Validate(opts *value.Map) []agent.Problem {
	var out []agent.Problem
	add := func(field, format string, args ...any) {
		out = append(out, agent.Problem{Field: field, Message: fmt.Sprintf(format, args...)})
	}
	if !agent.Present(opts.Get("url")) && !agent.Present(opts.Get("url_from_event")) && !agent.Present(opts.Get("data_from_event")) {
		add("url", "either url, url_from_event, or data_from_event are required")
	}
	if v := opts.Get("expected_update_period_in_days"); !agent.Present(v) {
		add("expected_update_period_in_days", "expected_update_period_in_days is required")
	} else if !wholeDays(v) {
		add("expected_update_period_in_days", "Invalid expected_update_period_in_days format")
	}
	kind := extractionType(opts)
	switch extractions := opts.Get("extract").(type) {
	case *value.Map:
		for _, name := range extractions.Keys() {
			d := agent.Map(extractions.Get(name))
			if d == nil {
				add("extract", "extract must be a hash of hashes.")
				continue
			}
			isString := func(key string) bool { _, ok := d.Get(key).(string); return ok }
			switch {
			case kind == "html" || kind == "xml":
				for _, k := range d.Keys() {
					if !slices.Contains([]string{"css", "xpath", "value", "repeat", "hidden", "raw", "single_array"}, k) {
						add("extract", "Unknown key %q in extraction details", k)
					}
				}
				if d.Get("css") != nil && !isString("css") || d.Get("css") == nil && !isString("xpath") {
					add("extract", "all extractions must have a css or xpath attribute (%s)", name)
				}
				if d.Get("value") != nil && !isString("value") {
					add("extract", "Wrong type of \"value\" value in extraction details for %s", name)
				}
			case kind == "json":
				if !isString("path") {
					add("extract", "all extractions must have a path attribute (%s)", name)
				} else if !validPath(agent.Str(d.Get("path"))) {
					add("extract", "JSONPath must use RFC 9535 syntax")
				}
			case kind == "text":
				var re *rubyre.Regexp
				if !isString("regexp") {
					add("extract", "all extractions must have a regexp attribute (%s)", name)
				} else if r, err := rubyre.Compile(agent.Str(d.Get("regexp")), false); err != nil {
					add("extract", "invalid regexp for %s: %v", name, err)
				} else {
					re = r
				}
				switch i := d.Get("index").(type) {
				case int:
				case string:
					if !digits.MatchString(i) && re != nil && !slices.Contains(re.Names(), i) {
						add("extract", "no named capture %q found in regexp for %s", i, name)
					}
				case nil:
					add("extract", "all extractions must have an index attribute (%s)", name)
				default:
					add("extract", "Wrong type of \"index\" value in extraction details for %s", name)
				}
			case !strings.Contains(kind, "{"):
				add("type", "Unknown extraction type %q", kind)
			}
		}
	case nil:
		if kind != "json" {
			add("extract", "extract is required for all types except json")
		}
	default:
		add("extract", "extract must be a hash")
	}
	if t := opts.Get("template"); agent.Present(t) && agent.Map(t) == nil {
		add("template", "template must be a hash of strings.")
	}
	if c := opts.Get("http_success_codes"); agent.Present(c) {
		list, ok := c.([]any)
		if !ok {
			add("http_success_codes", "http_success_codes must be an array")
		}
		seen := map[string]bool{}
		for _, e := range list {
			if key := value.Dump(e); seen[key] {
				add("http_success_codes", "duplicate http code found")
			} else {
				seen[key] = true
			}
			if !digits.MatchString(agent.Str(e)) {
				add("http_success_codes", "please make sure to use only numeric values for code")
			}
		}
	}
	if v := opts.Get("user_agent"); agent.Present(v) {
		if _, ok := v.(string); !ok {
			add("user_agent", "user_agent must be a string")
		}
	}
	if v := opts.Get("disable_ssl_verification"); v != nil && v != "" && agent.Boolify(v) == nil {
		add("disable_ssl_verification", "if provided, disable_ssl_verification must be true or false")
	}
	if v := opts.Get("headers"); agent.Present(v) && agent.Map(v) == nil {
		add("headers", "if provided, headers must be a hash")
	}
	if v := opts.Get("basic_auth"); !strings.Contains(agent.Str(v), "{") {
		if _, _, _, err := basicAuth(v); err != nil {
			add("basic_auth", "%v", err)
		}
	}
	if v := opts.Get("force_encoding"); agent.Present(v) {
		if name, ok := v.(string); !ok {
			add("force_encoding", "force_encoding must be a string")
		} else if !strings.Contains(name, "{") && !extract.KnownEncoding(name) {
			add("force_encoding", "Unknown encoding: %q", name)
		}
	}
	if m := opts.Get("mode"); agent.Present(m) && !slices.Contains([]any{"on_change", "all", "merge"}, m) {
		add("mode", "mode must be set to on_change, all or merge")
	}
	if v := opts.Get("uniqueness_look_back"); agent.Present(v) && !positive.MatchString(agent.Str(v)) {
		add("uniqueness_look_back", "Invalid uniqueness_look_back format")
	}
	return out
}

type websiteRun struct {
	ctx context.Context
	in  agent.Input
	out agent.Output
}

// Run checks the configured pages, or handles each received event.
//
// As in Huginn, a page that fails is logged as an error and the others are
// still handled, so the run itself succeeds.
func (Website) Run(ctx context.Context, in agent.Input) (agent.Output, error) {
	w := &websiteRun{ctx: ctx, in: in}
	if in.Trigger == agent.Check {
		scope := in.Env.Scope
		opts, err := agent.Interpolate(ctx, in.Options, scope)
		if err != nil {
			return w.out, err
		}
		w.checkURLs(opts.Get("url"), value.NewMap(), scope)
		return w.out, ctx.Err()
	}
	for _, event := range in.Events {
		made := len(w.out.Events)
		if err := w.receive(event); err != nil {
			return w.out, err
		}
		for i := made; i < len(w.out.Events); i++ {
			w.out.Events[i].Parent = event.ID
		}
	}
	return w.out, ctx.Err()
}

func (w *websiteRun) receive(event agent.Event) error {
	scope := agent.EventScope(w.in.Env, event)
	opts, err := agent.Interpolate(w.ctx, w.in.Options, scope)
	if err != nil {
		return err
	}
	existing := value.NewMap()
	if agent.Str(opts.Get("mode")) == "merge" {
		existing = event.Payload
	}
	if from := w.in.Options.Get("data_from_event"); agent.Present(from) {
		data, err := liquid.Interpolate(w.ctx, from, scope)
		if err != nil {
			return err
		}
		if !agent.Present(data) {
			w.in.Env.Logf(agent.Error, "No data was found in the Event payload using the template %s", agent.Str(from))
			return nil
		}
		s := withExtra(scope, map[string]any{"_response_": responseFromEvent(event.Payload)})
		var url any
		if u := event.Payload.Get("url"); agent.Present(u) {
			url = u
		}
		if err := w.handleData(agent.Str(data), "", "", url, existing, s); err != nil {
			w.in.Env.Logf(agent.Error, "Error when handling event data: %v", err)
		}
		return nil
	}
	var url any
	if tmpl := w.in.Options.Get("url_from_event"); agent.Present(tmpl) {
		if url, err = liquid.Interpolate(w.ctx, tmpl, scope); err != nil {
			return err
		}
	} else {
		url = opts.Get("url")
	}
	w.checkURLs(url, existing, scope)
	return nil
}

func withExtra(s *liquid.Scope, extra map[string]any) *liquid.Scope {
	c := s.With(s.Data, s.EventCreatedAt)
	c.Extra = extra
	return c
}

func (w *websiteRun) checkURLs(urls any, existing *value.Map, scope *liquid.Scope) {
	if !agent.Present(urls) {
		return
	}
	list, ok := urls.([]any)
	if !ok {
		list = []any{urls}
	}
	for _, u := range list {
		if err := w.checkURL(u, existing, scope); err != nil {
			w.in.Env.Logf(agent.Error, "Error when fetching url: %v", err)
		}
	}
}

func (w *websiteRun) checkURL(u any, existing *value.Map, scope *liquid.Scope) error {
	address, ok := u.(string)
	if !ok || !httpURL.MatchString(address) {
		w.in.Env.Logf(agent.Error, "Ignoring a non-HTTP url: %q", agent.Str(u))
		return nil
	}
	opts, err := agent.Interpolate(w.ctx, w.in.Options, scope)
	if err != nil {
		return err
	}
	uri, err := pageAddress(address, agent.IsTrue(opts.Get("disable_url_encoding")))
	if err != nil {
		return err
	}
	address = uri.String()
	header, err := requestHeader(opts)
	if err != nil {
		return err
	}
	res, err := w.in.Env.Fetch(w.ctx, fetch.Request{
		URL:        address,
		Header:     header,
		NoRedirect: agent.IsTrue(opts.Get("disable_redirect_follow")),
		Insecure:   agent.IsTrue(opts.Get("disable_ssl_verification")),
	})
	if err != nil {
		return err
	}
	w.in.Env.Logf(agent.Info, "Fetched %s: HTTP %d, %d bytes", uri.Redacted(), res.Status, len(res.Body))
	if !successful(res.Status, w.in.Options.Get("http_success_codes")) {
		return fmt.Errorf("Failed: status %d", res.Status)
	}
	body := res.Body
	if agent.Str(opts.Get("unzip")) == "gzip" {
		if unzipped, err := gunzip(body); err != nil {
			if errors.Is(err, fetch.ErrTooLarge) {
				return err
			}
			w.in.Env.Logf(agent.Info, "Not unzipped: %v", err)
		} else {
			body = unzipped
		}
	}
	s := withExtra(scope, map[string]any{"_url_": address, "_response_": &response{res.Status, res.Header, res.URL}})
	return w.handleData(string(body), res.Header.Get("Content-Type"), "body", res.URL, existing, s)
}

// gunzip unpacks a gzip body, to no more than a page may have.
func gunzip(body []byte) ([]byte, error) {
	r, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	out, err := io.ReadAll(io.LimitReader(r, fetch.MaxBody+1))
	if err != nil {
		return nil, err
	}
	if len(out) > fetch.MaxBody {
		return nil, fetch.ErrTooLarge
	}
	return out, nil
}

func successful(status int, codes any) bool {
	if status >= 200 && status < 300 {
		return true
	}
	list, _ := codes.([]any)
	for _, c := range list {
		if agent.Str(c) == strconv.Itoa(status) {
			return true
		}
	}
	return false
}

func requestHeader(opts *value.Map) (http.Header, error) {
	h := http.Header{}
	if m := agent.Map(opts.Get("headers")); m != nil {
		for _, k := range m.Keys() {
			h.Set(k, agent.Str(m.Get(k)))
		}
	}
	ua := userAgent
	if v := opts.Get("user_agent"); agent.Present(v) {
		ua = agent.Str(v)
	}
	h.Set("User-Agent", ua)
	// Huginn's HTTP library sends this by default.
	if h.Get("Accept") == "" {
		h.Set("Accept", "*/*")
	}
	user, pass, given, err := basicAuth(opts.Get("basic_auth"))
	if err != nil {
		return nil, err
	}
	if given {
		h.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(user+":"+pass)))
	}
	return h, nil
}

// basicAuth reads the basic_auth option: "user:password" or a list of two.
func basicAuth(option any) (user, pass string, given bool, err error) {
	bad := errors.New("bad value for basic_auth")
	switch v := option.(type) {
	case nil:
		return "", "", false, nil
	case []any:
		if len(v) == 2 {
			return agent.Str(v[0]), agent.Str(v[1]), true, nil
		}
	case string:
		if v == "" {
			return "", "", false, nil
		}
		if user, pass, ok := strings.Cut(v, ":"); ok {
			return user, pass, true, nil
		}
	}
	return "", "", false, bad
}

// parsing lets no more pages be parsed at once than there are CPUs.
var parsing = make(chan struct{}, runtime.NumCPU())

// handleData is Huginn's handle_data. source is "body" for a fetched page,
// whose encoding still has to be worked out.
func (w *websiteRun) handleData(body, contentType, source string, url any, existing *value.Map, scope *liquid.Scope) error {
	opts, err := agent.Interpolate(w.ctx, w.in.Options, scope)
	if err != nil {
		return err
	}
	kind := extractionType(opts)
	if source == "body" {
		force := ""
		if agent.Present(opts.Get("force_encoding")) {
			force = agent.Str(opts.Get("force_encoding"))
		}
		if body, err = extract.Text([]byte(body), contentType, force, kind); err != nil {
			return err
		}
	}
	extractions := agent.Map(opts.Get("extract"))

	select {
	case parsing <- struct{}{}:
	case <-w.ctx.Done():
		return w.ctx.Err()
	}
	release := sync.OnceFunc(func() { <-parsing })
	defer release()

	var jsonDoc any
	var doc *extract.Doc
	switch kind {
	case "json":
		jsonDoc, err = value.Decode([]byte(body))
	case "html":
		doc, err = extract.ParseHTML(body)
	case "xml":
		keep := true
		if opts.Get("use_namespaces") != nil {
			keep = agent.IsTrue(opts.Get("use_namespaces"))
		} else {
			for _, name := range extractions.Keys() {
				if _, ok := agent.Map(extractions.Get(name)).Lookup("xpath"); ok {
					keep = false
				}
			}
		}
		doc, err = extract.ParseXML(body, keep)
	case "text":
	default:
		return fmt.Errorf("Unknown extraction type: %s", kind)
	}
	if err != nil {
		return err
	}

	if extractions.Len() == 0 && kind == "json" {
		m, ok := jsonDoc.(*value.Map)
		if !ok {
			return errors.New("the JSON document is not an object")
		}
		previous, err := w.previous(opts, 1)
		if err != nil {
			return err
		}
		return w.store(opts, previous, m, existing)
	}
	if extractions == nil {
		return errors.New("extract is required")
	}

	columns, size, hidden, err := w.extractEach(extractions, kind, body, jsonDoc, doc)
	release()
	if err != nil {
		return err
	}
	previous, err := w.previous(opts, size)
	if err != nil {
		return err
	}
	template := agent.Map(w.in.Options.Get("template"))
	for i := range size {
		extracted := value.NewMap()
		for j, name := range extractions.Keys() {
			c := columns[j]
			if c.repeat {
				extracted.Set(name, c.first())
			} else {
				extracted.Set(name, c.values[i])
			}
		}
		result := extracted.Clone()
		for _, name := range hidden {
			result.Delete(name)
		}
		if template.Len() > 0 {
			// The template sees the extracted values over everything else.
			data := extracted
			if scope.Data != nil {
				data = scope.Data.Merge(extracted)
			}
			rendered, err := agent.Interpolate(w.ctx, template, scope.With(data, scope.EventCreatedAt))
			if err != nil {
				return err
			}
			result = result.Merge(rendered)
		}
		if err := w.store(opts, previous, result, existing); err != nil {
			return err
		}
		if len(w.out.Events) > maxEvents {
			return errors.New("too many events in one run")
		}
	}
	return nil
}

const maxEvents = 10_000

type column struct {
	values []any
	repeat bool
}

func (c column) first() any {
	if len(c.values) > 0 {
		return c.values[0]
	}
	return nil
}

func (w *websiteRun) extractEach(extractions *value.Map, kind, body string, jsonDoc any, doc *extract.Doc) (columns []column, size int, hidden []string, err error) {
	size = -1
	for _, name := range extractions.Keys() {
		d := agent.Map(extractions.Get(name))
		if d == nil {
			return nil, 0, nil, errors.New("extract must be a hash of hashes")
		}
		var values []any
		switch kind {
		case "json":
			path := agent.Str(d.Get("path"))
			if rest, ok := strings.CutPrefix(path, "escape "); ok {
				values, err = extract.JSONPath(jsonDoc, rest)
				for i, v := range values {
					values[i] = escape(agent.Str(v))
				}
			} else {
				values, err = extract.JSONPath(jsonDoc, path)
			}
		case "text":
			values, err = extract.Regexp(body, agent.Str(d.Get("regexp")), d.Get("index"))
		default:
			m := extract.Markup{Raw: agent.IsTrue(d.Get("raw"))}
			if v := d.Get("value"); v != nil {
				m.Value = agent.Str(v)
			}
			if css := d.Get("css"); css != nil {
				m.CSS = agent.Str(css)
			} else if x := d.Get("xpath"); x != nil {
				m.XPath = agent.Str(x)
			}
			values, err = doc.Values(m)
		}
		if err != nil {
			return nil, 0, nil, fmt.Errorf("extractor %q: %w", name, err)
		}
		matches := len(values)
		if kind != "json" && kind != "text" && agent.IsTrue(d.Get("single_array")) {
			values = []any{values}
		}
		w.in.Env.Logf(agent.Info, "Extractor %q: %d match(es)", name, matches)
		w.in.Env.Match(name, matches)
		c := column{values: values, repeat: agent.IsTrue(d.Get("repeat"))}
		if !c.repeat {
			if size >= 0 && size != len(values) {
				agentName := ""
				if s := w.in.Env.Scope; s != nil && s.Agent != nil {
					agentName = s.Agent.Name
				}
				return nil, 0, nil, fmt.Errorf("Got an uneven number of matches for %s: %s", agentName, value.Dump(extractions))
			}
			size = len(values)
		}
		if agent.IsTrue(d.Get("hidden")) {
			hidden = append(hidden, name)
		}
		columns = append(columns, c)
	}
	if size < 0 {
		return nil, 0, nil, errors.New("At least one non-repeat key is required")
	}
	return columns, size, hidden, nil
}

func (w *websiteRun) previous(opts *value.Map, tuples int) ([]agent.Event, error) {
	if opts.Get("mode") != "on_change" {
		return nil, nil
	}
	lookBack := max(uniquenessFactor*tuples, uniquenessLookBack)
	if v := opts.Get("uniqueness_look_back"); agent.Present(v) {
		lookBack = int(value.ToF(v))
	}
	// Events this run has already made are the newest.
	var out []agent.Event
	for i := len(w.out.Events) - 1; i >= 0 && len(out) < lookBack; i-- {
		out = append(out, agent.Event{Payload: w.out.Events[i].Payload})
	}
	if w.in.Env.Made == nil || len(out) >= lookBack {
		return out, nil
	}
	stored, err := w.in.Env.Made(w.ctx, lookBack-len(out))
	return append(out, stored...), err
}

func (w *websiteRun) store(opts *value.Map, previous []agent.Event, result, existing *value.Map) error {
	switch mode := opts.Get("mode"); {
	case mode == "on_change":
		for _, p := range previous {
			if value.Equal(p.Payload, result) {
				if p.ID != 0 {
					w.out.Touch = append(w.out.Touch, p.ID)
				}
				return nil
			}
		}
	case mode == "all" || mode == "merge":
	default:
		return fmt.Errorf("Illegal options[mode]: %s", agent.Str(mode))
	}
	w.out.Events = append(w.out.Events, agent.NewEvent{Payload: existing.Merge(result)})
	return nil
}

// validPath accepts a JSONPath as Huginn does on save: paths that hold Liquid
// are only known when they run.
func validPath(path string) bool {
	if strings.Contains(path, "{{") || strings.Contains(path, "{%") {
		return true
	}
	return extract.CheckJSONPath(strings.TrimPrefix(path, "escape ")) == nil
}
