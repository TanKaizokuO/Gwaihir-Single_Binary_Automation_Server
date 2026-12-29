package agents

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

// Webhook is Huginn's WebhookAgent, without reCAPTCHA.
type Webhook struct{}

func init() {
	agent.Register(agent.TypeInfo{
		Name: "WebhookAgent", Summary: "Makes events from requests that other systems send to its own address.",
		Creates: true, Web: true,
		// Each new agent needs its own random secret: it is left empty here.
		DefaultOptions: `{
  "secret": "",
  "expected_receive_period_in_days": 1,
  "payload_path": "$",
  "event_headers": "",
  "event_headers_key": "headers",
  "score_threshold": 0.5
}`,
	}, Webhook{})
}

var webhookCode = regexp.MustCompile(`^\s*(\d+|\{.*)\s*$`)

// Validate is Huginn's validate_options for this type.
func (Webhook) Validate(opts *value.Map) []agent.Problem {
	var out []agent.Problem
	add := func(field, message string) { out = append(out, agent.Problem{Field: field, Message: message}) }
	if !agent.Present(opts.Get("secret")) {
		add("secret", "Must specify a secret for 'Authenticating' requests")
	}
	code := opts.Get("code")
	if agent.Present(code) && !webhookCode.MatchString(agent.Str(code)) {
		add("code", "Must specify a code for request responses")
	}
	if s := agent.Str(code); (s == "301" || s == "302") && !agent.Present(opts.Get("response")) {
		add("response", "Must specify a url for request redirect")
	}
	if err := postCheckEventHeaders(opts, ""); err != nil {
		add("event_headers", err.Error())
	}
	if agent.Present(opts.Get("recaptcha_secret")) {
		add("recaptcha_secret", "reCAPTCHA verification is not supported: remove recaptcha_secret")
	}
	if agent.IsTrue(opts.Get("recaptcha_send_remote_addr")) {
		add("recaptcha_send_remote_addr", "reCAPTCHA verification is not supported: remove recaptcha_send_remote_addr")
	}
	return out
}

// webhookSecretEqual compares in constant time, whatever the lengths.
func webhookSecretEqual(a, b string) bool {
	x, y := sha256.Sum256([]byte(a)), sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(x[:], y[:]) == 1
}

func webhookText(status int, body string) *agent.WebResponse {
	return &agent.WebResponse{Status: status, ContentType: "text/plain; charset=utf-8", Body: []byte(body)}
}

// webhookUnknown is the answer to a wrong secret. It must be the same as the
// engine's answer for an agent that does not exist.
func webhookUnknown() *agent.WebResponse { return webhookText(http.StatusNotFound, "agent not found") }

// Run checks the secret, makes the events and answers.
func (Webhook) Run(ctx context.Context, in agent.Input) (agent.Output, error) {
	var out agent.Output
	req := in.Request
	if in.Trigger != agent.Web || req == nil {
		return out, errors.New("a WebhookAgent only answers web requests")
	}
	// The secret is rendered alone, so that nothing else shows without it.
	only, err := agent.Interpolate(ctx, value.NewMap("secret", in.Options.Get("secret")), in.Env.Scope)
	if err != nil {
		return out, err
	}
	secret, _ := only.Get("secret").(string)
	if secret == "" || !webhookSecretEqual(secret, req.Secret) {
		out.Response = webhookUnknown()
		return out, nil
	}

	opts, err := agent.Interpolate(ctx, in.Options, in.Env.Scope)
	if err != nil {
		return out, err
	}
	allowed := "post"
	if v := opts.Get("verbs"); v != nil && v != false {
		allowed = agent.Str(v)
	}
	var verbs []string
	for _, v := range strings.Split(allowed, ",") {
		if v = strings.ToLower(strings.TrimSpace(v)); v != "" {
			verbs = append(verbs, v)
		}
	}
	if !slices.Contains(verbs, strings.ToLower(req.Method)) {
		out.Response = webhookText(http.StatusUnauthorized,
			fmt.Sprintf("Please use %s requests only", strings.ToUpper(strings.Join(verbs, "/"))))
		return out, nil
	}
	code := http.StatusCreated
	if v := opts.Get("code"); agent.Present(v) {
		code = int(value.ToF(v))
	}
	if code < 100 || code > 999 {
		return out, fmt.Errorf("code %d is not an HTTP status", code)
	}
	// A request that cannot be verified is refused, never accepted unchecked.
	if agent.Present(opts.Get("recaptcha_secret")) {
		in.Env.Logf(agent.Error, "reCAPTCHA verification is not supported")
		out.Response = webhookText(http.StatusUnauthorized, "Not Authorized")
		return out, nil
	}

	params, err := webhookParams(req)
	if err != nil {
		out.Response = webhookText(http.StatusBadRequest, "Bad Request")
		in.Env.Logf(agent.Warn, "the request body could not be read: %v", err)
		return out, nil
	}
	path := "$"
	if v := opts.Get("payload_path"); agent.Present(v) {
		path = agent.Str(v)
	}
	found, err := valueAt(params, path)
	if err != nil {
		return out, err
	}
	if found == nil || found == false {
		found = value.NewMap()
	}
	headers, err := postEventHeaders(opts, webhookHeaders(req.Header), "")
	if err != nil {
		return out, err
	}
	for _, p := range webhookFlatten(nil, found) {
		m := agent.Map(p)
		if m == nil {
			return out, fmt.Errorf("payload_path selected %s, which is not an object", value.Dump(p))
		}
		out.Events = append(out.Events, agent.NewEvent{Payload: m.Merge(headers)})
	}

	// The answer is a template that may read the request's parameters.
	rendered, err := agent.Interpolate(ctx, value.NewMap("response", in.Options.Get("response")),
		in.Env.Scope.With(params, time.Time{}))
	if err != nil {
		return out, err
	}
	content := rendered.Get("response")
	if content == nil || content == false {
		content = "Event Created"
	}
	res := &agent.WebResponse{Status: code, Header: webhookResponseHeader(opts.Get("response_headers"))}
	switch x := content.(type) {
	case string:
		if code == http.StatusMovedPermanently || code == http.StatusFound {
			res.Header.Set("Location", x)
		} else {
			res.ContentType, res.Body = "text/plain; charset=utf-8", []byte(x)
		}
	case *value.Map:
		res.ContentType, res.Body = "application/json; charset=utf-8", []byte(value.Dump(x))
	}
	out.Response = res
	return out, nil
}

