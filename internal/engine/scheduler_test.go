package engine

import (
	"context"
	"testing"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/store"
)

// idle is an engine that is not running, on a clock that stands still. A test
// drives it pass by pass, so that "nothing started" needs no waiting.
func (b *bench) idle(c *clock) *Engine {
	o := b.options()
	o.Now = c.now
	return New(b.s, o)
}

// turn does one pass of the scheduler and returns how many runs it started and
// the channel on which each of them reports its end.
func (b *bench) turn(e *Engine) (int, chan struct{}) {
	b.Helper()
	ctx := context.Background()
	done := make(chan struct{}, Workers)
	started, _ := e.pass(ctx, ctx, ctx, e.now(), Workers, done)
	if problem := e.Health().Problem; problem != "" {
		b.Fatal(problem)
	}
	return started, done
}

// step is a pass whose runs have ended when it returns.
func (b *bench) step(e *Engine) int {
	b.Helper()
	started, done := b.turn(e)
	for range started {
		<-done
	}
	return started
}

func (b *bench) agent(id int64) store.Agent {
	b.Helper()
	a, err := b.s.Agent(context.Background(), id)
	if err != nil {
		b.Fatal(err)
	}
	return a
}

func (c *clock) set(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = at
}

func march(day, hour, minute, second int) time.Time {
	return time.Date(2026, 3, day, hour, minute, second, 0, time.UTC)
}

func TestACheckStartsWhenItIsDueAndNotBefore(t *testing.T) {
	b := setup(t)
	c := newClock() // 2 March, 10:00:30
	b.types["A"] = ok
	id := b.scheduled("A", "every_1h")
	e := b.idle(c)
	for _, at := range []time.Time{c.now(), march(2, 10, 59, 59)} {
		c.set(at)
		if n := b.step(e); n != 0 {
			t.Fatalf("%d runs at %s", n, at)
		}
	}
	if next := b.agent(id).NextRun; !next.Equal(march(2, 11, 0, 0)) {
		t.Fatalf("next check at %v", next.UTC())
	}
	c.set(march(2, 11, 0, 0))
	if n := b.step(e); n != 1 {
		t.Fatalf("%d runs when due", n)
	}
	if n := b.step(e); n != 0 {
		t.Errorf("%d more runs at the same moment", n)
	}
	runs := b.runs(id)
	if len(runs) != 1 || !runs[0].Planned.Equal(march(2, 11, 0, 0)) || runs[0].State != store.Done {
		t.Errorf("runs %+v", runs)
	}
	if next := b.agent(id).NextRun; !next.Equal(march(2, 12, 0, 0)) {
		t.Errorf("then at %v", next.UTC())
	}
}

func TestARunThatIsStillGoingIsNotStartedAgain(t *testing.T) {
	b := setup(t)
	c := newClock()
	arrived, free := make(chan struct{}, 8), make(chan struct{})
	b.types["Slow"] = func(context.Context, agent.Input) (agent.Output, error) {
		arrived <- struct{}{}
		<-free
		return agent.Output{}, nil
	}
	id := b.scheduled("Slow", "every_1h")
	e := b.idle(c)
	b.step(e)
	c.set(march(2, 11, 0, 0))
	started, done := b.turn(e)
	if started != 1 {
		t.Fatalf("%d runs", started)
	}
	<-arrived
	for _, at := range []time.Time{march(2, 12, 0, 0), march(2, 13, 0, 0)} {
		c.set(at)
		if n := b.step(e); n != 0 {
			t.Fatalf("%d runs on top of the one that is going", n)
		}
	}
	runs := b.runs(id)
	if len(runs) != 1 || runs[0].State != store.Running || runs[0].Skipped != 2 {
		t.Fatalf("runs %+v", runs)
	}
	close(free)
	<-done
	detail, err := b.s.RunDetail(context.Background(), runs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.Logs) != 1 || detail.Logs[0].Level != "warn" {
		t.Errorf("the skip is noted as %+v, want one warning", detail.Logs)
	}
	// The skipped ones are not made up for; the next one is on time.
	if n := b.step(e); n != 0 {
		t.Errorf("%d runs to catch up", n)
	}
	c.set(march(2, 14, 0, 0))
	if n := b.step(e); n != 1 {
		t.Errorf("%d runs at the next time", n)
	}
}

