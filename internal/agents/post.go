package agents

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/net/html/charset"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/extract"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/fetch"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

// Post is Huginn's PostAgent, without file uploads.
type Post struct{}

func init() {
	agent.Register(agent.TypeInfo{
		Name: "PostAgent", Summary: "Sends events, or a fixed payload on a schedule, to a web address.",
		Schedule: true, Receives: true, Creates: true, OneByOne: true,
		DefaultSchedule: "never",
		DefaultOptions: `{
  "post_url": "http://www.example.com",
  "expected_receive_period_in_days": 1,
  "content_type": "form",
  "method": "post",
  "payload": {
    "key": "value",
    "something": "the event contained {{ somekey }}"
  },
  "headers": {},
  "emit_events": false,
  "parse_body": true,
  "no_merge": true,
  "output_mode": "clean",
  "require_signed_file_pointer": true
}`,
	}, Post{})
}

var (
	postMIME    = regexp.MustCompile(`^\w+/.+`)
	postJSONish = regexp.MustCompile(`\bjson$`)
	postMethods = []string{"post", "get", "put", "delete", "patch"}
)

func postMethod(opts *value.Map) string {
	if m := opts.Get("method"); agent.Present(m) {
		return strings.ToLower(agent.Str(m))
	}
	return "post"
}

// postProvided is Huginn's option_provided?: false counts, blank does not.
func postProvided(v any) bool { return v == false || agent.Present(v) }

func postTemplated(v any) bool {
	s := agent.Str(v)
	return strings.Contains(s, "{{") || strings.Contains(s, "{%")
}

// Validate is Huginn's validate_options for this type.
func (Post) Validate(opts *value.Map) []agent.Problem {
	var out []agent.Problem
	add := func(field, message string) { out = append(out, agent.Problem{Field: field, Message: message}) }
	if !agent.Present(opts.Get("post_url")) {
		add("post_url", "post_url is a required field")
	}

	verb := postMethod(opts)
	payload := opts.Get("payload")
	contentType, _ := opts.Get("content_type").(string)
	isMIME := postMIME.MatchString(contentType)
	_, list := payload.([]any)
	if agent.Present(payload) && agent.Map(payload) == nil && !list {
		switch verb {
		case "get", "delete":
			add("payload", "if provided, payload must be a hash or an array")
		case "post", "put", "patch":
			if !isMIME {
				add("payload", "if provided, payload must be a hash or an array")
			}
		}
	}
	if _, text := payload.(string); text && isMIME && !agent.IsTrue(opts.Get("no_merge")) {
		add("no_merge", "when the payload is a string, `no_merge` has to be set to `true`")
	}
	if contentType == "form" && agent.Present(payload) && list {
		add("payload", "when content_type is a form, if provided, payload must be a hash")
	}
	if v, ok := opts.Lookup("emit_events"); ok && agent.Boolify(v) == nil {
		add("emit_events", "if provided, emit_events must be true or false")
	}
	if err := postCheckEventHeaders(opts, "headers"); err != nil {
		add("event_headers", err.Error())
	}
	if !slices.Contains(postMethods, verb) {
		add("method", "method must be 'post', 'get', 'put', 'delete', or 'patch'")
	}
	for _, name := range []string{"no_merge", "parse_body"} {
		v := opts.Get(name)
		if postProvided(v) && agent.Boolify(v) == nil && !strings.Contains(agent.Str(v), "{") {
			add(name, "if provided, "+name+" must be a boolean value")
		}
	}
	if m := opts.Get("output_mode"); agent.Present(m) {
		// Huginn tests for a substring of "clean merge".
		if s := agent.Str(m); !strings.Contains(s, "{") && !strings.Contains("clean merge", s) {
			add("output_mode", "if provided, output_mode must be 'clean' or 'merge'")
		}
	}
	if h := opts.Get("headers"); agent.Present(h) && agent.Map(h) == nil {
		add("headers", "if provided, headers must be a hash")
	}
	if ua := opts.Get("user_agent"); agent.Present(ua) {
		if _, ok := ua.(string); !ok {
			add("user_agent", "user_agent must be a string")
		}
	}
	if v := opts.Get("disable_ssl_verification"); postProvided(v) && agent.Boolify(v) == nil {
		add("disable_ssl_verification", "if provided, disable_ssl_verification must be true or false")
	}
	if auth := opts.Get("basic_auth"); !postTemplated(auth) && !postAuthValid(auth) {
		add("basic_auth", "bad value for basic_auth: "+value.RubyToS(auth))
	}
	if enc := opts.Get("force_encoding"); agent.Present(enc) {
		if s, ok := enc.(string); !ok {
			add("force_encoding", "force_encoding must be a string")
		} else if e, _ := charset.Lookup(s); e == nil && !postTemplated(s) {
			add("force_encoding", fmt.Sprintf("Unknown encoding: %q", s))
		}
	}
	return out
}

