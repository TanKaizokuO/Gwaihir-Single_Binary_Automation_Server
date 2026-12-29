// Package engine runs agents: the scheduler, the durable queue, the worker
// pool, the life of a run, dry runs and requests to an agent's own address.
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/fetch"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/store"
)

// The limits of SPEC.md section 7.
const (
	Workers = 64
	// RunLimit is the time one run may take.
	RunLimit = 120 * time.Second
	// ShutdownWait is how long running runs get to finish.
	ShutdownWait = 20 * time.Second
	// KeepRuns is how long finished runs are kept unless Options say otherwise.
	KeepRuns = 30 * 24 * time.Hour

	maxHops = 50
	batch   = 100 // events one receive takes
	tick    = time.Second
	// sweep is how often the database is looked at even if nothing is known to
	// be due.
	sweep    = 30 * time.Second
	readyMax = 1000
	// grace is what an agent gets to return after its context ended.
	grace = 5 * time.Second
)

// pause is the wait after the database refused a write. Tests shorten it.
var pause = 5 * time.Second

// retryAfter are the delays before a failed receive is tried again.
var retryAfter = []time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute}

var (
	// ErrDisabled means the agent is turned off.
	ErrDisabled = errors.New("the agent is disabled")
	// ErrUnsupported means there is no code for the agent's type.
	ErrUnsupported = errors.New("the agent's type is not supported")
	// ErrNoCheck means the type only reacts to events or requests.
	ErrNoCheck = errors.New("this type of agent cannot run by itself: it waits for events or requests")
	// ErrRunning means a check of the agent is already waiting or running.
	ErrRunning = errors.New("the agent is already running or about to")
	// ErrNoRetry means the run did not fail, or its events are gone.
	ErrNoRetry = errors.New("this run cannot be tried again")
)

// Options are what the engine needs from the rest of the program. Every field
// may be left out.
type Options struct {
	// Fetch sends requests; usually the Do method of a fetch.Client, which
	// also limits the requests to one host.
	Fetch func(context.Context, fetch.Request) (*fetch.Response, error)
	// Send sends mail.
	Send func(context.Context, agent.Mail) error
	// Credential returns a decrypted credential, and false if there is none.
	Credential func(ctx context.Context, name string) (string, bool, error)
	// BaseURL is the server's public address.
	BaseURL func() string
	// Now is the clock. Its location is the zone of schedules and templates.
	Now func() time.Time
	// KeepRuns is how long finished runs are kept.
	KeepRuns func() time.Duration

	// Lookup finds the code of a type; agent.Lookup if nil.
	Lookup func(kind string) (agent.Agent, agent.TypeInfo, bool)
	// RunLimit and ShutdownWait replace the constants if they are not 0.
	RunLimit, ShutdownWait time.Duration
	// Starts gets one JSON line for every run that starts.
	Starts io.Writer
	// Finished hears of every queued run once it is saved.
	Finished func(store.Result)
}

// Engine runs the agents of a store. Its methods are safe for concurrent use,
// and all but Run also work while Run does not.
type Engine struct {
	store *store.Store
	opt   Options

	wake chan struct{}

	mu      sync.Mutex
	busy    map[int64]chan struct{} // agents with a run now; closed when it ends
	running int                     // queued runs that are going on
	problem string
	paused  time.Time // start nothing before this
	closing bool

	pages pages // of dry runs
}

// New returns an engine. It does nothing until Run.
func New(s *store.Store, o Options) *Engine {
	if o.Fetch == nil {
		o.Fetch = func(context.Context, fetch.Request) (*fetch.Response, error) {
			return nil, errors.New("no HTTP client is set up")
		}
	}
	if o.Send == nil {
		o.Send = func(context.Context, agent.Mail) error { return errors.New("no mail server is set up") }
	}
	if o.Credential == nil {
		o.Credential = func(context.Context, string) (string, bool, error) { return "", false, nil }
	}
	if o.BaseURL == nil {
		o.BaseURL = func() string { return "" }
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.KeepRuns == nil {
		o.KeepRuns = func() time.Duration { return KeepRuns }
	}
	if o.Lookup == nil {
		o.Lookup = agent.Lookup
	}
	if o.RunLimit == 0 {
		o.RunLimit = RunLimit
	}
	if o.ShutdownWait == 0 {
		o.ShutdownWait = ShutdownWait
	}
	return &Engine{store: s, opt: o, wake: make(chan struct{}, 1), busy: map[int64]chan struct{}{}}
}

// now is the wall clock. Without Round the monotonic clock would hide the time
// a laptop slept.
func (e *Engine) now() time.Time { return e.opt.Now().Round(0) }

// Wake makes the engine look at the database at once. Call it after every
// change to agents, links, scenarios or events that went straight to the store.
func (e *Engine) Wake() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

// Health is the state of the engine for the home page.
type Health struct {
	Problem string // "" if all is well
	Running int
}

// Health says whether the engine can work.
func (e *Engine) Health() Health {
	e.mu.Lock()
	defer e.mu.Unlock()
	return Health{e.problem, e.running}
}

// trouble notes that the database refused something, and stops new runs for a
// moment.
func (e *Engine) trouble(what string, err error) {
	slog.Error(what, "error", err)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.problem = "The database cannot be written: " + err.Error()
	if store.IsFull(err) {
		e.problem = "The disk is full. No agent runs until there is room again."
	}
	e.paused = time.Now().Add(pause)
}

// fine clears the problem: at once after a run was saved, or else when nothing
// has gone wrong for a while.
func (e *Engine) fine(saved bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if saved || time.Now().After(e.paused.Add(2*pause)) {
		e.problem = ""
	}
}

func (e *Engine) isPaused() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return time.Now().Before(e.paused)
}

