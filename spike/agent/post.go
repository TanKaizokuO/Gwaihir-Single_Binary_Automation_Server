package agent

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/spike/fetch"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/spike/liquid"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/spike/value"
)

// Post is Huginn's PostAgent, without XML bodies and file uploads.
type Post struct{}

var mimeType = regexp.MustCompile(`^\w+/.+`)

func method(opts *value.Map) string {
	if m := opts.Get("method"); present(m) {
		return strings.ToLower(str(m))
	}
	return "post"
}

// Validate is Huginn's validate_options for this type.
func (Post) Validate(opts *value.Map) []Problem {
	var out []Problem
	add := func(field, message string) { out = append(out, Problem{field, message}) }
	if !present(opts.Get("post_url")) {
		add("post_url", "post_url is a required field")
	}
	if !slices.Contains([]string{"post", "get", "put", "delete", "patch"}, method(opts)) {
		add("method", "method must be 'post', 'get', 'put', 'delete', or 'patch'")
	}
	if p := opts.Get("payload"); present(p) && isMap(p) == nil {
		if _, list := p.([]any); !list && !mimeType.MatchString(str(opts.Get("content_type"))) {
			add("payload", "if provided, payload must be a hash or an array")
		}
	}
	if v, ok := opts.Lookup("emit_events"); ok && boolify(v) == nil {
		add("emit_events", "if provided, emit_events must be true or false")
	}
	if h := opts.Get("headers"); present(h) && isMap(h) == nil {
		add("headers", "if provided, headers must be a hash")
	}
	return out
}

// Run posts the payload once on a check, and once for each received event.
func (Post) Run(ctx context.Context, in Input) (Output, error) {
	var out Output
	if in.Trigger == Check {
		opts, err := interpolate(ctx, in.Options, in.Env.Scope)
		if err != nil {
			return out, err
		}
		data := opts.Get("payload")
		if !present(data) {
			data = value.NewMap()
		}
		return out, post(ctx, in, &out, data, value.NewMap(), in.Env.Scope)
	}
	for _, event := range in.Events {
		scope := eventScope(in.Env, event)
		opts, err := interpolate(ctx, in.Options, scope)
		if err != nil {
			return out, err
		}
		data := opts.Get("payload")
		if !present(data) {
			data = value.NewMap()
		}
		if !isTrue(opts.Get("no_merge")) {
			m := isMap(data)
			if m == nil {
				return out, errors.New("the payload must be a hash to merge the event into")
			}
			data = m.Merge(event.Payload)
		}
		if err := post(ctx, in, &out, data, event.Payload, scope); err != nil {
			return out, err
		}
	}
	return out, nil
}

// formValues writes nested data as Faraday's NestedParamsEncoder does.
func formValues(q url.Values, prefix string, v any) {
	switch x := v.(type) {
	case *value.Map:
		for _, k := range x.Keys() {
			key := k
			if prefix != "" {
				key = prefix + "[" + k + "]"
			}
			formValues(q, key, x.Get(k))
		}
	case []any:
		for _, e := range x {
			formValues(q, prefix+"[]", e)
		}
	default:
		if prefix != "" {
			q.Add(prefix, value.ToS(x))
		}
	}
}

func post(ctx context.Context, in Input, out *Output, data any, event *value.Map, scope *liquid.Scope) error {
	opts, err := interpolate(ctx, in.Options, scope)
	if err != nil {
		return err
	}
	header, err := requestHeader(opts)
	if err != nil {
		return err
	}
	r := fetch.Request{
		Method:     strings.ToUpper(method(opts)),
		URL:        str(opts.Get("post_url")),
		Header:     header,
		NoRedirect: isTrue(opts.Get("disable_redirect_follow")),
		Insecure:   isTrue(in.Options.Get("disable_ssl_verification")),
	}
	switch method(opts) {
	case "get", "delete":
		u, err := url.Parse(r.URL)
		if err != nil {
			return err
		}
		q := u.Query()
		formValues(q, "", data)
		u.RawQuery = q.Encode()
		r.URL = u.String()
	case "post", "put", "patch":
		switch contentType := str(opts.Get("content_type")); {
		case contentType == "json":
			header.Set("Content-Type", "application/json; charset=utf-8")
			r.Body = []byte(value.Dump(data))
		case contentType == "xml":
			return errors.New("content_type xml is not in the spike")
		case mimeType.MatchString(contentType):
			header.Set("Content-Type", contentType)
			r.Body = []byte(value.RubyToS(data))
		default:
			q := url.Values{}
			formValues(q, "", data)
			header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.Body = []byte(q.Encode())
		}
	default:
		return fmt.Errorf("Invalid method '%s'", method(opts))
	}
	res, err := in.Env.Fetch(ctx, r)
	if err != nil {
		return err
	}
	if !isTrue(opts.Get("emit_events")) {
		return nil
	}
	payload := value.NewMap()
	if str(opts.Get("output_mode")) == "merge" {
		payload = event.Clone()
	}
	var body any = string(res.Body)
	if isTrue(opts.Get("parse_body")) && strings.Contains(res.Header.Get("Content-Type"), "json") {
		if parsed, err := value.Decode(res.Body); err == nil {
			body = parsed
		}
	}
	payload.Set("body", body)
	payload.Set("status", res.Status)
	payload.Set("headers", responseHeaders(res.Header))
	out.Events = append(out.Events, NewEvent{payload})
	return nil
}

func responseHeaders(h http.Header) *value.Map {
	keys := make([]string, 0, len(h))
	for k := range h {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	m := value.NewMap()
	for _, k := range keys {
		m.Set(k, strings.Join(h[k], ", "))
	}
	return m
}
