package app

import (
	"context"
	"testing"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
)

// An agent that is turned on handles what arrived while it was off, or skips it.
func TestEnableWithBacklog(t *testing.T) {
	for _, skip := range []bool{false, true} {
		ctx := context.Background()
		a, err := Open(ctx, t.TempDir(), Options{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = a.Close() }()
		if _, err := a.ImportFile(ctx, []byte(`{"schema_version":1,"name":"S","guid":"s1","links":[{"source":0,"receiver":1}],"agents":[
			{"type":"Agents::WebhookAgent","guid":"hook","name":"Hook","options":{"secret":"sample-secret","expected_receive_period_in_days":"1","payload_path":"$"}},
			{"type":"Agents::TriggerAgent","guid":"rule","name":"Rule","options":{"expected_receive_period_in_days":"1","message":"m","rules":[{"type":"field==value","path":"x","value":"y"}]}}]}`), false); err != nil {
			t.Fatal(err)
		}
		hook, err := a.store.AgentByGUID(ctx, "hook")
		if err != nil {
			t.Fatal(err)
		}
		rule, err := a.store.AgentByGUID(ctx, "rule")
		if err != nil {
			t.Fatal(err)
		}
		if err := a.SetAgentDisabled(ctx, hook.ID, false); err != nil {
			t.Fatal(err)
		}
		send := func() {
			t.Helper()
			res, err := a.engine.Web(ctx, hook.ID, &agent.WebRequest{Method: "POST", Secret: "sample-secret", Body: []byte(`{"x":"y"}`),
				Header: map[string][]string{"Content-Type": {"application/json"}}})
			if err != nil || res.Status >= 300 {
				t.Fatalf("webhook: %v, %v", res, err)
			}
		}
		send()
		send()
		view, err := a.Agent(ctx, rule.ID)
		if err != nil {
			t.Fatal(err)
		}
		scene, err := a.Scenario(ctx, view.Scenarios[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		if view.Backlog != 2 || scene.Backlog != 2 {
			t.Fatalf("backlog %d and %d, want 2", view.Backlog, scene.Backlog)
		}
		want := 3
		if skip {
			want = 1
			if n, err := a.EnableScenarioSkipping(ctx, scene.ID); err != nil || n != 1 {
				t.Fatalf("enabled %d, %v", n, err)
			}
		} else if err := a.SetAgentDisabled(ctx, rule.ID, false); err != nil {
			t.Fatal(err)
		}
		send()
		if got, err := a.store.Pending(ctx, rule.ID, 10); err != nil || len(got) != want {
			t.Errorf("skip %v: %d events to receive, %v, want %d", skip, len(got), err, want)
		}
	}
}
