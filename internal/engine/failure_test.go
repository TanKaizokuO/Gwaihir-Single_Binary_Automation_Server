package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/fetch"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/store"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

// clock is a wall clock that tests move. It stands still by itself.
type clock struct {
	mu sync.Mutex
	at time.Time
}

func newClock() *clock { return &clock{at: time.Date(2026, 3, 2, 10, 0, 30, 0, time.UTC)} }

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *clock) move(e *Engine, d time.Duration) {
	c.mu.Lock()
	c.at = c.at.Add(d)
	c.mu.Unlock()
	e.Wake()
}

func (b *bench) scheduled(kind, schedule string) int64 {
	b.Helper()
	id, err := b.s.CreateAgent(context.Background(), store.Agent{Name: kind, Type: kind, Schedule: schedule}, store.Relations{})
	if err != nil {
		b.Fatal(err)
	}
	return id
}

// planned waits until an agent has a next run, and returns it.
func (b *bench) planned(id int64) time.Time {
	b.Helper()
	for range 2000 {
		a, err := b.s.Agent(context.Background(), id)
		if err != nil {
			b.Fatal(err)
		}
		if !a.NextRun.IsZero() {
			return a.NextRun
		}
		time.Sleep(5 * time.Millisecond)
	}
	b.Fatal("the agent gets no next run")
	return time.Time{}
}

func (b *bench) runs(id int64) []store.Run {
	b.Helper()
	list, err := b.s.Runs(context.Background(), store.RunFilter{Agent: id})
	if err != nil {
		b.Fatal(err)
	}
	return list.Items
}

func ok(context.Context, agent.Input) (agent.Output, error) { return agent.Output{}, nil }

func TestAutomaticRetriesFireInOrderAndThenTheAgentMovesOn(t *testing.T) {
	ctx := context.Background()
	b := setup(t)
	c := newClock()
	var tries atomic.Int64
	b.types["Read"] = func(context.Context, agent.Input) (agent.Output, error) {
		return agent.Output{Events: []agent.NewEvent{event("x")}}, nil
	}
	b.types["Bad"] = func(_ context.Context, in agent.Input) (agent.Output, error) {
		tries.Add(1)
		return agent.Output{}, fmt.Errorf("no to %d", len(in.Events))
	}
	read := b.add("Read", "{}")
	bad := b.add("Bad", "{}", read)
	o := b.options()
	o.Now = c.now
	e := b.start(o)
	emit := func() {
		if _, err := e.RunNow(ctx, read); err != nil {
			t.Fatal(err)
		}
		if r := b.next(); r.Run.AgentID != read {
			t.Fatalf("finished %+v", r)
		}
	}
	emit()
	r := b.next()
	first := r.Run.EventIDs
	// A later event waits behind the one that failed.
	emit()
	for i, delay := range []time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute} {
		if !r.Failed || r.Run.Attempt != i || !r.Retry.Equal(c.now().Add(delay)) {
			t.Fatalf("try %d: %+v at %v", i, r, c.now())
		}
		c.move(e, delay-time.Second)
		time.Sleep(20 * time.Millisecond)
		if n := tries.Load(); n != int64(i+1) {
			t.Fatalf("%d tries a second before number %d is due", n, i+2)
		}
		c.move(e, time.Second)
		if r = b.next(); len(r.Run.EventIDs) != 1 || r.Run.EventIDs[0] != first[0] {
			t.Fatalf("try %d took the events %v, want %v", i+2, r.Run.EventIDs, first)
		}
	}
	if !r.Failed || !r.Retry.IsZero() {
		t.Errorf("the last try: %+v", r)
	}
	if r = b.next(); r.Run.EventIDs[0] <= first[0] || r.Run.Attempt != 0 {
		t.Errorf("after giving up: %+v", r)
	}
	// The run that was given up keeps its events for the Retry button.
	// Above it are the later event's run and that one's waiting retry.
	list := b.runs(bad)
	if x := list[2]; x.State != store.Failed || x.Attempt != 3 || len(x.EventIDs) != 1 {
		t.Errorf("the run given up: %+v", x)
	}
}

