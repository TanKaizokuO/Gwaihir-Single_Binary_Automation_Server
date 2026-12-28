package engine

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/spike/agent"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/spike/fetch"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/spike/store"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/spike/value"
)

type done struct {
	run    store.Run
	result store.Result
}

func open(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// serve runs a test server on a loopback address of its own, so that it is a
// host of its own.
func serve(t *testing.T, ip string, h http.HandlerFunc) string {
	t.Helper()
	l, err := net.Listen("tcp", ip+":0")
	if err != nil {
		t.Skipf("cannot listen on %s: %v", ip, err)
	}
	s := &httptest.Server{Listener: l, Config: &http.Server{Handler: h}}
	s.Start()
	t.Cleanup(s.Close)
	return s.URL
}

func website(name, url string) store.Agent {
	return store.Agent{
		GUID: name, Name: name, Type: "Agents::WebsiteAgent", Schedule: "every_1m",
		NextRun: time.Now().Add(-time.Second), Source: "{}",
		Options: `{"expected_update_period_in_days":"2","type":"html","mode":"all","url":"` + url + `","extract":{"t":{"css":"p","value":"string(.)"}}}`,
	}
}

// running runs an engine and returns its finished runs.
func running(t *testing.T, e *Engine) <-chan done {
	t.Helper()
	finished := make(chan done, 100)
	e.Finished = func(r store.Run, res store.Result) { finished <- done{r, res} }
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan error)
	go func() { stopped <- e.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-stopped:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(30 * time.Second):
			t.Error("the engine did not stop")
		}
	})
	return finished
}

func next(t *testing.T, finished <-chan done) done {
	t.Helper()
	select {
	case d := <-finished:
		return d
	case <-time.After(20 * time.Second):
		t.Fatal("no run finished")
		return done{}
	}
}

func TestHangingServersDoNotDelayOthers(t *testing.T) {
	var mu sync.Mutex
	inside, most := map[string]int{}, map[string]int{}
	hang := func(_ http.ResponseWriter, r *http.Request) {
		mu.Lock()
		inside[r.Host]++
		most[r.Host] = max(most[r.Host], inside[r.Host])
		mu.Unlock()
		<-r.Context().Done()
		mu.Lock()
		inside[r.Host]--
		mu.Unlock()
	}
	first, second := serve(t, "127.0.0.2", hang), serve(t, "127.0.0.3", hang)
	healthy := serve(t, "127.0.0.4", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "<p>ok</p>")
	})

	var agents []store.Agent
	// More hanging agents on each host than one host may have at once, and
	// due before the healthy ones.
	for i := range 2 * (PerHost + 3) {
		url := first
		if i%2 == 1 {
			url = second
		}
		a := website("hanging "+strconv.Itoa(i), url)
		a.NextRun = time.Now().Add(-time.Minute)
		agents = append(agents, a)
	}
	const healthyCount = 4
	for i := range healthyCount {
		agents = append(agents, website("healthy "+strconv.Itoa(i), healthy))
	}
	s := open(t)
	if err := s.Import(context.Background(), agents, nil); err != nil {
		t.Fatal(err)
	}

	e := New(s, fetch.New(true), nil)
	e.Limit, e.Wait = 3*time.Second, time.Second
	began := time.Now()
	finished := running(t, e)

	// The healthy ones all finish while every hanging run is still held.
	for range healthyCount {
		d := next(t, finished)
		if d.result.Failed || len(d.result.Events) != 1 {
			t.Fatalf("expected a healthy run first, got %+v", d.result)
		}
	}
	if took := time.Since(began); took >= e.Limit {
		t.Errorf("healthy runs waited %s for the hanging ones", took)
	}
	// The hanging ones end at the time limit, with nothing saved but why.
	for range 2 * PerHost {
		d := next(t, finished)
		if !d.result.Failed || !strings.Contains(d.result.Error, "time limit") || len(d.result.Events) != 0 {
			t.Errorf("hanging run ended as %+v", d.result)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	for host, n := range most {
		if n > PerHost {
			t.Errorf("%s had %d requests at once, more than %d", host, n, PerHost)
		}
	}
}

func TestShutdownCancelsRunsAfterTheWait(t *testing.T) {
	arrived := make(chan struct{}, 1)
	url := serve(t, "127.0.0.2", func(_ http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		<-r.Context().Done()
	})
	s := open(t)
	if err := s.Import(context.Background(), []store.Agent{website("hanging", url)}, nil); err != nil {
		t.Fatal(err)
	}
	e := New(s, fetch.New(true), nil)
	e.Wait = 100 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopped := make(chan error)
	go func() { stopped <- e.Run(ctx) }()
	<-arrived
	cancel()
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the engine did not stop")
	}
	counts, err := s.Counts(context.Background())
	if err != nil || counts[store.Failed] != 1 || counts[store.Running] != 0 {
		t.Errorf("counts = %v, %v", counts, err)
	}
}

