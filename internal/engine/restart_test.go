package engine

import (
	"bufio"
	"context"
	"io"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/store"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

const killedFolder = "GWAIHIR_TEST_KILLED_FOLDER"

func texts(events []agent.Event) (out []string) {
	for _, ev := range events {
		out = append(out, value.ToS(ev.Payload.Get("text")))
	}
	return out
}

// emitter makes one event a run, with the texts in turn.
func emitter(list ...string) fake {
	return func(context.Context, agent.Input) (agent.Output, error) {
		next := list[0]
		list = list[1:]
		return agent.Output{Events: []agent.NewEvent{event(next)}}, nil
	}
}

// serveUntilKilled is the server that TestAKilledServer... kills. The receiver
// handles "one", hangs on "two" while "three" arrives, and then says so.
func serveUntilKilled(t *testing.T, dir string) {
	ctx := context.Background()
	s, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	b := &bench{t, s, map[string]fake{}, make(chan store.Result, 200)}
	hanging := make(chan struct{})
	b.types["Read"] = emitter("one", "two", "three")
	b.types["Take"] = func(_ context.Context, in agent.Input) (agent.Output, error) {
		if texts(in.Events)[0] == "two" {
			close(hanging)
			select {}
		}
		return agent.Output{}, nil
	}
	read := b.add("Read", "{}")
	b.add("Take", "{}", read)
	e := b.start(b.options())
	emit := func() {
		if _, err := e.RunNow(ctx, read); err != nil {
			t.Fatal(err)
		}
		for b.next().Run.AgentID != read {
		}
	}
	emit()
	b.next() // "one" is handled
	emit()
	<-hanging
	emit()
	_, _ = os.Stdout.WriteString("kill me\n")
	select {}
}

// An unclean stop, done for real: another process runs the engine and is
// killed in the middle of a run.
func TestAKilledServerLosesNoEventAndRepeatsOnlyTheUnfinishedOne(t *testing.T) {
	if dir := os.Getenv(killedFolder); dir != "" {
		serveUntilKilled(t, dir)
		return
	}
	ctx := context.Background()
	dir := t.TempDir()
	child := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.timeout=60s")
	child.Env = append(os.Environ(), killedFolder+"="+dir)
	out, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	child.Stderr = os.Stderr
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = child.Process.Kill() }()
	lines := bufio.NewScanner(out)
	ready := false
	for !ready && lines.Scan() {
		ready = lines.Text() == "kill me"
	}
	if !ready {
		t.Fatalf("the server ended by itself: %v", child.Wait())
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, out)
	_ = child.Wait()

	s, err := store.Open(ctx, dir) // the lock went with the process
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	b := &bench{t, s, map[string]fake{}, make(chan store.Result, 200)}
	var got []string
	b.types["Read"] = emitter()
	b.types["Take"] = func(_ context.Context, in agent.Input) (agent.Output, error) {
		got = append(got, texts(in.Events)...)
		return agent.Output{}, nil
	}
	c := newClock()
	c.set(time.Now())
	e := b.idle(c)
	if err := e.prepare(ctx); err != nil {
		t.Fatal(err)
	}
	failed, err := s.Runs(ctx, store.RunFilter{State: store.Failed})
	if err != nil || len(failed.Items) != 1 || failed.Items[0].Error != stopped || !failed.Items[0].RetryAt.Equal(c.now().Add(retryAfter[0])) {
		t.Fatalf("the run cut off: %+v, %v", failed.Items, err)
	}
	// "three" stays behind "two", which is not tried before its time.
	if n := b.step(e); n != 0 {
		t.Fatalf("%d runs before the retry is due: %v", n, got)
	}
	c.set(c.now().Add(retryAfter[0]))
	for b.step(e) > 0 {
	}
	if want := []string{"two", "three"}; !slices.Equal(got, want) {
		t.Errorf("after the restart it received %v, want %v", got, want)
	}
}

