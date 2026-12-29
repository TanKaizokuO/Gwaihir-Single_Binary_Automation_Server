package app

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/web"
)

func TestReportNamesEveryLinkThatIsAdded(t *testing.T) {
	ctx := context.Background()
	a := openApp(t, t.TempDir())
	trigger := func(guid string) string {
		return agentJSON("TriggerAgent", guid, `{"expected_receive_period_in_days":"1","message":"m","rules":[{"type":"field==value","path":"x","value":"y"}]}`)
	}
	commander := agentJSON("CommanderAgent", "boss", `{"action":"run"}`)
	agents := []string{trigger("one"), trigger("two"), commander}
	if _, err := a.ImportFile(ctx, scenarioFile("s", "", agents...), false); err != nil {
		t.Fatal(err)
	}
	for _, guid := range []string{"one", "two"} {
		x, err := a.store.AgentByGUID(ctx, guid)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.SetAgentDisabled(ctx, x.ID, false); err != nil {
			t.Fatal(err)
		}
	}
	linked := []byte(strings.Replace(string(scenarioFile("s", `{"source":0,"receiver":1}`, agents...)),
		`"links":[`, `"control_links":[{"controller":2,"control_target":0}],"links":[`, 1))
	want := []string{"New link: its events will go to “Agent two”.", "New link: it can control “Agent one”."}

	check, err := a.CheckFile(ctx, linked)
	if err != nil {
		t.Fatal(err)
	}
	page, err := a.CheckImport(ctx, web.ImportSource{JSON: linked})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(page.Agents[0].Warnings, want[0]) || !slices.Contains(page.Agents[2].Warnings, want[1]) {
		t.Errorf("the page: %q, %q", page.Agents[0].Warnings, page.Agents[2].Warnings)
	}
	done, err := a.ImportFile(ctx, linked, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range want {
		if !strings.Contains(check.Text, line) || !strings.Contains(done.Text, line) {
			t.Errorf("%q is not in both reports:\n%s\n%s", line, check.Text, done.Text)
		}
	}
	// They are there now, so they are not new.
	again, err := a.CheckFile(ctx, linked)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(again.Text, "New link") {
		t.Errorf("stored links are called new:\n%s", again.Text)
	}
}

func TestPageReportShowsWhereLongValuesDiffer(t *testing.T) {
	ctx := context.Background()
	a := openApp(t, t.TempDir())
	file := func(end string) []byte {
		return scenarioFile("s", "", agentJSON("TriggerAgent", "one",
			`{"expected_receive_period_in_days":"1","message":"`+strings.Repeat("é", 900)+end+`","rules":[{"type":"field==value","path":"x","value":"y"}]}`))
	}
	if _, err := a.ImportFile(ctx, file("before"), false); err != nil {
		t.Fatal(err)
	}
	r, err := a.CheckImport(ctx, web.ImportSource{JSON: file("after")})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Agents[0].Differences) != 1 {
		t.Fatalf("differences %v", r.Agents[0].Differences)
	}
	// The page shows 600 bytes of a value.
	d := r.Agents[0].Differences[0]
	for text, part := range map[string]string{d.Old: "before", d.New: "after"} {
		if i := strings.Index(text, part); i < 0 || i+len(part) > 600 {
			t.Errorf("%q is not in what the page shows: %d bytes, at %d", part, len(text), i)
		}
	}
}

func TestOversizedImportIsTooLargeInEveryForm(t *testing.T) {
	s := serve(t, nil)
	b := s.admin()
	for _, kind := range []string{"application/x-www-form-urlencoded", "text/plain", ""} {
		body := strings.NewReader("text=" + strings.Repeat("x", 7<<20))
		header := map[string]string{}
		if kind != "" {
			header["Content-Type"] = kind
		}
		if res, _ := b.do("POST", "/scenarios/import", body, header); res.StatusCode != http.StatusRequestEntityTooLarge {
			t.Errorf("7 MB as %q: %d", kind, res.StatusCode)
		}
	}
}