func postAuthValid(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case string:
		return x == "" || strings.Contains(x, ":")
	case []any:
		return len(x) == 2
	}
	return false
}

// Run sends the payload once on a check, and once for each received event.
func (Post) Run(ctx context.Context, in agent.Input) (agent.Output, error) {
	var out agent.Output
	if in.Trigger == agent.Check {
		opts, err := agent.Interpolate(ctx, in.Options, in.Env.Scope)
		if err != nil {
			return out, err
		}
		return out, postSend(ctx, in, &out, opts, postPayload(opts), value.NewMap())
	}
	for _, event := range in.Events {
		opts, err := agent.Interpolate(ctx, in.Options, agent.EventScope(in.Env, event))
		if err != nil {
			return out, err
		}
		data := postPayload(opts)
		if !agent.IsTrue(opts.Get("no_merge")) {
			m := agent.Map(data)
			if m == nil {
				return out, errors.New("the payload must be a hash to merge the event into")
			}
			data = m.Merge(event.Payload)
		}
		if err := postSend(ctx, in, &out, opts, data, event.Payload); err != nil {
			return out, err
		}
	}
	return out, nil
}

func postPayload(opts *value.Map) any {
	if data := opts.Get("payload"); agent.Present(data) {
		return data
	}
	return value.NewMap()
}

// postSend makes one request from rendered options and, if asked, an event
// from the answer.
func postSend(ctx context.Context, in agent.Input, out *agent.Output, opts *value.Map, data any, event *value.Map) error {
	verb := postMethod(opts)
	if !slices.Contains(postMethods, verb) {
		return fmt.Errorf("Invalid method '%s'", verb)
	}
	header, err := requestHeader(opts)
	if err != nil {
		return err
	}
	// Headers of the options win over user_agent and basic_auth.
	if m := agent.Map(opts.Get("headers")); m != nil {
		for _, k := range m.Keys() {
			header.Set(k, agent.Str(m.Get(k)))
		}
	}
	r := fetch.Request{
		Method:     strings.ToUpper(verb),
		URL:        agent.Str(opts.Get("post_url")),
		Header:     header,
		NoRedirect: agent.IsTrue(opts.Get("disable_redirect_follow")),
		Insecure:   agent.IsTrue(in.Options.Get("disable_ssl_verification")),
	}
	plain := agent.IsTrue(opts.Get("disable_url_encoding"))
	if verb == "get" || verb == "delete" {
		if r.URL, err = postURL(r.URL, data, plain); err != nil {
			return err
		}
	} else {
		switch contentType := agent.Str(opts.Get("content_type")); {
		case contentType == "json":
			header.Set("Content-Type", "application/json; charset=utf-8")
			r.Body = []byte(value.Dump(data))
		case contentType == "xml":
			root := "post"
			if v := opts.Get("xml_root"); v != nil {
				root = agent.Str(v)
			}
			header.Set("Content-Type", "text/xml; charset=utf-8")
			if r.Body, err = feedDocument(root, data); err != nil {
				return err
			}
		case postMIME.MatchString(contentType):
			header.Set("Content-Type", contentType)
			r.Body = []byte(value.RubyToS(data))
		default:
			if s, ok := data.(string); ok {
				r.Body = []byte(s)
			} else {
				m := agent.Map(data)
				if m == nil {
					return errors.New("the payload must be a hash to be sent as a form")
				}
				var pairs []postPair
				for _, k := range m.Keys() {
					postEncode(&pairs, k, postEscape(k, plain), m.Get(k), plain)
				}
				r.Body = []byte(postJoin(pairs))
			}
			if header.Get("Content-Type") == "" {
				header.Set("Content-Type", "application/x-www-form-urlencoded")
			}
		}
	}

	res, err := in.Env.Fetch(ctx, r)
	if err != nil {
		return err
	}
	if !agent.IsTrue(opts.Get("emit_events")) {
		// Nobody will see this answer, so a refusal has to fail the run, or a
		// push message is lost without a word. With emit_events the status goes
		// into the event, as in Huginn.
		if res != nil && res.Status >= 400 {
			return fmt.Errorf("the server answered HTTP %d, so the data was not delivered", res.Status)
		}
		return nil
	}
	body, err := postBody(res, opts)
	if err != nil {
		return err
	}
	payload := value.NewMap()
	if agent.Str(opts.Get("output_mode")) == "merge" {
		payload = event.Clone()
	}
	payload.Set("body", body)
	payload.Set("status", res.Status)
	headers, err := postEventHeaders(opts, res.Header, "headers")
	if err != nil {
		return err
	}
	out.Events = append(out.Events, agent.NewEvent{Payload: payload.Merge(headers)})
	return nil
}

