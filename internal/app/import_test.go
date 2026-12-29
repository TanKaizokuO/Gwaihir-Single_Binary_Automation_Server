package app

import (
	"context"
	"testing"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/web"
)

func TestImportChoicePerField(t *testing.T) {
	ctx := context.Background()
	a, err := Open(ctx, t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close() }()
	file := func(name, message string) []byte {
		return []byte(`{"schema_version":1,"name":"S","guid":"s1","links":[],"agents":[{"type":"Agents::TriggerAgent","guid":"a1","name":"` + name +
			`","options":{"expected_receive_period_in_days":"1","message":"` + message + `","rules":[{"type":"field==value","path":"x","value":"y"}]}}]}`)
	}
	if _, err := a.ImportFile(ctx, file("Old name", "old text"), false); err != nil {
		t.Fatal(err)
	}
	report, err := a.CheckImport(ctx, web.ImportSource{JSON: file("New name", "new text")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.ApplyImport(ctx, web.ImportChoice{Token: report.Token, KeepFields: map[string][]string{"a1": {"name"}}}); err != nil {
		t.Fatal(err)
	}
	got, err := a.store.AgentByGUID(ctx, "a1")
	if err != nil {
		t.Fatal(err)
	}
	if message := decoded(got.Options).Get("message"); got.Name != "Old name" || message != "new text" {
		t.Errorf("name %q and message %v, want the name here and the message of the file", got.Name, message)
	}
}
