package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/secret"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/store"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/web"
)

func openApp(t *testing.T, dir string) *App {
	t.Helper()
	a, err := Open(context.Background(), dir, Options{Overrides: map[string]Override{keyAllowed: {Value: "127.0.0.1", From: "test"}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	return a
}

// try runs an agent dry on an event and fails the test if that takes long.
func try(t *testing.T, kind, options, event string) web.DryRunResult {
	t.Helper()
	ctx := context.Background()
	a := openApp(t, t.TempDir())
	if _, err := a.ImportFile(ctx, scenarioFile("s", "", agentJSON(kind, "a", options)), false); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	r, err := a.DryRunNamed(ctx, "a", event)
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(began); d > 15*time.Second {
		t.Errorf("it took %s", d)
	}
	return r
}

// told is everything a dry run shows.
func told(t *testing.T, r web.DryRunResult) string {
	t.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestHostileInputEndsSoon(t *testing.T) {
	bomb := `<?xml version="1.0"?><!DOCTYPE a [<!ENTITY x0 "ha">`
	for i := 1; i < 30; i++ {
		x := func(n int) string { return "x" + string(rune('0'+n/10)) + string(rune('0'+n%10)) }
		from := "&x0;"
		if i > 1 {
			from = "&" + x(i-1) + ";"
		}
		bomb += `<!ENTITY ` + x(i) + ` "` + strings.Repeat(from, 10) + `">`
	}
	bomb += `]><a><t>&x29;</t></a>`
	secretFile := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(secretFile, []byte("inside-the-file"), 0o600); err != nil {
		t.Fatal(err)
	}
	pages := map[string]string{
		"/bomb": bomb,
		"/file": `<?xml version="1.0"?><!DOCTYPE a [<!ENTITY f SYSTEM "file://` + secretFile + `">]><a><t>[&f;]</t></a>`,
		"/deep": strings.Repeat("[", 200_000) + strings.Repeat("]", 200_000),
		"/html": strings.Repeat("<div>", 200_000),
		"/slow": strings.Repeat("a", 5000) + "!",
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(pages[r.URL.Path]))
	}))
	t.Cleanup(s.Close) // after the parallel tests
	page := func(kind, path, extract string) string {
		return `{"expected_update_period_in_days":"2","mode":"all","type":"` + kind + `","url":"` + s.URL + path + `","extract":{"t":` + extract + `}}`
	}
	format := func(template string) string {
		return `{"mode":"clean","instructions":{"m":"` + template + `"}}`
	}
	endless := `{% for a in (1..1000000) %}{% for b in (1..1000000) %}`
	for name, x := range map[string]struct {
		kind, options string
		fails         bool
	}{
		"xml bomb":       {"WebsiteAgent", page("xml", "/bomb", `{"xpath":"//t","value":"string(.)"}`), false}, // the text is dropped
		"xml file":       {"WebsiteAgent", page("xml", "/file", `{"xpath":"//t","value":"string(.)"}`), false},
		"deep json":      {"WebsiteAgent", page("json", "/deep", `{"path":"$..a"}`), true},
		"deep html":      {"WebsiteAgent", page("html", "/html", `{"css":"p","value":"string(.)"}`), false},
		"slow regex":     {"WebsiteAgent", page("text", "/slow", `{"regexp":"^(a|aa)+$","index":0}`), true},
		"feed bomb":      {"RssAgent", `{"expected_update_period_in_days":"2","url":"` + s.URL + `/bomb"}`, false},
		"endless output": {"EventFormattingAgent", format(endless + `xxxxxxxxxx{% endfor %}{% endfor %}`), true},
		"doubling":       {"EventFormattingAgent", format(`{% assign s = 'aaaaaaaaaa' %}{% for a in (1..60) %}{% assign s = s | append: s %}{% endfor %}{{ s | size }}`), true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := try(t, x.kind, x.options, `{"a":1}`)
			text := told(t, r)
			if len(text) > 1<<20 {
				t.Errorf("%d bytes came out", len(text))
			}
			problem := r.Error != "" || slices.ContainsFunc(r.Log, func(l web.LogLine) bool { return l.Level == agent.Error })
			if x.fails && !problem {
				t.Errorf("no problem was reported: %.500s", text)
			}
			if strings.Contains(text, "inside-the-file") {
				t.Error("an entity read a file")
			}
			t.Logf("%s; %.200s", r.Took, r.Error)
		})
	}
}