// postBody is the answer's body as UTF-8 text, or as JSON with parse_body.
func postBody(res *fetch.Response, opts *value.Map) (any, error) {
	raw := res.Body
	if agent.Str(opts.Get("unzip")) == "gzip" {
		if z, err := gzip.NewReader(bytes.NewReader(raw)); err == nil {
			if b, err := io.ReadAll(io.LimitReader(z, fetch.MaxBody+1)); err == nil {
				if len(b) > fetch.MaxBody {
					return nil, fmt.Errorf("the page is larger than %d bytes", fetch.MaxBody)
				}
				raw = b
			}
		}
	}
	contentType := res.Header.Get("Content-Type")
	force := ""
	if v := opts.Get("force_encoding"); agent.Present(v) {
		force = agent.Str(v)
	}
	text, err := extract.Text(raw, contentType, force, "text")
	if err != nil {
		// An unknown charset is read as UTF-8, as Huginn does.
		if text, err = extract.Text(raw, "", "utf-8", "text"); err != nil {
			return nil, err
		}
	}
	mediaType, _, _ := strings.Cut(contentType, ";")
	if agent.IsTrue(opts.Get("parse_body")) && postJSONish.MatchString(strings.TrimSpace(mediaType)) {
		if strings.TrimSpace(text) == "" {
			return nil, nil
		}
		parsed, err := value.Decode([]byte(text))
		if err != nil {
			return nil, fmt.Errorf("the answer is not valid JSON: %w", err)
		}
		return parsed, nil
	}
	return text, nil
}

// postPair is one encoded form field; top is the name before any brackets.
type postPair struct{ top, text string }

func postEscape(s string, plain bool) string {
	if plain {
		return strings.ReplaceAll(s, " ", "%20")
	}
	return url.QueryEscape(s)
}

// postEncode writes nested data as Faraday's NestedParamsEncoder does.
func postEncode(pairs *[]postPair, top, name string, v any, plain bool) {
	open, shut := "%5B", "%5D"
	if plain {
		open, shut = "[", "]"
	}
	switch x := v.(type) {
	case *value.Map:
		keys := slices.Sorted(slices.Values(x.Keys()))
		for _, k := range keys {
			postEncode(pairs, top, name+open+postEscape(k, plain)+shut, x.Get(k), plain)
		}
	case []any:
		if len(x) == 0 {
			*pairs = append(*pairs, postPair{top, name + open + shut})
		}
		for _, e := range x {
			postEncode(pairs, top, name+open+shut, e, plain)
		}
	case nil:
		*pairs = append(*pairs, postPair{top, name})
	default:
		*pairs = append(*pairs, postPair{top, name + "=" + postEscape(value.ToS(x), plain)})
	}
}

