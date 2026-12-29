package agents

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/microcosm-cc/bluemonday"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

// Email is Huginn's EmailAgent.
type Email struct{}

func init() {
	agent.Register(agent.TypeInfo{
		Name: "EmailAgent", Summary: "Mails each event it receives, straight away.",
		Receives: true, OneByOne: true,
		DefaultSchedule: "never",
		DefaultOptions:  `{"subject":"You have a notification!","headline":"Your notification:","expected_receive_period_in_days":"2"}`,
	}, Email{})
}

var emailAddress = regexp.MustCompile(`\A[^@\s]+@[^@\s]+\z`)

// emailValidate is Huginn's validate_email_options, shared with the digest.
func emailValidate(opts *value.Map) []agent.Problem {
	var out []agent.Problem
	add := func(field, message string) { out = append(out, agent.Problem{Field: field, Message: message}) }
	if !agent.Present(opts.Get("subject")) || !agent.Present(opts.Get("expected_receive_period_in_days")) {
		field := "subject"
		if agent.Present(opts.Get("subject")) {
			field = "expected_receive_period_in_days"
		}
		add(field, "subject and expected_receive_period_in_days are required")
	}
	if r := opts.Get("recipients"); agent.Present(r) {
		list, ok := r.([]any)
		if !ok {
			list = []any{r}
		}
		if slices.ContainsFunc(list, func(v any) bool {
			s, ok := v.(string)
			return !ok || !emailAddress.MatchString(s) && !strings.Contains(s, "{")
		}) {
			add("recipients", "when provided, 'recipients' should be an email address or an array of email addresses")
		}
	}
	return out
}

// Validate is Huginn's validate_options for this type.
func (Email) Validate(opts *value.Map) []agent.Problem { return emailValidate(opts) }

// Run mails every received event to every recipient.
func (Email) Run(ctx context.Context, in agent.Input) (agent.Output, error) {
	var out agent.Output
	if in.Trigger != agent.Receive {
		return out, nil
	}
	for _, event := range in.Events {
		opts, err := agent.Interpolate(ctx, in.Options, agent.EventScope(in.Env, event))
		if err != nil {
			return out, err
		}
		groups := []emailGroup{emailPresent(event.Payload)}
		for _, to := range emailRecipients(opts) {
			name := emailName(to)
			if err := in.Env.Send(ctx, emailCompose(opts, to, opts.Get("body"), groups)); err != nil {
				in.Env.Logf(agent.Error, "Error sending mail to %s with event %d: %v", name, event.ID, err)
				return out, err
			}
			in.Env.Logf(agent.Info, "Sent mail to %s with event %d", name, event.ID)
		}
	}
	return out, nil
}

// emailRecipients gives one entry per message. A nil entry is the default
// recipient from Settings, where Huginn uses the account's address.
func emailRecipients(opts *value.Map) [][]string {
	r := opts.Get("recipients")
	if !agent.Present(r) {
		return [][]string{nil}
	}
	list, ok := r.([]any)
	if !ok {
		list = []any{r}
	}
	out := make([][]string, len(list))
	for i, v := range list {
		out[i] = []string{agent.Str(v)}
	}
	return out
}

func emailName(to []string) string {
	if len(to) == 0 {
		return "the default recipient"
	}
	return to[0]
}

// emailCompose is Huginn's SystemMailer. A content_type of text/plain or
// text/html sends that part alone; anything else sends both.
func emailCompose(opts *value.Map, to []string, body any, groups []emailGroup) agent.Mail {
	m := agent.Mail{
		From: agent.Str(opts.Get("from")),
		To:   to,
		// A line break from an event would be a new header.
		Subject: emailOneLine(agent.Str(opts.Get("subject"))),
	}
	headline := opts.Get("headline")
	kind := agent.Str(opts.Get("content_type"))
	if kind != "text/html" {
		m.Text = emailText(body, headline, groups)
	}
	if kind != "text/plain" {
		m.HTML = emailHTML(body, headline, groups)
	}
	return m
}

func emailOneLine(s string) string {
	return strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ").Replace(strings.TrimSpace(s))
}

// emailGroup is one event in a mail.
type emailGroup struct {
	title   string
	entries []string
}

var emailMainKeys = []string{"title", "message", "text", "main", "value"}

// emailPresent is Huginn's present.
func emailPresent(payload *value.Map) emailGroup {
	for _, key := range emailMainKeys {
		if v, ok := payload.Lookup(key); ok {
			return emailGroup{value.RubyToS(v), emailEntries(payload, key)}
		}
	}
	return emailGroup{"Event", emailEntries(payload, "")}
}

// emailEntries is present_hash: "key: value" lines sorted by key.
func emailEntries(payload *value.Map, skip string) []string {
	keys := slices.Clone(payload.Keys())
	slices.Sort(keys)
	var out []string
	for _, k := range keys {
		if skip == "" || k != skip {
			out = append(out, fmt.Sprintf("%s: %s", k, value.RubyToS(payload.Get(k))))
		}
	}
	return out
}

// emailText is send_message.text.erb.
func emailText(body, headline any, groups []emailGroup) string {
	if agent.Present(body) {
		return value.RubyToS(body)
	}
	var b strings.Builder
	if headline != nil && headline != false {
		b.WriteString(value.RubyToS(headline) + "\n\n")
	}
	for _, g := range groups {
		b.WriteString(g.title + "\n")
		for _, e := range g.entries {
			b.WriteString("  " + e + "\n")
		}
		b.WriteString("\n")
	}
	return b.String()
}

// emailSanitizer allows what Huginn's config/application.rb allows.
var emailSanitizer = func() *bluemonday.Policy {
	tags := strings.Fields(`strong em b i p code pre tt samp kbd var sub sup dfn cite big small
		address hr br div span h1 h2 h3 h4 h5 h6 ul ol li dl dt dd abbr acronym a img
		blockquote del ins style table thead tbody tr th td`)
	p := bluemonday.NewPolicy()
	p.AllowElements(tags...)
	p.AllowNoAttrs().OnElements(tags...)
	p.AllowStandardURLs()
	p.RequireNoFollowOnLinks(false)
	p.AllowAttrs(strings.Fields(`href src width height alt cite datetime title class name
		xml:lang abbr border cellspacing cellpadding valign style`)...).Globally()
	return p
}()

// emailHTML is send_message.html.erb. Like upstream it cleans, rather than
// escapes, what comes from options and events.
func emailHTML(body, headline any, groups []emailGroup) string {
	clean := emailSanitizer.Sanitize
	var b strings.Builder
	b.WriteString("<!DOCTYPE html>\n<html>\n  <head>\n" +
		"    <meta content=\"text/html; charset=UTF-8\" http-equiv=\"Content-Type\" />\n" +
		"  </head>\n  <body>\n")
	if agent.Present(body) {
		b.WriteString("      " + clean(value.RubyToS(body)) + "\n")
	} else {
		if headline != nil && headline != false {
			b.WriteString("        <h1>" + clean(value.RubyToS(headline)) + "</h1>\n")
		}
		for _, g := range groups {
			b.WriteString("        <div style='margin-bottom: 10px;'>\n")
			b.WriteString("          <div>" + clean(g.title) + "</div>\n")
			for _, e := range g.entries {
				b.WriteString("            <div style='margin-left: 10px;'>\n")
				b.WriteString("              " + clean(e) + "\n")
				b.WriteString("            </div>\n")
			}
			b.WriteString("        </div>\n")
		}
	}
	b.WriteString("  </body>\n</html>")
	return b.String()
}