func TestDeepJSONFromOutside(t *testing.T) {
	deep := strings.Repeat("[", 100_000) + strings.Repeat("]", 100_000)
	s := serve(t, nil)
	b := s.admin()
	s.load(true, scenarioFile("s", "", hookAgent("on", "")))
	hook := "/users/1/web_requests/1/" + hookSecret
	res, _ := b.do("POST", hook, strings.NewReader(`{"a":`+deep+`}`), map[string]string{"Content-Type": "application/json"})
	if res.StatusCode < 400 || res.StatusCode >= 500 {
		t.Errorf("a webhook: %d", res.StatusCode)
	}
	if _, err := s.control().ImportFile(context.Background(), []byte(`{"schema_version":1,"name":"d","guid":"d","agents":`+deep+`,"links":[]}`), false); err == nil {
		t.Error("a deep scenario was imported")
	}
	if res, _ := b.get("/healthz"); res.StatusCode != 200 {
		t.Errorf("health after that: %d", res.StatusCode)
	}
}

func TestImportedAgentsStartDisabledAndTheReportNamesHostsAndCredentials(t *testing.T) {
	ctx := context.Background()
	a := openApp(t, t.TempDir())
	file := scenarioFile("s", "",
		`{"type":"Agents::PostAgent","guid":"p","name":"p","disabled":false,"options":{"post_url":"https://out.example/x","expected_receive_period_in_days":"1","payload":{"k":"{% credential k %}"}}}`,
		agentJSON("DataOutputAgent", "f", `{"secrets":["`+hookSecret+`"],"expected_receive_period_in_days":"2","push_hubs":["https://hub.example/"],"template":{"title":"t","item":{"title":"x"}}}`),
		agentJSON("RssAgent", "r", `{"expected_update_period_in_days":"2","url":["https://one.example/","https://two.example/"]}`))
	report, err := a.CheckImport(ctx, web.ImportSource{JSON: file})
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"out.example", "hub.example", "one.example", "two.example"} {
		if !slices.Contains(report.Hosts, host) {
			t.Errorf("%s is not in the report: %v", host, report.Hosts)
		}
	}
	if len(report.Credentials) != 1 || report.Credentials[0].Name != "k" || report.Credentials[0].Exists {
		t.Errorf("credentials %+v", report.Credentials)
	}
	if _, err := a.ApplyImport(ctx, web.ImportChoice{Token: report.Token}); err != nil {
		t.Fatal(err)
	}
	for _, guid := range []string{"p", "f", "r"} {
		if x, err := a.store.AgentByGUID(ctx, guid); err != nil || !x.Disabled {
			t.Errorf("%s: disabled %v, %v", guid, x.Disabled, err)
		}
	}
}

func TestImportAgainOverExistingAgents(t *testing.T) {
	ctx := context.Background()
	a := openApp(t, t.TempDir())
	trigger := func(guid, message string) string {
		return agentJSON("TriggerAgent", guid, `{"expected_receive_period_in_days":"1","message":"`+message+`","rules":[{"type":"field==value","path":"x","value":"y"}]}`)
	}
	agentOf := func(guid string) store.Agent {
		t.Helper()
		x, err := a.store.AgentByGUID(ctx, guid)
		if err != nil {
			t.Fatal(err)
		}
		return x
	}
	first := scenarioFile("s", `{"source":0,"receiver":1}`, trigger("one", "old"), trigger("two", "same"))
	if _, err := a.ImportFile(ctx, first, false); err != nil {
		t.Fatal(err)
	}
	one, two := agentOf("one"), agentOf("two")
	if err := a.SetAgentDisabled(ctx, one.ID, false); err != nil {
		t.Fatal(err)
	}
	memory := `{"n":7}`
	now := time.Now()
	if _, _, err := a.store.Finish(ctx, store.Result{Run: store.Run{AgentID: one.ID, Trigger: store.Web, Started: now}, Finished: now,
		Memory: &memory, Events: []store.NewEvent{{Payload: `{"kept":1}`}}}); err != nil {
		t.Fatal(err)
	}
	r, err := a.ImportFile(ctx, scenarioFile("s", `{"source":0,"receiver":1},{"source":1,"receiver":2}`,
		trigger("one", "new"), trigger("two", "same"), trigger("three", "added")), false)
	if err != nil {
		t.Fatal(err)
	}
	if r.Created != 1 || r.Updated != 1 || r.Kept != 1 {
		t.Errorf("created %d, updated %d, kept %d", r.Created, r.Updated, r.Kept)
	}
	// SPEC section 7: what an import changes starts disabled. The rest stays.
	got := agentOf("one")
	if got.ID != one.ID || !got.Disabled || got.Memory != memory || decoded(got.Options).Get("message") != "new" {
		t.Errorf("the changed agent is now %+v", got)
	}
	if n, err := a.store.CountEvents(ctx, one.ID); err != nil || n != 1 {
		t.Errorf("%d events, %v", n, err)
	}
	if x := agentOf("two"); x.ID != two.ID || !x.Disabled {
		t.Errorf("the same agent is now %+v", x)
	}
	if !agentOf("three").Disabled {
		t.Error("the added agent is on")
	}
	if list, err := a.Agents(ctx, web.AgentFilter{}); err != nil || len(list) != 3 {
		t.Errorf("%d agents, %v", len(list), err)
	}
	// A file that cannot be read leaves all of it alone.
	if _, err := a.ImportFile(ctx, []byte(`{"schema_version":1,"name":"S","guid":"s","agents":[{"guid":"one"`), false); !errors.Is(err, ErrNotScenario) {
		t.Errorf("a cut file: %v", err)
	}
	if decoded(agentOf("one").Options).Get("message") != "new" {
		t.Error("a cut file changed an agent")
	}
}