func TestRetryAfterIsHonoured(t *testing.T) {
	ctx := context.Background()
	b := setup(t)
	c := newClock()
	b.types["Read"] = func(context.Context, agent.Input) (agent.Output, error) {
		return agent.Output{Events: []agent.NewEvent{event("x")}}, nil
	}
	ask := func(ctx context.Context, in agent.Input) (agent.Output, error) {
		res, err := in.Env.Fetch(ctx, fetch.Request{URL: "http://example.invalid/"})
		if err == nil && res.Status != 200 {
			err = fmt.Errorf("status %d", res.Status)
		}
		return agent.Output{}, err
	}
	b.types["Check"], b.types["Take"] = ask, ask
	o := b.options()
	o.Now = c.now
	o.Fetch = func(context.Context, fetch.Request) (*fetch.Response, error) {
		return &fetch.Response{Status: 429, RetryAfter: 25 * time.Minute}, nil
	}
	check := b.scheduled("Check", "every_10m")
	read := b.add("Read", "{}")
	b.add("Take", "{}", read)
	e := b.start(o)
	b.planned(check)
	c.move(e, 10*time.Minute) // 10:10:30
	if r := b.next(); r.Run.AgentID != check || !r.Failed || r.Status != 429 {
		t.Fatalf("%+v", r)
	}
	if at, want := b.planned(check), time.Date(2026, 3, 2, 10, 40, 0, 0, time.UTC); !at.Equal(want) {
		t.Errorf("next check at %v, want %v", at.UTC(), want)
	}
	if _, err := e.RunNow(ctx, read); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if r := b.next(); r.Run.AgentID != read && !r.Retry.Equal(c.now().Add(25*time.Minute)) {
			t.Errorf("a receive is tried again at %v", r.Retry)
		}
	}
}

func TestAfterALongSleepAMissedCheckRunsOnce(t *testing.T) {
	b := setup(t)
	c := newClock()
	b.types["A"], b.types["B"] = ok, ok
	often, daily := b.scheduled("A", "every_1m"), b.scheduled("B", "every_1d")
	o := b.options()
	o.Now = c.now
	e := b.start(o)
	b.planned(often)
	c.move(e, 5*24*time.Hour)
	got := map[int64]int{b.next().Run.AgentID: 1}
	got[b.next().Run.AgentID]++
	e.Wake()
	time.Sleep(50 * time.Millisecond)
	if len(b.finished) != 0 || got[often] != 1 || got[daily] != 1 {
		t.Errorf("runs after five days asleep: %v and %d more", got, len(b.finished))
	}
	if at := b.planned(often); at.Sub(c.now()) > time.Minute || !at.After(c.now()) {
		t.Errorf("next check at %v, now %v", at, c.now())
	}
}

