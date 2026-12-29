package agents

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/liquid"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/rubyre"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

// EventFormatting is Huginn's EventFormattingAgent.
type EventFormatting struct{}

func init() {
	agent.Register(agent.TypeInfo{
		Name: "EventFormattingAgent", Summary: "Reshapes each event with templates and regular expressions.",
		Receives: true, Creates: true,
		DefaultOptions: `{
  "instructions": {
    "message": "You received a text {{text}} from {{fields.from}}",
    "agent": "{{agent.type}}",
    "some_other_field": "Looks like the weather is going to be {{fields.weather}}"
  },
  "mode": "clean"
}`,
	}, EventFormatting{})
}

// Validate is Huginn's validate_options for this type.
func (EventFormatting) Validate(opts *value.Map) []agent.Problem {
	var out []agent.Problem
	add := func(field, message string) { out = append(out, agent.Problem{Field: field, Message: message}) }
	mode := opts.Get("mode")
	if !agent.Present(opts.Get("instructions")) || !agent.Present(mode) {
		add("instructions", "instructions and mode need to be present.")
	}
	if agent.Present(mode) {
		// Huginn tests for a substring of "clean merge".
		if s := agent.Str(mode); !strings.Contains(s, "{{") && !strings.Contains("clean merge", s) {
			add("mode", "mode must be 'clean' or 'merge'")
		}
	}

	matchers := opts.Get("matchers")
	if matchers == nil || matchers == false {
		return out
	}
	list, ok := matchers.([]any)
	if !ok {
		add("matchers", "matchers must be an array if present")
		return out
	}
	for _, e := range list {
		m := agent.Map(e)
		if m == nil {
			add("matchers", "each matcher must be a hash")
			continue
		}
		if re := m.Get("regexp"); agent.Present(re) {
			pattern, ok := re.(string)
			if ok {
				_, err := rubyre.Compile(pattern, false)
				ok = err == nil
			}
			if !ok {
				add("matchers", "bad regexp found in matchers: "+value.RubyToS(re))
			}
		} else {
			add("matchers", "regexp is mandatory for a matcher and must be a string")
		}
		if !agent.Present(m.Get("path")) {
			add("matchers", "path is mandatory for a matcher and must be a string")
		}
		if to := m.Get("to"); agent.Present(to) {
			if _, ok := to.(string); !ok {
				add("matchers", "to must be a string if present in a matcher")
			}
		}
	}
	return out
}

type eventFormattingMatcher struct {
	re   *rubyre.Regexp
	path string
	to   any
}

func eventFormattingMatchers(opt any) ([]eventFormattingMatcher, error) {
	if opt == nil || opt == false {
		return nil, nil
	}
	list, ok := opt.([]any)
	if !ok {
		return nil, errors.New("matchers must be an array")
	}
	out := make([]eventFormattingMatcher, 0, len(list))
	for _, e := range list {
		m := agent.Map(e)
		if m == nil {
			return nil, errors.New("each matcher must be a hash")
		}
		pattern, ok := m.Get("regexp").(string)
		if !ok {
			return nil, errors.New("regexp is mandatory for a matcher and must be a string")
		}
		re, err := rubyre.Compile(pattern, false)
		if err != nil {
			return nil, err
		}
		out = append(out, eventFormattingMatcher{re, agent.Str(m.Get("path")), m.Get("to")})
	}
	return out, nil
}

// eventFormattingMatch runs the matchers. It returns the values the templates
// see, and the payload that merge mode starts from: they differ by the captures
// that Huginn writes outside the objects of the event.
func eventFormattingMatch(ctx context.Context, matchers []eventFormattingMatcher, event agent.Event, scope *liquid.Scope) (seen, base *value.Map, err error) {
	seen, base = event.Payload.Clone(), event.Payload.Clone()
	for _, m := range matchers {
		s := scope.With(seen, event.CreatedAt)
		text, err := liquid.RenderString(ctx, m.path, s)
		if err != nil {
			return nil, nil, err
		}
		match, err := m.re.Find(text)
		if err != nil {
			return nil, nil, err
		}
		if match == nil {
			continue
		}
		target := seen
		if m.to != nil && m.to != false {
			to := agent.Str(m.to)
			if sub := agent.Map(seen.Get(to)); sub != nil {
				target = sub.Clone()
			} else {
				target = value.NewMap()
			}
			seen.Set(to, target)
			// An object of the event is changed in place upstream.
			if agent.Map(event.Payload.Get(to)) != nil {
				base.Set(to, target)
			}
		}
		for i := 0; i < match.Size(); i++ {
			var group any
			if s, ok := match.Group(i); ok {
				group = s
			}
			target.Set(strconv.Itoa(i), group)
		}
		for _, name := range m.re.Names() {
			var group any
			if s, ok := match.Named(name); ok {
				group = s
			}
			target.Set(name, group)
		}
	}
	return seen, base, nil
}

// Run makes one new event from each received event.
func (EventFormatting) Run(ctx context.Context, in agent.Input) (agent.Output, error) {
	var out agent.Output
	matchers, err := eventFormattingMatchers(in.Options.Get("matchers"))
	if err != nil {
		return out, err
	}
	for _, event := range in.Events {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		scope := agent.EventScope(in.Env, event)
		base := event.Payload
		if matchers != nil {
			var seen *value.Map
			if seen, base, err = eventFormattingMatch(ctx, matchers, event, scope); err != nil {
				return out, err
			}
			source := scope.Source
			scope = scope.With(seen, event.CreatedAt)
			scope.Source = source
		}
		opts, err := agent.Interpolate(ctx, value.NewMap(
			"mode", in.Options.Get("mode"),
			"instructions", in.Options.Get("instructions"),
		), scope)
		if err != nil {
			return out, err
		}
		instructions := agent.Map(opts.Get("instructions"))
		if instructions == nil {
			return out, errors.New("instructions must be a hash")
		}
		payload := value.NewMap()
		if agent.Str(opts.Get("mode")) == "merge" {
			payload = base
		}
		out.Events = append(out.Events, agent.NewEvent{Payload: payload.Merge(instructions), Parent: event.ID})
	}
	return out, nil
}
