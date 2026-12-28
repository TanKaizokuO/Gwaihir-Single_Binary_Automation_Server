package agent

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/spike/extract"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/spike/fetch"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/spike/liquid"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/spike/rubyre"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/spike/value"
)

// Website is Huginn's WebsiteAgent.
type Website struct{}

const (
	uniquenessLookBack = 200
	uniquenessFactor   = 3
	userAgent          = "Huginn - https://github.com/huginn/huginn"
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
		return str(t)
	}
	url := str(opts.Get("url"))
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

// Validate is Huginn's validate_options for this type.
func (Website) Validate(opts *value.Map) []Problem {
	var out []Problem
	add := func(field, format string, args ...any) {
		out = append(out, Problem{field, fmt.Sprintf(format, args...)})
	}
	if !present(opts.Get("url")) && !present(opts.Get("url_from_event")) && !present(opts.Get("data_from_event")) {
		add("url", "either url, url_from_event, or data_from_event are required")
	}
	if v := opts.Get("expected_update_period_in_days"); !present(v) {
		add("expected_update_period_in_days", "expected_update_period_in_days is required")
	} else if !positive.MatchString(str(v)) {
		add("expected_update_period_in_days", "Invalid expected_update_period_in_days format")
	}
	kind := extractionType(opts)
	switch extractions := opts.Get("extract").(type) {
	case *value.Map:
		for _, name := range extractions.Keys() {
			d := isMap(extractions.Get(name))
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
				} else if !validPath(str(d.Get("path"))) {
					add("extract", "JSONPath must use RFC 9535 syntax")
				}
			case kind == "text":
				var re *rubyre.Regexp
				if !isString("regexp") {
					add("extract", "all extractions must have a regexp attribute (%s)", name)
				} else if r, err := rubyre.Compile(str(d.Get("regexp")), false); err != nil {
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
	if t := opts.Get("template"); present(t) && isMap(t) == nil {
		add("template", "template must be a hash of strings.")
	}
	if c := opts.Get("http_success_codes"); present(c) {
		list, ok := c.([]any)
		if !ok {
			add("http_success_codes", "http_success_codes must be an array")
		}
		for _, e := range list {
			if !digits.MatchString(str(e)) {
				add("http_success_codes", "please make sure to use only numeric values for code")
			}
		}
	}
	if m := opts.Get("mode"); present(m) && !slices.Contains([]any{"on_change", "all", "merge"}, m) {
		add("mode", "mode must be set to on_change, all or merge")
	}
	if v := opts.Get("uniqueness_look_back"); present(v) && !positive.MatchString(str(v)) {
		add("uniqueness_look_back", "Invalid uniqueness_look_back format")
	}
	return out
}

type websiteRun struct {
	ctx context.Context
	in  Input
	out Output
}

// Run checks the configured pages, or handles each received event.
//
// As in Huginn, a page that fails is logged as an error and the others are
// still handled, so the run itself succeeds.
func (Website) Run(ctx context.Context, in Input) (Output, error) {
	w := &websiteRun{ctx: ctx, in: in}
	if in.Trigger == Check {
		scope := in.Env.Scope
		opts, err := interpolate(ctx, in.Options, scope)
		if err != nil {
			return w.out, err
		}
		w.checkURLs(opts.Get("url"), value.NewMap(), scope)
		return w.out, ctx.Err()
	}
	for _, event := range in.Events {
		if err := w.receive(event); err != nil {
			return w.out, err
		}
	}
	return w.out, ctx.Err()
}

func (w *websiteRun) receive(event Event) error {
	scope := eventScope(w.in.Env, event)
	opts, err := interpolate(w.ctx, w.in.Options, scope)
	if err != nil {
		return err
	}
	existing := value.NewMap()
	if str(opts.Get("mode")) == "merge" {
		existing = event.Payload
	}
	if from := w.in.Options.Get("data_from_event"); present(from) {
		data, err := liquid.Interpolate(w.ctx, from, scope)
		if err != nil {
			return err
		}
		if !present(data) {
			w.in.Env.logf(Error, "No data was found in the Event payload using the template %s", str(from))
			return nil
		}
		s := withExtra(scope, map[string]any{"_response_": responseFromEvent(event.Payload)})
		var url any
		if u := event.Payload.Get("url"); present(u) {
			url = u
		}
		if err := w.handleData(str(data), "", "", url, existing, s); err != nil {
			w.in.Env.logf(Error, "Error when handling event data: %v", err)
		}
		return nil
	}
	var url any
	if tmpl := w.in.Options.Get("url_from_event"); present(tmpl) {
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
	if !present(urls) {
		return
	}
	list, ok := urls.([]any)
	if !ok {
		list = []any{urls}
	}
	for _, u := range list {
		if err := w.checkURL(u, existing, scope); err != nil {
			w.in.Env.logf(Error, "Error when fetching url: %v", err)
		}
	}
}

func (w *websiteRun) checkURL(u any, existing *value.Map, scope *liquid.Scope) error {
	url, ok := u.(string)
	if !ok || !httpURL.MatchString(url) {
		w.in.Env.logf(Error, "Ignoring a non-HTTP url: %q", str(u))
		return nil
	}
	opts, err := interpolate(w.ctx, w.in.Options, scope)
	if err != nil {
		return err
	}
	header, err := requestHeader(opts)
	if err != nil {
		return err
	}
	res, err := w.in.Env.Fetch(w.ctx, fetch.Request{
		URL:        url,
		Header:     header,
		NoRedirect: isTrue(opts.Get("disable_redirect_follow")),
		Insecure:   isTrue(w.in.Options.Get("disable_ssl_verification")),
	})
	if err != nil {
		return err
	}
	if !successful(res.Status, w.in.Options.Get("http_success_codes")) {
		return fmt.Errorf("Failed: status %d", res.Status)
	}
	s := withExtra(scope, map[string]any{"_url_": url, "_response_": &response{res.Status, res.Header, res.URL}})
	return w.handleData(string(res.Body), res.Header.Get("Content-Type"), "body", res.URL, existing, s)
}

func successful(status int, codes any) bool {
	if status >= 200 && status < 300 {
		return true
	}
	list, _ := codes.([]any)
	for _, c := range list {
		if str(c) == strconv.Itoa(status) {
			return true
		}
	}
	return false
}

func requestHeader(opts *value.Map) (http.Header, error) {
	h := http.Header{}
	if m := isMap(opts.Get("headers")); m != nil {
		for _, k := range m.Keys() {
			h.Set(k, str(m.Get(k)))
		}
	}
	agent := userAgent
	if v := opts.Get("user_agent"); present(v) {
		agent = str(v)
	}
	h.Set("User-Agent", agent)
	var user, pass string
	switch v := opts.Get("basic_auth").(type) {
	case nil:
		return h, nil
	case []any:
		if len(v) != 2 {
			return nil, errors.New("bad value for basic_auth")
		}
		user, pass = str(v[0]), str(v[1])
	case string:
		if v == "" {
			return h, nil
		}
		var ok bool
		if user, pass, ok = strings.Cut(v, ":"); !ok {
			return nil, errors.New("bad value for basic_auth")
		}
	default:
		return nil, errors.New("bad value for basic_auth")
	}
	h.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(user+":"+pass)))
	return h, nil
}

// parsing lets no more pages be parsed at once than there are CPUs.
var parsing = make(chan struct{}, runtime.NumCPU())

// handleData is Huginn's handle_data. source is "body" for a fetched page,
// whose encoding still has to be worked out.
func (w *websiteRun) handleData(body, contentType, source string, url any, existing *value.Map, scope *liquid.Scope) error {
	opts, err := interpolate(w.ctx, w.in.Options, scope)
	if err != nil {
		return err
	}
	kind := extractionType(opts)
	if source == "body" {
		force := ""
		if present(opts.Get("force_encoding")) {
			force = str(opts.Get("force_encoding"))
		}
		if body, err = extract.Text([]byte(body), contentType, force, kind); err != nil {
			return err
		}
	}
	extractions := isMap(opts.Get("extract"))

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
			keep = isTrue(opts.Get("use_namespaces"))
		} else {
			for _, name := range extractions.Keys() {
				if _, ok := isMap(extractions.Get(name)).Lookup("xpath"); ok {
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
	template := isMap(w.in.Options.Get("template"))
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
			rendered, err := interpolate(w.ctx, template, scope.With(data, scope.EventCreatedAt))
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
		d := isMap(extractions.Get(name))
		if d == nil {
			return nil, 0, nil, errors.New("extract must be a hash of hashes")
		}
		var values []any
		switch kind {
		case "json":
			path := str(d.Get("path"))
			if rest, ok := strings.CutPrefix(path, "escape "); ok {
				values, err = extract.JSONPath(jsonDoc, rest)
				for i, v := range values {
					values[i] = escape(str(v))
				}
			} else {
				values, err = extract.JSONPath(jsonDoc, path)
			}
		case "text":
			values, err = extract.Regexp(body, str(d.Get("regexp")), d.Get("index"))
		default:
			m := extract.Markup{Raw: isTrue(d.Get("raw"))}
			if v := d.Get("value"); v != nil {
				m.Value = str(v)
			}
			if css := d.Get("css"); css != nil {
				m.CSS = str(css)
			} else if x := d.Get("xpath"); x != nil {
				m.XPath = str(x)
			}
			values, err = doc.Values(m)
			if err == nil && isTrue(d.Get("single_array")) {
				values = []any{values}
			}
		}
		if err != nil {
			return nil, 0, nil, err
		}
		c := column{values: values, repeat: isTrue(d.Get("repeat"))}
		if !c.repeat {
			if size >= 0 && size != len(values) {
				return nil, 0, nil, fmt.Errorf("Got an uneven number of matches for %s: %s", w.in.Env.Scope.Agent.Name, value.Dump(extractions))
			}
			size = len(values)
		}
		if isTrue(d.Get("hidden")) {
			hidden = append(hidden, name)
		}
		columns = append(columns, c)
	}
	if size < 0 {
		return nil, 0, nil, errors.New("At least one non-repeat key is required")
	}
	return columns, size, hidden, nil
}

func (w *websiteRun) previous(opts *value.Map, tuples int) ([]Previous, error) {
	if opts.Get("mode") != "on_change" {
		return nil, nil
	}
	lookBack := max(uniquenessFactor*tuples, uniquenessLookBack)
	if v := opts.Get("uniqueness_look_back"); present(v) {
		lookBack = int(value.ToF(v))
	}
	// Events this run has already made are the newest.
	var out []Previous
	for i := len(w.out.Events) - 1; i >= 0 && len(out) < lookBack; i-- {
		out = append(out, Previous{Payload: w.out.Events[i].Payload})
	}
	if w.in.Env.Previous == nil || len(out) >= lookBack {
		return out, nil
	}
	stored, err := w.in.Env.Previous(w.ctx, lookBack-len(out))
	return append(out, stored...), err
}

func (w *websiteRun) store(opts *value.Map, previous []Previous, result, existing *value.Map) error {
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
		return fmt.Errorf("Illegal options[mode]: %s", str(mode))
	}
	w.out.Events = append(w.out.Events, NewEvent{existing.Merge(result)})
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