// postJoin sorts by name, as Faraday does, and joins the fields.
func postJoin(pairs []postPair) string {
	slices.SortStableFunc(pairs, func(a, b postPair) int { return strings.Compare(a.top, b.top) })
	texts := make([]string, len(pairs))
	for i, p := range pairs {
		texts[i] = p.text
	}
	return strings.Join(texts, "&")
}

// postURL adds the data of a GET or DELETE to the query of the address.
func postURL(address string, data any, plain bool) (string, error) {
	m := agent.Map(data)
	if m == nil {
		if agent.Present(data) {
			return "", errors.New("the payload must be a hash to be sent in the address")
		}
		m = value.NewMap()
	}
	u, err := url.Parse(address)
	if err != nil {
		return "", err
	}
	var pairs []postPair
	for _, part := range strings.Split(u.RawQuery, "&") {
		if part == "" {
			continue
		}
		name, _, _ := strings.Cut(part, "=")
		if s, err := url.QueryUnescape(name); err == nil {
			name = s
		}
		name, _, _ = strings.Cut(name, "[")
		if _, replaced := m.Lookup(name); !replaced {
			pairs = append(pairs, postPair{name, part})
		}
	}
	for _, k := range m.Keys() {
		postEncode(&pairs, k, postEscape(k, plain), m.Get(k), plain)
	}
	u.RawQuery = postJoin(pairs)
	return u.String(), nil
}

// The event_headers options, shared with the WebhookAgent.

func postCapitalize(name string) string {
	parts := strings.Split(name, "-")
	for i, p := range parts {
		r := []rune(strings.ToLower(p))
		if len(r) > 0 {
			r[0] = unicode.ToUpper(r[0])
		}
		parts[i] = string(r)
	}
	return strings.Join(parts, "-")
}

// postEventHeaders is Huginn's event_headers_payload: {key: {name: value}}, or
// an empty map when there is no key. fallback is the key when none is given.
func postEventHeaders(opts *value.Map, header http.Header, fallback string) (*value.Map, error) {
	key := fallback
	switch k := opts.Get("event_headers_key").(type) {
	case nil:
	case string:
		if strings.TrimSpace(k) != "" {
			key = k
		}
	default:
		return nil, errors.New("if provided, event_headers_key must be a string")
	}
	if key == "" {
		return value.NewMap(), nil
	}

	var normalize func(string) string
	switch style := opts.Get("event_headers_style"); style {
	case nil, "", "capitalized":
		normalize = postCapitalize
	case "downcased":
		normalize = strings.ToLower
	case "snakecased":
		normalize = func(s string) string { return strings.ReplaceAll(strings.ToLower(s), "-", "_") }
	case "raw":
		normalize = func(s string) string { return s }
	default:
		return nil, errors.New("if provided, event_headers_style must be 'capitalized', 'downcased', 'snakecased' or 'raw'")
	}

	all := value.NewMap()
	names := make([]string, 0, len(header))
	for k := range header {
		names = append(names, k)
	}
	slices.Sort(names)
	for _, k := range names {
		all.Set(normalize(k), strings.Join(header[k], ", "))
	}

	var wanted []string
	switch v := opts.Get("event_headers").(type) {
	case nil:
		return value.NewMap(key, all), nil
	case []any:
		for _, e := range v {
			wanted = append(wanted, agent.Str(e))
		}
	case string:
		wanted = strings.Split(v, ",")
	default:
		return nil, errors.New("if provided, event_headers must be an array of strings or a comma separated string")
	}
	picked := value.NewMap()
	for _, name := range wanted {
		name = normalize(name)
		if v, ok := all.Lookup(name); ok {
			picked.Set(name, v)
		}
	}
	return value.NewMap(key, picked), nil
}

// postCheckEventHeaders is the check on save. Templates are only known at run
// time.
func postCheckEventHeaders(opts *value.Map, fallback string) error {
	fixed := opts.Clone()
	for _, k := range []string{"event_headers", "event_headers_key", "event_headers_style"} {
		if s, ok := fixed.Get(k).(string); ok && postTemplated(s) {
			fixed.Delete(k)
		}
	}
	_, err := postEventHeaders(fixed, http.Header{}, fallback)
	return err
}