// An event that brings the server down every time is given up after the
// promised tries, and what follows it gets through.
func TestAReceiveThatIsCutOffEveryTimeIsGivenUp(t *testing.T) {
	ctx := context.Background()
	b := setup(t)
	s := b.s
	read := b.add("Read", "{}")
	take := b.add("Take", "{}", read)
	now := march(2, 10, 0, 0)
	emit := func(text string) int64 {
		t.Helper()
		_, made, err := s.Finish(ctx, store.Result{Run: store.Run{AgentID: read, Trigger: store.Web, Started: now}, Finished: now,
			Events: []store.NewEvent{{Payload: `{"text":"` + text + `"}`}}})
		if err != nil {
			t.Fatal(err)
		}
		return made[0]
	}
	all := func(store.Agent) int { return 1 }
	first := emit("poison")
	var second int64
	for attempt := 0; attempt <= len(retryAfter); attempt++ {
		ready, err := s.Ready(ctx, now, 10)
		if err != nil || len(ready) != 1 {
			t.Fatalf("attempt %d: ready %+v, %v", attempt, ready, err)
		}
		job, err := s.Begin(ctx, ready[0].ID, now, all)
		if err != nil || job.Run.Attempt != attempt || !slices.Equal(job.Run.EventIDs, []int64{first}) {
			t.Fatalf("attempt %d: %+v, %v", attempt, job.Run, err)
		}
		if attempt == 0 {
			second = emit("next")
		}
		// The server dies here.
		if n, err := s.Recover(ctx, now, retryAfter); err != nil || n != 1 {
			t.Fatal(n, err)
		}
		now = now.Add(time.Hour)
	}
	ready, err := s.Ready(ctx, now, 10)
	if err != nil || len(ready) != 1 || ready[0].AgentID != take {
		t.Fatalf("after giving up: %+v, %v", ready, err)
	}
	job, err := s.Begin(ctx, ready[0].ID, now, all)
	if err != nil || job.Run.Attempt != 0 || !slices.Equal(job.Run.EventIDs, []int64{second}) {
		t.Errorf("the next run: %+v, %v", job.Run, err)
	}
}

// running is an engine that runs until stop is called, which returns when it
// has shut down.
func (b *bench) running(o Options) (e *Engine, cancel context.CancelFunc, stop func()) {
	e = New(b.s, o)
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- e.Run(ctx) }()
	return e, cancel, func() {
		b.Helper()
		cancel()
		if err := <-ended; err != nil {
			b.Error(err)
		}
	}
}

func (e *Engine) isClosing() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.closing
}

func TestACleanStopFinishesWhatRunsAndStartsNothing(t *testing.T) {
	ctx := context.Background()
	b := setup(t)
	arrived, free := make(chan struct{}), make(chan struct{})
	b.types["Slow"] = func(ctx context.Context, _ agent.Input) (agent.Output, error) {
		close(arrived)
		select {
		case <-free:
			return agent.Output{Events: []agent.NewEvent{event("x")}}, nil
		case <-ctx.Done():
			return agent.Output{}, ctx.Err()
		}
	}
	later := 0
	b.types["Later"] = func(context.Context, agent.Input) (agent.Output, error) {
		later++
		return agent.Output{}, nil
	}
	slow, other := b.add("Slow", "{}"), b.add("Later", "{}")
	e, cancel, stop := b.running(b.options())
	if _, err := e.RunNow(ctx, slow); err != nil {
		t.Fatal(err)
	}
	<-arrived
	cancel()
	for !e.isClosing() {
		runtime.Gosched()
	}
	if _, err := e.RunNow(ctx, other); err != nil {
		t.Fatal(err)
	}
	close(free)
	stop()
	if runs := b.runs(slow); len(runs) != 1 || runs[0].State != store.Done || runs[0].EventsMade != 1 {
		t.Errorf("the run that was going: %+v", runs)
	}
	if runs := b.runs(other); len(runs) != 1 || runs[0].State != store.Waiting || later != 0 {
		t.Fatalf("queued while stopping: %+v, ran %d times", runs, later)
	}
	// The next start does it.
	c := newClock()
	c.set(time.Now())
	next := b.idle(c)
	if n := b.step(next); n != 1 || later != 1 {
		t.Errorf("%d runs after the restart, ran %d times", n, later)
	}
}

func TestAReceiveCutOffByAStopIsDoneAtTheNextStartAsTheSameTry(t *testing.T) {
	ctx := context.Background()
	b := setup(t)
	arrived := make(chan struct{})
	b.types["Read"] = emitter("x")
	b.types["Take"] = func(ctx context.Context, _ agent.Input) (agent.Output, error) {
		close(arrived)
		<-ctx.Done()
		return agent.Output{}, ctx.Err()
	}
	read := b.add("Read", "{}")
	take := b.add("Take", "{}", read)
	o := b.options()
	o.ShutdownWait = time.Millisecond
	e, _, stop := b.running(o)
	if _, err := e.RunNow(ctx, read); err != nil {
		t.Fatal(err)
	}
	<-arrived
	stop()

	var got []string
	b.types["Take"] = func(_ context.Context, in agent.Input) (agent.Output, error) {
		got = append(got, texts(in.Events)...)
		return agent.Output{}, nil
	}
	c := newClock()
	c.set(time.Now())
	next := b.idle(c)
	if err := next.prepare(ctx); err != nil {
		t.Fatal(err)
	}
	for b.step(next) > 0 {
	}
	runs := b.runs(take)
	if !slices.Equal(got, []string{"x"}) || len(runs) != 2 || runs[0].State != store.Done || runs[0].Attempt != 0 || runs[1].State != store.Failed {
		t.Errorf("received %v in runs %+v", got, runs)
	}
}
