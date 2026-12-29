package engine

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	_ "github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agents"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/fetch"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/store"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

// fake is an agent type made of a function.
type fake func(context.Context, agent.Input) (agent.Output, error)

func (fake) Validate(*value.Map) []agent.Problem { return nil }
func (f fake) Run(ctx context.Context, in agent.Input) (agent.Output, error) {
	return f(ctx, in)
}

func event(text string) agent.NewEvent {
	m := value.NewMap()
	m.Set("text", text)
	return agent.NewEvent{Payload: m}
}

type bench struct {
	*testing.T
	s        *store.Store
	types    map[string]fake
	finished chan store.Result
}

func setup(t *testing.T) *bench {
	t.Helper()
	s, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return &bench{t, s, map[string]fake{}, make(chan store.Result, 200)}
}

func (b *bench) options() Options {
	return Options{
		Lookup: func(kind string) (agent.Agent, agent.TypeInfo, bool) {
			if f, ok := b.types[kind]; ok {
				return f, agent.TypeInfo{Name: kind, Schedule: true, Receives: true, Creates: true, Web: true}, true
			}
			return agent.Lookup(kind)
		},
		Finished: func(r store.Result) { b.finished <- r },
	}
}

func (b *bench) add(kind, options string, sources ...int64) int64 {
	b.Helper()
	id, err := b.s.CreateAgent(context.Background(), store.Agent{Name: kind, Type: kind, Schedule: "never", Options: options}, store.Relations{Sources: sources})
	if err != nil {
		b.Fatal(err)
	}
	return id
}

func (b *bench) start(o Options) *Engine {
	b.Helper()
	e := New(b.s, o)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	go func() { stopped <- e.Run(ctx) }()
	b.Cleanup(func() {
		cancel()
		select {
		case err := <-stopped:
			if err != nil {
				b.Error(err)
			}
		case <-time.After(30 * time.Second):
			b.Error("the engine did not stop")
		}
	})
	return e
}

func (b *bench) next() store.Result {
	b.Helper()
	select {
	case r := <-b.finished:
		return r
	case <-time.After(20 * time.Second):
		b.Fatal("no run finished")
		return store.Result{}
	}
}