func TestScheduledCheckIsSkippedWhileOneWaits(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if err := s.Import(ctx, []store.Agent{website("a", "http://example.invalid/")}, nil); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	skipped, _, err := s.Schedule(ctx, now, Next)
	if err != nil || len(skipped) != 0 {
		t.Fatalf("first: %v %v", skipped, err)
	}
	// Three minutes of downtime later there is still one run, not three.
	skipped, earliest, err := s.Schedule(ctx, now.Add(3*time.Minute), Next)
	if err != nil || len(skipped) != 1 {
		t.Fatalf("second: %v %v", skipped, err)
	}
	if !earliest.After(now.Add(3 * time.Minute)) {
		t.Errorf("next run %s is not after the present", earliest)
	}
	counts, err := s.Counts(ctx)
	if err != nil || counts[store.Waiting] != 1 {
		t.Errorf("counts = %v, %v", counts, err)
	}
}

type panics struct{}

func (panics) Validate(*value.Map) []agent.Problem { return nil }
func (panics) Run(context.Context, agent.Input) (agent.Output, error) {
	panic("boom")
}

func TestCrashingAgentIsRecorded(t *testing.T) {
	s := open(t)
	if err := s.Import(context.Background(), []store.Agent{website("a", "http://example.invalid/")}, nil); err != nil {
		t.Fatal(err)
	}
	e := New(s, fetch.New(false), nil)
	e.Lookup = func(string) (agent.Agent, bool) { return panics{}, true }
	d := next(t, running(t, e))
	if !d.result.Failed || !strings.Contains(d.result.Error, "boom") {
		t.Errorf("result = %+v", d.result)
	}
}

func TestEventsReachReceiversAndFailedReceivesAreRetried(t *testing.T) {
	ctx := context.Background()
	page := serve(t, "127.0.0.2", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusOK)
			return
		}
		_, _ = io.WriteString(w, "<p>ok</p>")
	})
	send := func(name, url string) store.Agent {
		return store.Agent{GUID: name, Name: name, Type: "Agents::PostAgent", Schedule: "never", Source: "{}",
			Options: `{"post_url":"` + url + `","expected_receive_period_in_days":"1","content_type":"json"}`}
	}
	s := open(t)
	// Nothing listens on the port of the second receiver.
	agents := []store.Agent{website("read", page), send("good", page), send("bad", "http://127.0.0.2:1/")}
	if err := s.Import(ctx, agents, []store.Link{{Source: 0, Receiver: 1}, {Source: 0, Receiver: 2}}); err != nil {
		t.Fatal(err)
	}
	finished := running(t, New(s, fetch.New(true), nil))
	var retry time.Time
	for range 3 {
		d := next(t, finished)
		if d.result.Failed {
			retry = d.result.Retry
			if d.run.Trigger != store.Receive {
				t.Errorf("the failed run is a %s", d.run.Trigger)
			}
		}
	}
	if d := time.Until(retry); d < 20*time.Second || d > 30*time.Second {
		t.Errorf("retry in %s, want about 30s", d)
	}
	waiting, err := s.NextRetry(ctx, time.Now())
	if err != nil || !waiting.Equal(retry) {
		t.Errorf("queued retry at %s (%v), want %s", waiting, err, retry)
	}
}

func TestRunsLeftRunningAreFailedOnStart(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if err := s.Import(ctx, []store.Agent{website("a", "http://example.invalid/")}, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Schedule(ctx, time.Now(), Next); err != nil {
		t.Fatal(err)
	}
	ready, err := s.Ready(ctx, time.Now())
	if err != nil || len(ready) != 1 {
		t.Fatal(ready, err)
	}
	if err := s.Start(ctx, ready[0].ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := s.Recover(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	counts, err := s.Counts(ctx)
	if err != nil || counts[store.Failed] != 1 || counts[store.Running] != 0 {
		t.Errorf("counts = %v, %v", counts, err)
	}
}
