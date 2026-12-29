package agents

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/extract"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/rubyre"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

// TriggerAgent is Huginn's TriggerAgent.
type TriggerAgent struct{}

func init() {
	agent.Register(agent.TypeInfo{
		Name: "TriggerAgent", Summary: "Passes on events that match rules.",
		Receives: true, Creates: true,
		DefaultOptions: `{
  "expected_receive_period_in_days": 2,
  "keep_event": false,
  "rules": [
    {
      "type": "regex",
      "value": "foo\\d+bar",
      "path": "$.topkey.subkey.subkey.goal"
    }
  ],
  "message": "Looks like your pattern matched in '{{value}}'!"
}`,
	}, TriggerAgent{})
}

var comparisons = []string{"regex", "!regex", "field<value", "field<=value", "field==value", "field!=value", "field>=value", "field>value", "not in"}

// Validate is Huginn's validate_options for this type.
func (TriggerAgent) Validate(opts *value.Map) []agent.Problem {
	var out []agent.Problem
	add := func(field, message string) { out = append(out, agent.Problem{Field: field, Message: message}) }
	rules, _ := opts.Get("rules").([]any)
	valid := agent.Present(opts.Get("expected_receive_period_in_days")) && len(rules) > 0
	for _, rule := range rules {
		switch r := rule.(type) {
		case string:
		case *value.Map:
			_, hasValue := r.Lookup("value")
			kind, _ := r.Get("type").(string)
			path, _ := r.Get("path").(string)
			valid = valid && hasValue && slices.Contains(comparisons, kind) && strings.TrimSpace(path) != ""
			if strings.TrimSpace(path) != "" && !validPath(path) {
				add("rules", "JSONPath must use RFC 9535 syntax")
			}
		default:
			valid = false
		}
	}
	if !valid {
		add("rules", "expected_receive_period_in_days, message, and rules, with a type, value, and path for every rule, are required")
	}
	keep := opts.Get("keep_event")
	if !agent.Present(opts.Get("message")) && !agent.IsTrue(keep) {
		add("message", "message is required unless keep_event is true")
	}
	if postProvided(keep) && agent.Boolify(keep) == nil {
		add("keep_event", "keep_event, when present, must be a boolean value")
	}
	if m := opts.Get("must_match"); agent.Present(m) {
		if n := int(value.ToF(m)); n < 1 {
			add("must_match", "If used, the 'must_match' option must be a positive integer")
		} else if n > len(rules) {
			add("must_match", "If used, the 'must_match' option must be equal to or less than the number of rules")
		}
	}
	return out
}

// Run tests each received event against the rules.
func (TriggerAgent) Run(ctx context.Context, in agent.Input) (agent.Output, error) {
	var out agent.Output
	for _, event := range in.Events {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		scope := agent.EventScope(in.Env, event)
		opts, err := agent.Interpolate(ctx, in.Options, scope)
		if err != nil {
			return out, err
		}
		rules, ok := opts.Get("rules").([]any)
		if !ok {
			return out, errors.New("rules must be a list")
		}
		matched := 0
		for _, rule := range rules {
			ok, err := matches(rule, event.Payload)
			if err != nil {
				return out, err
			}
			if ok {
				matched++
			}
		}
		if m := in.Options.Get("must_match"); agent.Present(m) {
			if matched < int(value.ToF(m)) {
				continue
			}
		} else if matched < len(rules) {
			continue
		}
		message := opts.Get("message")
		var payload *value.Map
		if agent.IsTrue(opts.Get("keep_event")) {
			payload = event.Payload.Clone()
			if agent.Present(message) {
				payload.Set("message", message)
			}
		} else {
			payload = value.NewMap("message", message)
		}
		out.Events = append(out.Events, agent.NewEvent{Payload: payload, Parent: event.ID})
	}
	return out, nil
}

// valueAt is Huginn's value_at: the first value the path selects.
func valueAt(data *value.Map, path string) (any, error) {
	rest, escaped := strings.CutPrefix(path, "escape ")
	values, err := extract.JSONPath(data, rest)
	if err != nil || len(values) == 0 {
		return nil, err
	}
	if escaped {
		return escape(value.RubyToS(values[0])), nil
	}
	return values[0], nil
}

// toFloat is to_f, which only numbers, strings and nil have in Ruby.
func toFloat(v any) (float64, error) {
	switch v.(type) {
	case bool, []any, *value.Map:
		return 0, fmt.Errorf("undefined method 'to_f' for %s", value.RubyToS(v))
	}
	return value.ToF(v), nil
}

func matches(rule any, payload *value.Map) (bool, error) {
	r, ok := rule.(*value.Map)
	if !ok {
		return agent.IsTrue(rule), nil
	}
	path, _ := r.Get("path").(string)
	got, err := valueAt(payload, path)
	if err != nil {
		return false, err
	}
	want, ok := r.Get("value").([]any)
	if !ok {
		want = []any{r.Get("value")}
	}
	kind := agent.Str(r.Get("type"))
	text := value.RubyToS(got)
	switch kind {
	case "not in":
		return !slices.ContainsFunc(want, func(w any) bool { return w == any(text) }), nil
	case "field==value":
		return slices.ContainsFunc(want, func(w any) bool { return w == any(text) }), nil
	}
	for _, w := range want {
		var hit bool
		switch kind {
		case "regex", "!regex":
			pattern, ok := w.(string)
			if !ok {
				return false, fmt.Errorf("no implicit conversion of %s into String", value.RubyToS(w))
			}
			re, err := rubyre.Compile(pattern, true)
			if err != nil {
				return false, err
			}
			if hit, err = re.Test(text); err != nil {
				return false, err
			}
			hit = hit == (kind == "regex")
		case "field>value", "field>=value", "field<value", "field<=value":
			a, err := toFloat(got)
			if err != nil {
				return false, err
			}
			b, err := toFloat(w)
			if err != nil {
				return false, err
			}
			switch kind {
			case "field>value":
				hit = a > b
			case "field>=value":
				hit = a >= b
			case "field<value":
				hit = a < b
			default:
				hit = a <= b
			}
		case "field!=value":
			hit = text != value.RubyToS(w)
		default:
			return false, fmt.Errorf("Invalid type of %s in TriggerAgent", kind)
		}
		if hit {
			return true, nil
		}
	}
	return false, nil
}
