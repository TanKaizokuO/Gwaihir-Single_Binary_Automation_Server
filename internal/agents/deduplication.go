package agents

import (
	"context"
	"encoding/json"
	"errors"
	"hash/crc32"
	"slices"
	"strconv"
	"unicode/utf8"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

// DeDuplication is Huginn's DeDuplicationAgent.
type DeDuplication struct{}

func init() {
	agent.Register(agent.TypeInfo{
		Name: "DeDuplicationAgent", Summary: "Passes on events it has not seen before.",
		Receives: true, Creates: true,
		DefaultOptions: `{
  "property": "{{value}}",
  "lookback": 100,
  "expected_update_period_in_days": 1
}`,
	}, DeDuplication{})
}

// Validate is Huginn's validate_options for this type.
func (DeDuplication) Validate(opts *value.Map) []agent.Problem {
	if agent.Present(opts.Get("lookback")) && agent.Present(opts.Get("expected_update_period_in_days")) {
		return nil
	}
	return []agent.Problem{{Field: "lookback", Message: "The lookback and expected_update_period_in_days fields are all required."}}
}

// deduplicationSorted orders the keys of every object, as Utils.stable_json.
func deduplicationSorted(v any) any {
	switch x := v.(type) {
	case *value.Map:
		out := value.NewMap()
		for _, k := range slices.Sorted(slices.Values(x.Keys())) {
			out.Set(k, deduplicationSorted(x.Get(k)))
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = deduplicationSorted(e)
		}
		return out
	}
	return v
}

// deduplicationKey is what is remembered: long values as their CRC32.
func deduplicationKey(property any) (any, error) {
	text := value.RubyToS(property)
	if utf8.RuneCountInString(text) <= 10 {
		return property, nil
	}
	s, ok := property.(string)
	if !ok {
		return nil, errors.New("property must be a string")
	}
	return strconv.FormatUint(uint64(crc32.ChecksumIEEE([]byte(s))), 10), nil
}

// Run re-emits each event whose property is not in the memory.
func (DeDuplication) Run(ctx context.Context, in agent.Input) (agent.Output, error) {
	var out agent.Output
	memory := value.NewMap()
	if len(in.Memory) > 0 {
		v, err := value.Decode(in.Memory)
		if err != nil {
			return out, err
		}
		if m := agent.Map(v); m != nil {
			memory = m
		}
	}
	seen, _ := memory.Get("properties").([]any)
	if seen == nil {
		seen = []any{}
	}
	for _, event := range in.Events {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		opts, err := agent.Interpolate(ctx, in.Options, agent.EventScope(in.Env, event))
		if err != nil {
			return out, err
		}
		emit := agent.NewEvent{Payload: event.Payload, Parent: event.ID}
		var key any
		switch {
		case !agent.Present(in.Options.Get("property")):
			key, err = deduplicationKey(value.Dump(deduplicationSorted(event.Payload)))
		case value.RubyToS(opts.Get("property")) == "":
			out.Events = append(out.Events, emit)
			in.Env.Logf(agent.Info, "Propagating new event as its property is empty.")
			continue
		default:
			key, err = deduplicationKey(opts.Get("property"))
		}
		if err != nil {
			return out, err
		}
		if slices.ContainsFunc(seen, func(v any) bool { return value.Equal(v, key) }) {
			in.Env.Logf(agent.Info, "Not propagating as incoming event is a duplicate.")
			continue
		}
		out.Events = append(out.Events, emit)
		in.Env.Logf(agent.Info, "Propagating new event as '%s' is a new unique property.", value.RubyToS(key))
		if amount := int(value.ToF(opts.Get("lookback"))); amount != 0 && len(seen) == amount {
			seen = seen[1:]
		}
		seen = append(seen, key)
	}
	memory.Set("properties", seen)
	out.Memory = json.RawMessage(value.Dump(memory))
	return out, nil
}