// tryLock takes an agent for one run.
func (e *Engine) tryLock(id int64) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, taken := e.busy[id]; taken {
		return false
	}
	e.busy[id] = make(chan struct{})
	return true
}

// lock waits until the agent is free.
func (e *Engine) lock(ctx context.Context, id int64) error {
	for {
		e.mu.Lock()
		ended, taken := e.busy[id]
		if !taken {
			e.busy[id] = make(chan struct{})
			e.mu.Unlock()
			return nil
		}
		e.mu.Unlock()
		select {
		case <-ended:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (e *Engine) unlock(id int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	close(e.busy[id])
	delete(e.busy, id)
}

// Run schedules and runs agents until the context ends. It then starts no new
// run, waits for the running ones for ShutdownWait and cancels the rest. Call
// it once.
func (e *Engine) Run(ctx context.Context) error {
	// A shutdown does not break off a database pass halfway, and runs outlive
	// ctx for the length of the shutdown wait.
	db := context.WithoutCancel(ctx)
	runCtx, cancel := context.WithCancel(db)
	defer cancel()

	if err := e.prepare(db); err != nil {
		return err
	}

	done := make(chan struct{}, Workers)
	count := 0
	timer := time.NewTicker(tick)
	defer timer.Stop()
	var swept, due, last time.Time
	for look := true; ; {
		now := e.now()
		if now.Before(last.Add(-time.Minute)) {
			// The clock was set back: times worked out before are too late.
			slog.Warn("the clock went back, working out all schedules again", "from", last, "to", now)
			if err := e.store.ClockWentBack(db, last, now); err != nil {
				e.trouble("resetting the schedules", err)
			}
			look, swept = true, time.Time{}
		}
		last = now
		if look || !due.IsZero() && !now.Before(due) || now.Sub(swept) >= sweep {
			if e.isPaused() {
				due = now.Add(tick)
			} else {
				if now.Sub(swept) >= sweep {
					swept = now
					if err := e.store.Expire(db, now, now.Add(-e.opt.KeepRuns())); err != nil {
						e.trouble("deleting old events and runs", err)
					}
				}
				var started int
				started, due = e.pass(ctx, db, runCtx, now, Workers-count, done)
				count += started
			}
		}
		look = false

		select {
		case <-ctx.Done():
			return e.shutdown(count, done, cancel)
		case <-e.wake:
			look = true
		case <-done:
			count--
			look = true
		case <-timer.C:
		}
		// Several runs often end together: one pass serves them all.
		for more := true; more; {
			select {
			case <-done:
				count--
				look = true
			default:
				more = false
			}
		}
	}
}

// prepare brings the database in order after a stop or a crash.
func (e *Engine) prepare(ctx context.Context) error {
	// The clock may have been put right while the server was off.
	last, err := e.store.LastFinished(ctx)
	if err != nil {
		return err
	}
	if now := e.now(); now.Before(last.Add(-time.Minute)) {
		slog.Warn("the clock went back, working out all schedules again", "from", last, "to", now)
		if err := e.store.ClockWentBack(ctx, last, now); err != nil {
			return err
		}
	}
	left, err := e.store.Recover(ctx, e.now(), retryAfter)
	if err != nil {
		return err
	}
	if left > 0 {
		slog.Warn("the last server stopped during runs; they are marked as failed", "runs", left)
	}
	// A newer version may support types that an older one could not.
	kinds, err := e.store.PlaceholderTypes(ctx)
	if err != nil {
		return err
	}
	for _, kind := range kinds {
		if _, _, ok := e.opt.Lookup(kind); ok {
			if err := e.store.SetPlaceholder(ctx, kind, false); err != nil {
				return err
			}
		}
	}
	// Next run times were worked out in the old zone.
	const key = "engine.zone"
	zone := e.now().Location().String()
	old, err := e.store.Setting(ctx, key)
	if err != nil || old == zone {
		return err
	}
	if old != "" {
		if err := e.store.ResetSchedules(ctx); err != nil {
			return err
		}
	}
	return e.store.SetSettings(ctx, map[string]string{key: zone})
}

// ResetSchedules works out every next run again. Call it when the clock's zone
// has changed.
func (e *Engine) ResetSchedules(ctx context.Context) error {
	if err := e.store.ResetSchedules(ctx); err != nil {
		return err
	}
	e.Wake()
	return e.store.SetSettings(ctx, map[string]string{"engine.zone": e.now().Location().String()})
}

// pass queues the due checks and starts what may start, at most free runs. It
// returns how many it started and when to look again.
func (e *Engine) pass(ctx, db, runCtx context.Context, now time.Time, free int, done chan<- struct{}) (started int, due time.Time) {
	skipped, due, err := e.store.Schedule(db, now, Next)
	if err != nil {
		e.trouble("scheduling", err)
		return 0, now.Add(tick)
	}
	e.fine(false)
	for _, id := range skipped {
		slog.Warn("scheduled check skipped: the last one has not finished", "agent", id)
	}
	if free > 0 {
		ready, err := e.store.Ready(db, now, readyMax)
		if err != nil {
			e.trouble("reading the queue", err)
			return 0, now.Add(tick)
		}
		for _, r := range ready {
			if started >= free || ctx.Err() != nil {
				break
			}
			if !e.tryLock(r.AgentID) {
				continue // it has a run now; the end of that one brings us back
			}
			started++
			e.mu.Lock()
			e.running++
			e.mu.Unlock()
			go func() {
				defer func() {
					e.unlock(r.AgentID)
					e.mu.Lock()
					e.running--
					e.mu.Unlock()
					done <- struct{}{}
				}()
				e.queued(runCtx, r)
			}()
		}
	}
	later, err := e.store.NextPlanned(db, now)
	if err != nil {
		e.trouble("reading the queue", err)
		return started, now.Add(tick)
	}
	if due.IsZero() || !later.IsZero() && later.Before(due) {
		due = later
	}
	return started, due
}

func (e *Engine) shutdown(count int, done <-chan struct{}, cancel func()) error {
	e.mu.Lock()
	e.closing = true
	e.mu.Unlock()
	wait := time.NewTimer(e.opt.ShutdownWait)
	defer wait.Stop()
	for count > 0 {
		select {
		case <-done:
			count--
		case <-wait.C:
			slog.Warn("stopping runs that did not finish in time", "runs", count)
			cancel()
		}
	}
	return nil
}

func (e *Engine) logStart(j store.Job) {
	if e.opt.Starts == nil {
		return
	}
	line, err := json.Marshal(struct {
		Run     int64     `json:"run"`
		Agent   int64     `json:"agent"`
		Name    string    `json:"name"`
		Trigger string    `json:"trigger"`
		Planned time.Time `json:"planned"`
		Started time.Time `json:"started"`
		LateMS  int64     `json:"late_ms"`
	}{j.Run.ID, j.Agent.ID, j.Agent.Name, j.Run.Trigger, j.Run.Planned, j.Run.Started, j.Run.Started.Sub(j.Run.Planned).Milliseconds()})
	if err == nil {
		e.mu.Lock() // one line at a time
		_, err = e.opt.Starts.Write(append(line, '\n'))
		e.mu.Unlock()
	}
	if err != nil {
		slog.Error("writing the start log", "error", err)
	}
}

// RunNow queues a check and returns its run. If a check is waiting or running
// already, it returns that run with ErrRunning.
func (e *Engine) RunNow(ctx context.Context, id int64) (run int64, err error) {
	a, err := e.store.Agent(ctx, id)
	if err != nil {
		return 0, err
	}
	_, info, ok := e.opt.Lookup(a.Type)
	switch {
	case a.Placeholder || !ok:
		return 0, ErrUnsupported
	case a.Disabled:
		return 0, ErrDisabled
	case !info.Schedule:
		return 0, ErrNoCheck
	}
	run, err = e.store.CheckNow(ctx, id, e.now())
	if errors.Is(err, store.ErrExists) {
		err = ErrRunning
	}
	e.Wake()
	return run, err
}

// RetryRun does a failed run again: a check checks again, a receive gets the
// same events. It returns the new run.
func (e *Engine) RetryRun(ctx context.Context, id int64) (run int64, err error) {
	r, err := e.store.Run(ctx, id)
	if err != nil {
		return 0, err
	}
	if r.State != store.Failed {
		return 0, ErrNoRetry
	}
	switch r.Trigger {
	case store.Check:
		return e.RunNow(ctx, r.AgentID)
	case store.Receive:
	default:
		return 0, ErrNoRetry
	}
	a, err := e.store.Agent(ctx, r.AgentID)
	if err != nil {
		return 0, err
	}
	if a.Placeholder {
		return 0, ErrUnsupported
	}
	if a.Disabled {
		return 0, ErrDisabled
	}
	events, err := e.store.EventsByID(ctx, r.EventIDs)
	if err != nil {
		return 0, err
	}
	if len(events) == 0 {
		return 0, ErrNoRetry
	}
	run, err = e.store.RetryNow(ctx, id, e.now())
	e.Wake()
	return run, err
}

// Reemit makes a new event from an old one and starts its receivers.
func (e *Engine) Reemit(ctx context.Context, event int64) (made int64, err error) {
	made, err = e.store.Reemit(ctx, event)
	e.Wake()
	return made, err
}