func TestMissingWrongAndDamagedKeyFile(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	key := filepath.Join(dir, secret.KeyFile)
	a := openApp(t, dir)
	if _, err := os.Stat(key); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a key before it is needed: %v", err)
	}
	if err := a.SetCredential(ctx, "k", "sample-secret"); err != nil {
		t.Fatal(err)
	}
	good, err := os.ReadFile(key)
	if err != nil {
		t.Fatal(err)
	}
	_ = a.Close()
	other := t.TempDir()
	if _, err := secret.Create(other); err != nil {
		t.Fatal(err)
	}
	foreign, err := os.ReadFile(filepath.Join(other, secret.KeyFile))
	if err != nil {
		t.Fatal(err)
	}
	for name, x := range map[string]struct {
		file []byte
		want error
	}{"missing": {nil, secret.ErrNoKey}, "another": {foreign, secret.ErrWrongKey}, "damaged": {good[:20], secret.ErrBadKey}} {
		if err := os.Remove(key); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if x.file != nil {
			if err := os.WriteFile(key, x.file, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if name == "another" { // another folder's key stops the start
			if a, err := Open(ctx, dir, Options{}); !errors.Is(err, x.want) {
				t.Errorf("%s: %v", name, err)
				if err == nil {
					_ = a.Close()
				}
			}
		} else {
			a := openApp(t, dir) // the server starts all the same
			if text, _, err := a.credential(ctx, "k"); !errors.Is(err, x.want) || text != "" {
				t.Errorf("%s: %q, %v", name, text, err)
			}
			if err := a.SetCredential(ctx, "second", "sample-secret"); err == nil {
				t.Errorf("%s: a new credential was accepted", name)
			}
			_ = a.Close()
		}
		if now, err := os.ReadFile(key); x.file == nil && err == nil || x.file != nil && string(now) != string(x.file) {
			t.Errorf("%s: the key file was replaced", name)
		}
	}
	if err := os.WriteFile(key, good, 0o600); err != nil {
		t.Fatal(err)
	}
	if text, found, err := openApp(t, dir).credential(ctx, "k"); err != nil || !found || text != "sample-secret" {
		t.Errorf("with the right key again: %q, %v", text, err)
	}
}

func TestSecondServerOnTheSameFolder(t *testing.T) {
	s := serve(t, nil)
	if err := Serve(context.Background(), s.dir, ServeOptions{Listen: "127.0.0.1:0", Notes: &text{}}); !errors.Is(err, store.ErrLocked) {
		t.Errorf("error = %v", err)
	}
	if res, _ := s.browser().get("/healthz"); res.StatusCode != 200 {
		t.Errorf("the first server: %d", res.StatusCode)
	}
	if _, err := s.control().ExportNamed(context.Background(), "none"); !errors.Is(err, web.ErrNotFound) {
		t.Errorf("its socket: %v", err)
	}
}
