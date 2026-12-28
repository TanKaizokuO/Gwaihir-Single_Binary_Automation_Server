package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/spike/extract"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/spike/rubyre"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/spike/value"
)

// TriggerAgent is Huginn's TriggerAgent.
type TriggerAgent struct{}

var comparisons = []string{"regex", "!regex", "field<value", "field<=value", "field==value", "field!=value", "field>=value", "field>value", "not in"}

// Validate is Huginn's validate_options for this type.
func (TriggerAgent) Validate(opts *value.Map) []Problem {
	var out []Problem
	add := func(field, message string) { out = append(out, Problem{field, message}) }
	rules, _ := opts.Get("rules").([]any)
	valid := present(opts.Get("expected_receive_period_in_days")) && len(rules) > 0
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
	if !present(opts.Get("message")) && !isTrue(keep) {
		add("message", "message is required unless keep_event is true")
	}
	if keep != nil && keep != "" && boolify(keep) == nil {
		add("keep_event", "keep_event, when present, must be a boolean value")
	}
	if m := opts.Get("must_match"); present(m) {
		if n := int(value.ToF(m)); n < 1 {
			add("must_match", "If used, the 'must_match' option must be a positive integer")
		} else if n > len(rules) {
			add("must_match", "If used, the 'must_match' option must be equal to or less than the number of rules")
		}
	}
	return out
}

// Run tests each received event against the rules.
func (TriggerAgent) Run(ctx context.Context, in Input) (Output, error) {
	var out Output
	for _, event := range in.Events {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		scope := eventScope(in.Env, event)
		opts, err := interpolate(ctx, in.Options, scope)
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
		if m := in.Options.Get("must_match"); present(m) {
			if matched < int(value.ToF(m)) {
				continue
			}
		} else if matched < len(rules) {
			continue
		}
		message := opts.Get("message")
		var payload *value.Map
		if isTrue(opts.Get("keep_event")) {
			payload = event.Payload.Clone()
			if present(message) {
				payload.Set("message", message)
			}
		} else {
			payload = value.NewMap("message", message)
		}
		out.Events = append(out.Events, NewEvent{payload})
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
		return isTrue(rule), nil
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
	kind := str(r.Get("type"))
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