func TestClockSetBackWhileRunning(t *testing.T) {
	b := setup(t)
	c := newClock()
	b.types["A"] = ok
	id := b.scheduled("A", "every_1m")
	o := b.options()
	o.Now = c.now
	e := b.start(o)
	b.planned(id)
	c.move(e, time.Minute)
	b.next()
	c.move(e, -48*time.Hour)
	for range 2000 {
		if at := b.planned(id); at.Before(c.now().Add(2 * time.Minute)) {
			c.move(e, time.Minute)
			b.next()
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Error("the agent still waits for the old time")
}

// A laptop with an empty clock battery may start years ahead and be put right
// before the next start.
func TestClockSetBackBetweenTwoStarts(t *testing.T) {
	b := setup(t)
	c := newClock()
	b.types["A"] = ok
	id := b.scheduled("A", "every_1h")
	o := b.options()
	o.Now = c.now
	start := func() (*Engine, func()) {
		e := New(b.s, o)
		ctx, cancel := context.WithCancel(context.Background())
		stopped := make(chan error, 1)
		go func() { stopped <- e.Run(ctx) }()
		return e, func() {
			cancel()
			if err := <-stopped; err != nil {
				t.Error(err)
			}
		}
	}
	right := c.now()
	c.at = right.AddDate(6, 0, 0)
	e, stop := start()
	b.planned(id)
	c.move(e, time.Hour)
	b.next()
	stop()

	c.at = right
	e, stop = start()
	defer stop()
	for range 1000 {
		if at := b.planned(id); at.Before(right.Add(2 * time.Hour)) {
			c.move(e, time.Hour)
			b.next()
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Errorf("the next check is at %v, and it is %v", b.planned(id), right)
}

func TestAllWorkersBusy(t *testing.T) {
	ctx := context.Background()
	b := setup(t)
	free, arrived := make(chan struct{}), make(chan struct{}, Workers+2)
	b.types["Hang"] = func(context.Context, agent.Input) (agent.Output, error) {
		arrived <- struct{}{}
		<-free
		return agent.Output{}, nil
	}
	var extra atomic.Bool
	b.types["Extra"] = func(context.Context, agent.Input) (agent.Output, error) {
		extra.Store(true)
		return agent.Output{}, nil
	}
	e := b.start(b.options())
	run := func(id int64) {
		if _, err := e.RunNow(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	for range Workers {
		run(b.add("Hang", "{}"))
	}
	for range Workers {
		<-arrived
	}
	last := b.add("Extra", "{}")
	run(last)
	time.Sleep(50 * time.Millisecond)
	if n := e.Health().Running; n != Workers || extra.Load() {
		t.Errorf("%d runs at once, the extra one started: %v", n, extra.Load())
	}
	// Requests to agents and dry runs do not wait for the workers.
	if _, err := e.Web(ctx, last, &agent.WebRequest{Method: "GET"}); err != nil || !extra.Swap(false) {
		t.Errorf("a web request: %v", err)
	}
	if r, err := e.DryRun(ctx, DryRequest{Agent: last}); err != nil || r.Error != "" || !extra.Swap(false) {
		t.Errorf("a dry run: %+v, %v", r, err)
	}
	free <- struct{}{} // one place is enough
	ended := map[int64]bool{b.next().Run.AgentID: true, b.next().Run.AgentID: true}
	if !ended[last] {
		t.Error("the waiting run did not take the free place")
	}
	close(free)
	for range Workers - 1 {
		b.next()
	}
}

// writer is the database connection that writes, to give it a size limit in
// place of a full disk.
func writer(s *store.Store) *sql.DB {
	f := reflect.ValueOf(s).Elem().FieldByName("write")
	return *(**sql.DB)(unsafe.Pointer(f.UnsafeAddr()))
}

func TestFullDiskHoldsRunsAndLosesNothing(t *testing.T) {
	ctx := context.Background()
	old := pause
	pause = 50 * time.Millisecond
	t.Cleanup(func() { pause = old })
	b := setup(t)
	db := writer(b.s)
	var ran atomic.Int64
	b.types["Read"] = func(context.Context, agent.Input) (agent.Output, error) {
		ran.Add(1)
		var pages int
		if err := db.QueryRow(`PRAGMA page_count`).Scan(&pages); err != nil {
			return agent.Output{}, err
		}
		if _, err := db.Exec(fmt.Sprintf(`PRAGMA max_page_count = %d`, pages)); err != nil {
			return agent.Output{}, err
		}
		return agent.Output{Events: []agent.NewEvent{event(strings.Repeat("x", 200_000))}}, nil
	}
	id := b.add("Read", "{}")
	e := b.start(b.options())
	if _, err := e.RunNow(ctx, id); err != nil {
		t.Fatal(err)
	}
	for i := 0; !strings.Contains(e.Health().Problem, "disk is full"); i++ {
		if i > 2000 {
			t.Fatalf("problem = %q", e.Health().Problem)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := db.Exec(`PRAGMA max_page_count = 1000000`); err != nil {
		t.Fatal(err)
	}
	if r := b.next(); r.Failed || len(r.Events) != 1 {
		t.Errorf("result %+v", r)
	}
	if n, err := b.s.CountEvents(ctx, id); err != nil || n != 1 || ran.Load() != 1 {
		t.Errorf("%d events after %d runs, %v", n, ran.Load(), err)
	}
	if h := e.Health(); h.Problem != "" {
		t.Errorf("still %q", h.Problem)
	}
}

// What a stranger can see must not depend on whether the agent exists.
func TestWrongSecretLooksTheSameWhateverTheAgentDoes(t *testing.T) {
	ctx := context.Background()
	b := setup(t)
	const secretText = "sample-secret-0123456789"
	inside, free := make(chan struct{}), make(chan struct{})
	b.types["Busy"] = func(context.Context, agent.Input) (agent.Output, error) {
		close(inside)
		<-free
		return agent.Output{}, nil
	}
	busy := b.add("Busy", `{"secret":"`+secretText+`"}`)
	broken := b.add("Agents::WebhookAgent", `{"secret":"`+secretText+`","expected_receive_period_in_days":"1","response":"{% credential gone %}"}`)
	lost := b.add("Agents::WebhookAgent", `{"secret":"{% credential gone %}","expected_receive_period_in_days":"1"}`)
	feed := b.add("Agents::DataOutputAgent", `{"secrets":["`+secretText+`"],"expected_receive_period_in_days":"1","template":{"title":"{% credential gone %}","item":{}}}`)
	e := New(b.s, b.options())
	ask := func(id int64, secret string) (*agent.WebResponse, error) {
		return e.Web(ctx, id, &agent.WebRequest{Method: "POST", Secret: secret, Format: "json", Header: http.Header{}, Body: []byte(`{}`)})
	}
	ended := make(chan error)
	go func() { _, err := ask(busy, secretText); ended <- err }()
	<-inside
	want, err := ask(999, "wrong")
	if err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	for what, id := range map[string]int64{"busy": busy, "broken": broken, "lost secret": lost, "feed": feed} {
		for _, guess := range []string{"wrong", "", "{% credential gone %}"} {
			if got, err := ask(id, guess); err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("%s with %q: %+v, %v", what, guess, got, err)
			}
		}
		if n := len(b.runs(id)); n != 0 {
			t.Errorf("%s: a guess left %d runs behind", what, n)
		}
	}
	if d := time.Since(began); d > 10*time.Second {
		t.Errorf("the guesses waited %s", d)
	}
	close(free)
	if err := <-ended; err != nil {
		t.Error(err)
	}
	if _, err := ask(broken, secretText); err == nil || !strings.Contains(err.Error(), "gone") {
		t.Errorf("with the right secret: %v", err)
	}
}

func TestCredentialsAreHiddenInEveryForm(t *testing.T) {
	ctx := context.Background()
	b := setup(t)
	secrets := map[string]string{"short": "sample-secret", "long": "sample-secret-and-more", "odd": `sample "se&cret" \ <x>`}
	b.types["Tell"] = func(_ context.Context, in agent.Input) (agent.Output, error) {
		for name := range secrets {
			in.Env.Scope.Credential(name)
		}
		in.Env.Log(agent.Info, secrets["long"]+" "+value.Dump(secrets["odd"]))
		in.Env.Log(agent.Info, "&lt; sample &#34;se&amp;cret&#34; \\ &lt;x&gt;")
		return agent.Output{}, errors.New(secrets["long"] + " " + secrets["odd"])
	}
	id := b.add("Tell", "{}")
	o := b.options()
	o.Credential = func(_ context.Context, name string) (string, bool, error) {
		v, ok := secrets[name]
		return v, ok, nil
	}
	e := b.start(o)
	for range 10 { // the order of a map differs from run to run
		run, err := e.RunNow(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		b.next()
		d, err := b.s.RunDetail(ctx, run)
		if err != nil {
			t.Fatal(err)
		}
		text := d.Error
		for _, l := range d.Logs {
			text += "\n" + l.Message
		}
		for _, part := range []string{"sample", "more", "cret"} {
			if strings.Contains(text, part) {
				t.Fatalf("%q is in %s", part, text)
			}
		}
	}
}

func TestDryRunHidesBasicAuthAndHeaders(t *testing.T) {
	b := setup(t)
	o := b.options()
	o.Credential = func(context.Context, string) (string, bool, error) { return "sample-secret", true, nil }
	r, err := New(b.s, o).DryRun(context.Background(), DryRequest{Type: "PostAgent", Name: "p", Event: `{"a":1}`,
		Options: `{"post_url":"http://example.invalid/?k={% credential c %}","expected_receive_period_in_days":"1","content_type":"json",
			"basic_auth":"me:{% credential c %}","headers":{"X-Key":"{% credential c %}"},"payload":{"k":"{% credential c %}"}}`})
	if err != nil || r.Error != "" || len(r.Calls) != 1 {
		t.Fatalf("%+v, %v", r, err)
	}
	c := r.Calls[0]
	if text := fmt.Sprint(c); strings.Contains(text, "sample-secret") || c.Header.Get("Authorization") != "Basic [hidden]" {
		t.Errorf("shown: %s", text)
	}
}

func TestOutputThatCouldNotBeReadAgainIsRefused(t *testing.T) {
	ctx := context.Background()
	b := setup(t)
	deep := func(n int) *value.Map {
		v, err := value.Decode([]byte(strings.Repeat("[", n-1) + strings.Repeat("]", n-1)))
		if err != nil {
			t.Fatal(err)
		}
		return value.NewMap("d", v)
	}
	b.types["Edge"] = func(context.Context, agent.Input) (agent.Output, error) {
		return agent.Output{Events: []agent.NewEvent{{Payload: deep(maxNesting)}}}, nil
	}
	b.types["Event"] = func(context.Context, agent.Input) (agent.Output, error) {
		return agent.Output{Events: []agent.NewEvent{{Payload: deep(maxNesting + 1)}}}, nil
	}
	b.types["Memory"] = func(context.Context, agent.Input) (agent.Output, error) {
		return agent.Output{Memory: json.RawMessage(value.Dump(deep(maxNesting + 1)))}, nil
	}
	b.types["Take"] = func(_ context.Context, in agent.Input) (agent.Output, error) {
		if len(in.Events) != 1 {
			return agent.Output{}, errors.New("no event")
		}
		return agent.Output{}, nil
	}
	edge := b.add("Edge", "{}")
	b.add("Take", "{}", edge)
	e := b.start(b.options())
	for _, kind := range []string{"Event", "Memory"} {
		id := b.add(kind, "{}")
		for range 2 {
			if _, err := e.RunNow(ctx, id); err != nil {
				t.Fatal(err)
			}
			if r := b.next(); !r.Failed || !strings.Contains(r.Error, "inside each other") {
				t.Errorf("%s: %+v", kind, r.Error)
			}
		}
	}
	if _, err := e.RunNow(ctx, edge); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if r := b.next(); r.Failed {
			t.Errorf("at the limit: %s", r.Error)
		}
	}
}

// A template that loops without output is stopped by the limit of the run.
func TestSilentEndlessTemplateEndsWithTheRun(t *testing.T) {
	b := setup(t)
	o := b.options()
	o.RunLimit = 300 * time.Millisecond
	e := New(b.s, o)
	for name, template := range map[string]string{
		"loop":   `{% for a in (1..1000000) %}{% for b in (1..1000000) %}{% endfor %}{% endfor %}`,
		"assign": `{% for a in (1..1000000) %}{% for b in (1..1000000) %}{% assign c = a %}{% endfor %}{% endfor %}`,
	} {
		began := time.Now()
		r, err := e.DryRun(context.Background(), DryRequest{Type: "EventFormattingAgent", Name: "f", Event: `{"a":1}`,
			Options: `{"mode":"clean","instructions":{"m":"` + template + `"}}`})
		if err != nil || !strings.Contains(r.Error, "time limit") && !strings.Contains(r.Error, "deadline") {
			t.Errorf("%s: %q, %v", name, r.Error, err)
		}
		if d := time.Since(began); d > 5*time.Second {
			t.Errorf("%s: it took %s", name, d)
		}
	}
}