func TestOneAgentNeverChecksAndReceivesAtOnce(t *testing.T) {
	ctx := context.Background()
	b := setup(t)
	c := newClock()
	arrived, free := make(chan agent.Trigger, 8), make(chan struct{})
	b.types["Read"] = func(context.Context, agent.Input) (agent.Output, error) {
		return agent.Output{Events: []agent.NewEvent{event("x")}}, nil
	}
	b.types["Both"] = func(_ context.Context, in agent.Input) (agent.Output, error) {
		arrived <- in.Trigger
		if in.Trigger == agent.Check {
			<-free
		}
		return agent.Output{}, nil
	}
	read := b.add("Read", "{}")
	both := b.add("Both", "{}", read)
	e := b.idle(c)
	if _, err := e.RunNow(ctx, both); err != nil {
		t.Fatal(err)
	}
	started, done := b.turn(e)
	if started != 1 || <-arrived != agent.Check {
		t.Fatalf("started %d", started)
	}
	if _, err := e.RunNow(ctx, read); err != nil {
		t.Fatal(err)
	}
	if n := b.step(e); n != 1 { // the reader, which makes work for the other
		t.Fatalf("%d runs", n)
	}
	if n := b.step(e); n != 0 {
		t.Fatalf("%d runs of an agent that is busy", n)
	}
	close(free)
	<-done
	if n := b.step(e); n != 1 || <-arrived != agent.Receive {
		t.Errorf("the waiting receive did not follow: %d", n)
	}
}

func TestADisabledAgentDoesNotRunAndDoesNotCatchUp(t *testing.T) {
	ctx := context.Background()
	b := setup(t)
	c := newClock()
	b.types["A"] = ok
	id := b.scheduled("A", "every_1h")
	e := b.idle(c)
	b.step(e)
	// A check that is waiting when the agent is turned off goes away.
	if _, err := e.RunNow(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := b.s.SetDisabled(ctx, []int64{id}, true, false); err != nil {
		t.Fatal(err)
	}
	c.set(march(5, 10, 20, 0))
	if n := b.step(e); n != 0 {
		t.Fatalf("%d runs of a disabled agent", n)
	}
	if runs := b.runs(id); len(runs) != 0 || !b.agent(id).NextRun.IsZero() {
		t.Fatalf("runs %+v, next %v", runs, b.agent(id).NextRun)
	}
	if err := b.s.SetDisabled(ctx, []int64{id}, false, false); err != nil {
		t.Fatal(err)
	}
	if n := b.step(e); n != 0 {
		t.Errorf("%d runs for the days it was off", n)
	}
	if next := b.agent(id).NextRun; !next.Equal(march(5, 11, 0, 0)) {
		t.Errorf("next check at %v", next.UTC())
	}
}

func TestEventsForADisabledReceiverWaitOrAreDropped(t *testing.T) {
	ctx := context.Background()
	for _, drop := range []bool{false, true} {
		b := setup(t)
		c := newClock()
		received := make(chan int, 8)
		b.types["Read"] = func(context.Context, agent.Input) (agent.Output, error) {
			return agent.Output{Events: []agent.NewEvent{event("x")}}, nil
		}
		b.types["Take"] = func(_ context.Context, in agent.Input) (agent.Output, error) {
			received <- len(in.Events)
			return agent.Output{}, nil
		}
		read := b.add("Read", "{}")
		take := b.add("Take", "{}", read)
		e := b.idle(c)
		if _, err := e.RunNow(ctx, read); err != nil {
			t.Fatal(err)
		}
		b.step(e) // the event is made, and the receive waits
		if err := b.s.SetDisabled(ctx, []int64{take}, true, false); err != nil {
			t.Fatal(err)
		}
		if n := b.step(e); n != 0 || len(received) != 0 {
			t.Fatalf("a disabled agent received (%d runs)", n)
		}
		if err := b.s.SetDisabled(ctx, []int64{take}, false, drop); err != nil {
			t.Fatal(err)
		}
		b.step(e)
		if want := map[bool]int{false: 1, true: 0}[drop]; len(received) != want {
			t.Errorf("drop %v: %d receives after enabling, want %d", drop, len(received), want)
		}
	}
}

// Schedules are worked out on the clock's zone, so a server that starts in
// another zone has to work them out again.
func TestAStartInAnotherZoneMovesTheSchedules(t *testing.T) {
	ctx := context.Background()
	b := setup(t)
	c := newClock()
	b.types["A"] = ok
	id := b.scheduled("A", "every_1d")
	start := func(want time.Time) {
		t.Helper()
		e := b.idle(c)
		if err := e.prepare(ctx); err != nil {
			t.Fatal(err)
		}
		b.step(e)
		if next := b.agent(id).NextRun; !next.Equal(want) {
			t.Errorf("in %s the next check is at %v, want %v", c.now().Location(), next.UTC(), want.UTC())
		}
	}
	start(march(3, 0, 0, 0))
	kolkata := zone(t, "Asia/Kolkata")
	c.set(c.now().In(kolkata))
	start(time.Date(2026, 3, 3, 0, 0, 0, 0, kolkata))
}