func TestEventsReachReceiversAndFailedReceivesAreRetried(t *testing.T) {
	ctx := context.Background()
	b := setup(t)
	b.types["Read"] = func(context.Context, agent.Input) (agent.Output, error) {
		return agent.Output{Events: []agent.NewEvent{event("a"), event("b")}, Memory: json.RawMessage(`{"n":1}`)}, nil
	}
	b.types["Good"] = func(_ context.Context, in agent.Input) (agent.Output, error) {
		if len(in.Events) != 2 || value.ToS(in.Events[1].Payload.Get("text")) != "b" {
			t.Errorf("received %+v", in.Events)
		}
		return agent.Output{}, nil
	}
	b.types["Bad"] = func(context.Context, agent.Input) (agent.Output, error) { return agent.Output{}, errors.New("no") }
	read := b.add("Read", "{}")
	b.add("Good", "{}", read)
	bad := b.add("Bad", "{}", read)
	e := b.start(b.options())
	if _, err := e.RunNow(ctx, read); err != nil {
		t.Fatal(err)
	}
	var failed store.Result
	for range 3 {
		if r := b.next(); r.Failed {
			failed = r
		}
	}
	if d := time.Until(failed.Retry); failed.Run.AgentID != bad || d < 20*time.Second || d > 30*time.Second {
		t.Errorf("failed run %+v, retry in %s", failed, d)
	}
	run, err := e.RetryRun(ctx, failed.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if again := b.next(); again.Run.ID != run || len(again.Run.EventIDs) != 2 {
		t.Errorf("retried as %+v, want run %d", again.Run, run)
	}
	if a, err := b.s.Agent(ctx, read); err != nil || a.Memory != `{"n":1}` {
		t.Errorf("memory %q, %v", a.Memory, err)
	}
}

func TestLoopIsStoppedAndNamed(t *testing.T) {
	ctx := context.Background()
	b := setup(t)
	pass := func(context.Context, agent.Input) (agent.Output, error) {
		return agent.Output{Events: []agent.NewEvent{event("x")}}, nil
	}
	b.types["One"], b.types["Two"] = pass, pass
	one := b.add("One", "{}")
	two := b.add("Two", "{}", one)
	a, err := b.s.Agent(ctx, one)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.s.UpdateAgent(ctx, a, store.Relations{Sources: []int64{two}}); err != nil {
		t.Fatal(err)
	}
	e := b.start(b.options())
	if _, err := e.RunNow(ctx, one); err != nil {
		t.Fatal(err)
	}
	for range 100 {
		if r := b.next(); r.Failed {
			if !strings.Contains(r.Error, `"One"`) || !strings.Contains(r.Error, `"Two"`) || !r.Retry.IsZero() {
				t.Errorf("stopped with %+v", r)
			}
			return
		}
	}
	t.Error("the loop did not stop")
}

func TestCrashTimeLimitAndShutdown(t *testing.T) {
	ctx := context.Background()
	b := setup(t)
	b.types["Crash"] = func(context.Context, agent.Input) (agent.Output, error) { panic("boom") }
	b.types["Hang"] = func(ctx context.Context, _ agent.Input) (agent.Output, error) {
		<-ctx.Done()
		return agent.Output{}, ctx.Err()
	}
	crash, hang := b.add("Crash", "{}"), b.add("Hang", "{}")
	o := b.options()
	o.RunLimit = 300 * time.Millisecond
	e := b.start(o)
	for id, want := range map[int64]string{crash: "boom", hang: "time limit"} {
		if _, err := e.RunNow(ctx, id); err != nil {
			t.Fatal(err)
		}
		if r := b.next(); !r.Failed || !strings.Contains(r.Error, want) {
			t.Errorf("result %+v, want %q", r, want)
		}
	}
}

func TestShutdownCancelsRunsAfterTheWait(t *testing.T) {
	b := setup(t)
	arrived := make(chan struct{}, 1)
	b.types["Hang"] = func(ctx context.Context, _ agent.Input) (agent.Output, error) {
		arrived <- struct{}{}
		<-ctx.Done()
		return agent.Output{}, ctx.Err()
	}
	o := b.options()
	o.ShutdownWait = 100 * time.Millisecond
	e := New(b.s, o)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopped := make(chan error, 1)
	go func() { stopped <- e.Run(ctx) }()
	if _, err := e.RunNow(context.Background(), b.add("Hang", "{}")); err != nil {
		t.Fatal(err)
	}
	<-arrived
	cancel()
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	counts, err := b.s.CountRuns(context.Background())
	if err != nil || counts[store.Failed] != 1 || counts[store.Running] != 0 {
		t.Errorf("counts = %v, %v", counts, err)
	}
}

func TestScheduledCheckIsSkippedWhileOneWaitsAndCrashIsRecovered(t *testing.T) {
	ctx := context.Background()
	b := setup(t)
	if _, err := b.s.CreateAgent(ctx, store.Agent{Name: "a", Type: "A", Schedule: "every_1m", Options: "{}"}, store.Relations{}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if _, _, err := b.s.Schedule(ctx, now, Next); err != nil {
		t.Fatal(err)
	}
	// After three minutes of downtime there is one run, not three.
	skipped, _, err := b.s.Schedule(ctx, now.Add(3*time.Minute), Next)
	if err != nil || len(skipped) != 0 {
		t.Fatalf("first: %v %v", skipped, err)
	}
	later := now.Add(6 * time.Minute)
	skipped, earliest, err := b.s.Schedule(ctx, later, Next)
	if err != nil || len(skipped) != 1 || !earliest.After(later) {
		t.Fatalf("second: %v %v %v", skipped, earliest, err)
	}
	ready, err := b.s.Ready(ctx, later, 10)
	if err != nil || len(ready) != 1 {
		t.Fatal(ready, err)
	}
	if _, err := b.s.Begin(ctx, ready[0].ID, later, func(store.Agent) int { return 1 }); err != nil {
		t.Fatal(err)
	}
	if n, err := b.s.Recover(ctx, later, retryAfter); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	counts, err := b.s.CountRuns(ctx)
	if err != nil || counts[store.Failed] != 1 || counts[store.Running] != 0 {
		t.Errorf("counts = %v, %v", counts, err)
	}
}

func TestDryRunSendsNothingAndReusesPages(t *testing.T) {
	ctx := context.Background()
	b := setup(t)
	fetched := 0
	o := b.options()
	o.Fetch = func(_ context.Context, q fetch.Request) (*fetch.Response, error) {
		fetched++
		if q.Method != "" && q.Method != http.MethodGet {
			t.Errorf("sent %s", q.Method)
		}
		return &fetch.Response{Status: 200, Header: http.Header{}, Body: []byte("<p>ok</p>"), URL: q.URL}, nil
	}
	e := New(b.s, o)
	site := DryRequest{Type: "WebsiteAgent", Name: "w", Options: `{"expected_update_period_in_days":"2","type":"html","mode":"all","url":"http://example.invalid/","extract":{"t":{"css":"p","value":"string(.)"}}}`}
	for i := range 2 {
		r, err := e.DryRun(ctx, site)
		if err != nil || r.Error != "" || len(r.Problems) > 0 || len(r.Events) != 1 || value.Dump(r.Events[0]) != `{"t":"ok"}` {
			t.Fatalf("dry run %d: %+v %v", i, r, err)
		}
		if len(r.Pages) != 1 || r.Pages[0].Reused != (i == 1) {
			t.Errorf("pages of run %d: %+v", i, r.Pages)
		}
		site.Reuse = r.Reuse
	}
	if fetched != 1 {
		t.Errorf("fetched %d times", fetched)
	}
	r, err := e.DryRun(ctx, DryRequest{Type: "PostAgent", Name: "p", Event: `{"a":1}`,
		Options: `{"post_url":"http://example.invalid/","expected_receive_period_in_days":"1","content_type":"json"}`})
	if err != nil || r.Error != "" || len(r.Calls) != 1 || r.Calls[0].Method != "POST" || !strings.Contains(r.Calls[0].Body, `"a"`) {
		t.Errorf("post: %+v %v", r, err)
	}
}

func TestWebRequests(t *testing.T) {
	ctx := context.Background()
	b := setup(t)
	hook := b.add("Agents::WebhookAgent", `{"expected_receive_period_in_days":"1","payload_path":"$"}`)
	a, err := b.s.Agent(ctx, hook)
	if err != nil {
		t.Fatal(err)
	}
	var options struct{ Secret string }
	if err := json.Unmarshal([]byte(a.Options), &options); err != nil || len(options.Secret) < 20 {
		t.Fatalf("no secret in %s (%v)", a.Options, err)
	}
	e := New(b.s, b.options())
	ask := func(id int64, secret string) *agent.WebResponse {
		res, err := e.Web(ctx, id, &agent.WebRequest{Method: "POST", Secret: secret, Format: "json",
			Header: http.Header{"Content-Type": {"application/json"}}, Body: []byte(`{"a":1}`)})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := ask(hook, options.Secret); res.Status >= 300 {
		t.Errorf("answer %d %s", res.Status, res.Body)
	}
	if n, err := b.s.CountEvents(ctx, hook); err != nil || n != 1 {
		t.Errorf("%d events, %v", n, err)
	}
	wrong, unknown := ask(hook, "wrong"), ask(999, "wrong")
	if wrong.Status != 404 || unknown.Status != 404 || string(wrong.Body) != string(unknown.Body) || wrong.ContentType != unknown.ContentType {
		t.Errorf("wrong secret %+v, unknown agent %+v", wrong, unknown)
	}
	id, err := b.s.DuplicateAgent(ctx, hook)
	if err != nil {
		t.Fatal(err)
	}
	if c, err := b.s.Agent(ctx, id); err != nil || !c.Disabled || strings.Contains(c.Options, options.Secret) {
		t.Errorf("copy %+v %v", c, err)
	}
}

// TestScreens runs every query of the screens once over a small database.
func TestScreens(t *testing.T) {
	ctx := context.Background()
	b := setup(t)
	s := b.s
	b.types["Read"] = func(_ context.Context, in agent.Input) (agent.Output, error) {
		in.Env.Match("t", 1)
		return agent.Output{Events: []agent.NewEvent{event("a"), event("b"), event("c")}}, nil
	}
	b.types["Take"] = func(context.Context, agent.Input) (agent.Output, error) { return agent.Output{}, nil }
	res, err := s.SaveImport(ctx, store.Import{
		Scenario: store.Scenario{GUID: "s", Name: "S"},
		Agents: []store.ImportAgent{
			{Agent: store.Agent{GUID: "r", Name: "Read", Type: "Read", Schedule: "every_1h", Options: `{"x":"{% credential k %}"}`}},
			{Agent: store.Agent{GUID: "t", Name: "Take", Type: "Take", Schedule: "never", Options: "{}"}},
		},
		Links: []store.ImportLink{{Source: 0, Receiver: 1}},
	})
	if err != nil {
		t.Fatal(err)
	}
	check := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
	missing, err := s.MissingCredentials(ctx)
	if err != nil || len(missing) != 1 {
		t.Errorf("missing credentials %v, %v", missing, err)
	}
	check("SetCredential", s.SetCredential(ctx, "k", []byte("sealed")))
	o := b.options()
	o.Credential = func(ctx context.Context, name string) (string, bool, error) {
		v, err := s.Credential(ctx, name)
		return string(v), err == nil, err
	}
	e := b.start(o)
	list, err := s.Agents(ctx, store.AgentFilter{Scenario: res.Scenario})
	if err != nil || len(list) != 2 {
		t.Fatalf("agents %+v, %v", list, err)
	}
	reader, err := s.AgentByGUID(ctx, "r")
	check("AgentByGUID", err)
	if _, err := e.RunNow(ctx, reader.ID); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if r := b.next(); r.Failed {
			t.Fatalf("%+v", r)
		}
	}

	first, err := s.Events(ctx, store.EventFilter{Scenario: res.Scenario, Page: store.Page{Limit: 2}})
	if err != nil || len(first.Items) != 2 || !first.Older || first.Newer {
		t.Fatalf("first page %+v, %v", first, err)
	}
	second, err := s.Events(ctx, store.EventFilter{Agent: reader.ID, Page: store.Page{Limit: 2, Before: first.Items[1].ID}})
	if err != nil || len(second.Items) != 1 || second.Older || !second.Newer {
		t.Fatalf("second page %+v, %v", second, err)
	}
	back, err := s.Events(ctx, store.EventFilter{Page: store.Page{Limit: 2, After: second.Items[0].ID}})
	if err != nil || len(back.Items) != 2 || back.Items[0].ID != first.Items[0].ID || !back.Older || back.Newer {
		t.Errorf("page back %+v, %v", back, err)
	}
	if runs, err := s.RunsOfEvent(ctx, first.Items[0].ID); err != nil || len(runs) != 1 {
		t.Errorf("runs of the event %+v, %v", runs, err)
	}
	runs, err := s.Runs(ctx, store.RunFilter{State: store.Done})
	if err != nil || len(runs.Items) != 2 {
		t.Fatalf("runs %+v, %v", runs, err)
	}
	for _, r := range runs.Items {
		_, err = s.RunDetail(ctx, r.ID)
		check("RunDetail", err)
	}
	_, err = s.Trail(ctx, first.Items[0].ID)
	check("Trail", err)
	_, err = s.Attention(ctx, time.Now())
	check("Attention", err)
	next, err := s.Upcoming(ctx, 6)
	if err != nil || len(next) != 1 {
		t.Errorf("upcoming %v, %v", next, err)
	}
	_, err = s.AgentDetail(ctx, reader.ID)
	check("AgentDetail", err)
	_, err = s.CountAgents(ctx)
	check("CountAgents", err)
	for _, state := range []store.State{store.Working, store.Failing, store.Disabled, store.Unsupported, store.New} {
		_, err = s.Agents(ctx, store.AgentFilter{State: state, Name: "ea", IDs: []int64{1}})
		check("Agents", err)
	}
	_, err = s.AgentsByName(ctx, "Read")
	check("AgentsByName", err)
	_, _, err = s.Links(ctx, res.Scenario)
	check("Links", err)
	_, err = s.Scenarios(ctx)
	check("Scenarios", err)
	_, err = s.ScenarioAgents(ctx, res.Scenario)
	check("ScenarioAgents", err)
	_, err = s.Credentials(ctx)
	check("Credentials", err)
	_, err = e.Reemit(ctx, first.Items[0].ID)
	check("Reemit", err)
	b.next()
	check("Expire", s.Expire(ctx, time.Now().Add(time.Hour), time.Now().Add(time.Hour)))
	check("CreateAdmin", s.CreateAdmin(ctx, "admin", "hash"))
	check("AddSession", s.AddSession(ctx, "one", time.Now().Add(time.Hour)))
	check("AddSession", s.AddSession(ctx, "two", time.Now().Add(time.Hour)))
	check("SetPassword", s.SetPassword(ctx, "other", "one"))
	_, err = s.Session(ctx, "one")
	check("Session", err)
	if _, err := s.Session(ctx, "two"); err == nil {
		t.Error("the other session still works")
	}
	copied := filepath.Join(t.TempDir(), store.FileName)
	check("Backup", s.Backup(ctx, copied))
	if other, err := store.Open(ctx, filepath.Dir(copied)); err != nil {
		t.Error("the backup does not open:", err)
	} else {
		_ = other.Close()
	}
	if n, err := s.SetScenarioDisabled(ctx, res.Scenario, true, true); err != nil || n != 2 {
		t.Errorf("disabled %d, %v", n, err)
	}
	check("DeleteEvent", s.DeleteEvent(ctx, second.Items[0].ID))
	check("DeleteScenario", s.DeleteScenario(ctx, res.Scenario, true))
}