// webhookResponseHeader reads the response_headers option.
func webhookResponseHeader(v any) http.Header {
	h := http.Header{}
	m := agent.Map(v)
	for _, k := range m.Keys() {
		h.Set(k, agent.Str(m.Get(k)))
	}
	return h
}

func webhookFlatten(out []any, v any) []any {
	list, ok := v.([]any)
	if !ok {
		return append(out, v)
	}
	for _, e := range list {
		out = webhookFlatten(out, e)
	}
	return out
}

// webhookHidden are the headers that never reach an event. Content-Type and
// Content-Length are not among the headers Huginn sees either.
var webhookHidden = []string{
	"Authorization", "Cookie", "Proxy-Authorization", "Referer",
	"X-Auth-Request-Access-Token", "X-Csrf-Token", "X-Forwarded-Access-Token",
	"Content-Type", "Content-Length",
}

func webhookHeaders(h http.Header) http.Header {
	out := http.Header{}
	for k, v := range h {
		name := postCapitalize(strings.ReplaceAll(k, "_", "-"))
		if !slices.Contains(webhookHidden, name) {
			out[name] = append(out[name], v...)
		}
	}
	return out
}

// webhookParams is Rails' params: the query, overridden by the body.
func webhookParams(req *agent.WebRequest) (*value.Map, error) {
	params := value.NewMap()
	webhookValues(params, req.Query)

	body := value.NewMap()
	mediaType, _, _ := mime.ParseMediaType(req.Header.Get("Content-Type"))
	switch mediaType {
	case "application/json", "text/x-json", "application/jsonrequest":
		if strings.TrimSpace(string(req.Body)) == "" {
			break
		}
		v, err := value.Decode(req.Body)
		if err != nil {
			return nil, err
		}
		if m := agent.Map(v); m != nil {
			body = m
		} else {
			body.Set("_json", v)
		}
	case "application/x-www-form-urlencoded":
		if len(req.Body) == 0 {
			webhookValues(body, req.Form)
			break
		}
		// Read from the body to keep the order of the fields.
		for _, part := range strings.Split(string(req.Body), "&") {
			if part == "" {
				continue
			}
			name, raw, given := strings.Cut(part, "=")
			name, err := url.QueryUnescape(name)
			if err != nil {
				return nil, err
			}
			var v any
			if given {
				s, err := url.QueryUnescape(raw)
				if err != nil {
					return nil, err
				}
				v = s
			}
			webhookSet(body, name, v)
		}
	default:
		webhookValues(body, req.Form)
	}
	return params.Merge(body), nil
}

func webhookValues(m *value.Map, values url.Values) {
	names := make([]string, 0, len(values))
	for k := range values {
		names = append(names, k)
	}
	slices.Sort(names)
	for _, name := range names {
		for _, v := range values[name] {
			webhookSet(m, name, v)
		}
	}
}

// webhookSet stores one field the way Rack reads names such as a[b] and a[].
func webhookSet(m *value.Map, name string, v any) {
	key, rest := name, ""
	if len(name) > 1 {
		if i := strings.IndexByte(name[1:], '['); i >= 0 {
			key, rest = name[:i+1], name[i+1:]
		}
	}
	if key == "" {
		return
	}
	var path []string
	for rest != "" && len(path) < 32 {
		end := strings.IndexByte(rest, ']')
		if rest[0] != '[' || end < 0 {
			break
		}
		path = append(path, rest[1:end])
		rest = rest[end+1:]
	}
	if len(path) == 0 && rest != "" {
		key = name
	}
	m.Set(key, webhookNest(m.Get(key), path, v))
}

// webhookNest returns old with v added at path; "" is the next place of a list.
func webhookNest(old any, path []string, v any) any {
	if len(path) == 0 {
		return v
	}
	if path[0] != "" {
		m := agent.Map(old)
		if m == nil {
			m = value.NewMap()
		}
		m.Set(path[0], webhookNest(m.Get(path[0]), path[1:], v))
		return m
	}
	list, _ := old.([]any)
	// a[][x] fills the last object until it already has x.
	if len(path) > 1 && path[1] != "" && len(list) > 0 {
		if last := agent.Map(list[len(list)-1]); last != nil {
			if _, taken := last.Lookup(path[1]); !taken {
				list[len(list)-1] = webhookNest(last, path[1:], v)
				return list
			}
		}
	}
	return append(list, webhookNest(nil, path[1:], v))
}
