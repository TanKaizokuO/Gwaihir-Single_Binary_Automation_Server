package agents

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

// EmailDigest is Huginn's EmailDigestAgent.
type EmailDigest struct{}

func init() {
	agent.Register(agent.TypeInfo{
		Name: "EmailDigestAgent", Summary: "Collects events and mails them together on a schedule.",
		Schedule: true, Receives: true,
		DefaultSchedule: "5am",
		DefaultOptions:  `{"subject":"You have some notifications!","headline":"Your notifications:","expected_receive_period_in_days":"2"}`,
	}, EmailDigest{})
}

// Validate is Huginn's validate_options for this type.
func (EmailDigest) Validate(opts *value.Map) []agent.Problem { return emailValidate(opts) }

// Run remembers the ids of received events, and on a check mails those events
// and forgets them. A failed run saves nothing, so the ids are kept.
func (EmailDigest) Run(ctx context.Context, in agent.Input) (agent.Output, error) {
	var out agent.Output
	memory, err := emailDigestMemory(in.Memory)
	if err != nil {
		return out, err
	}
	ids, _ := memory.Get("events").([]any)
	switch in.Trigger {
	case agent.Receive:
		if ids == nil {
			ids = []any{}
		}
		for _, event := range in.Events {
			ids = append(ids, int(event.ID))
		}
	case agent.Check:
		if len(ids) == 0 {
			return out, nil
		}
		if err := emailDigestSend(ctx, in, ids); err != nil {
			return out, err
		}
		ids = []any{}
	default:
		return out, nil
	}
	memory.Set("events", ids)
	out.Memory = json.RawMessage(value.Dump(memory))
	return out, nil
}

func emailDigestMemory(raw json.RawMessage) (*value.Map, error) {
	if len(raw) == 0 {
		return value.NewMap(), nil
	}
	v, err := value.Decode(raw)
	if err != nil {
		return nil, fmt.Errorf("cannot read the memory: %w", err)
	}
	if m := agent.Map(v); m != nil {
		return m, nil
	}
	return value.NewMap(), nil
}

func emailDigestSend(ctx context.Context, in agent.Input, ids []any) error {
	wanted := make([]int64, len(ids))
	for i, id := range ids {
		wanted[i] = int64(value.ToF(id))
	}
	events, err := in.Env.Events(ctx, wanted)
	if err != nil {
		return err
	}
	groups := make([]emailGroup, len(events))
	for i, event := range events {
		groups[i] = emailPresent(event.Payload)
	}
	opts, err := agent.Interpolate(ctx, in.Options, in.Env.Scope)
	if err != nil {
		return err
	}
	for _, to := range emailRecipients(opts) {
		name := emailName(to)
		if err := in.Env.Send(ctx, emailCompose(opts, to, nil, groups)); err != nil {
			in.Env.Logf(agent.Error, "Error sending digest mail to %s: %v", name, err)
			return err
		}
		in.Env.Logf(agent.Info, "Sent digest mail to %s", name)
	}
	return nil
}
