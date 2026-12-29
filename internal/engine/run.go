package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net/http"
	"net/url"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/fetch"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/liquid"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/secret"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/store"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

const (
	maxLogs = 1000 // lines of one run
	stopped = "The server stopped during this run."
)

// task is what one run is about.
type task struct {
	agent   store.Agent
	trigger agent.Trigger
	events  []store.Event
	request *agent.WebRequest
	dry     *dry // set for a dry run
}

// record is what happens during a run besides its output. An agent may use it
// from several goroutines, and one that ignores its context even after the run
// has ended.
type record struct {
	mu      sync.Mutex
	closed  bool
	now     func() time.Time
	logs    []store.Log
	failure string // the first error line
	matches []store.Match
	status  int
	wait    time.Duration // the longest Retry-After
	secrets map[string]string
	missing string // the first credential that does not exist
	// blame is set when trying again cannot help.
	hopeless bool
}

func (r *record) log(level agent.Level, message string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	if len(r.logs) < maxLogs {
		r.logs = append(r.logs, store.Log{At: r.now(), Level: string(level), Message: message})
	}
	if level == agent.Error && r.failure == "" {
		r.failure = message
	}
}

// match keeps one count for each extractor. A run may read several pages or
// events, so counts of the same name add up.
func (r *record) match(name string, count int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	for i := range r.matches {
		if r.matches[i].Name == name {
			r.matches[i].Count += count
			return
		}
	}
	r.matches = append(r.matches, store.Match{Name: name, Count: count})
}

func (r *record) response(res *fetch.Response) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || res == nil {
		return
	}
	if r.status < 400 { // the first failure is the one worth showing
		r.status = res.Status
	}
	if res.Status >= 400 {
		r.wait = max(r.wait, res.RetryAfter)
	}
}

func (r *record) missingError() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.missing == "" {
		return nil
	}
	return fmt.Errorf("the credential %q is not stored", r.missing)
}

// close ends the record and returns a function that hides the values of the
// credentials that the run used.
func (r *record) close() (hide func(string) string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	var forms []string
	for _, v := range r.secrets {
		if len(v) < 6 {
			continue // would hide ordinary words
		}
		quoted := value.Dump(v)
		forms = append(forms, v, url.QueryEscape(v), url.PathEscape(v), quoted[1:len(quoted)-1], html.EscapeString(v))
	}
	// The longest first: a secret may begin with another one, and the replacer
	// takes the first that fits.
	slices.SortFunc(forms, func(a, b string) int { return len(b) - len(a) })
	var pairs []string
	for _, form := range forms {
		pairs = append(pairs, form, "[hidden]")
	}
	hide = strings.NewReplacer(pairs...).Replace
	r.failure = hide(r.failure)
	for i := range r.logs {
		r.logs[i].Message = hide(r.logs[i].Message)
	}
	return hide
}

// credential looks a credential up once for each run.
func (e *Engine) credential(ctx context.Context, r *record, name string) (string, error) {
	r.mu.Lock()
	v, known := r.secrets[name]
	r.mu.Unlock()
	if known {
		return v, nil
	}
	v, ok, err := e.opt.Credential(ctx, name)
	if err != nil {
		return "", fmt.Errorf("reading the credential %q: %w", name, err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !ok {
		if r.missing == "" {
			r.missing = name
		}
		return "", nil
	}
	r.secrets[name] = v
	return v, nil
}

// object reads a JSON object with its keys in the order Huginn's database gives.
func object(text string) (*value.Map, error) {
	if text == "" {
		return value.NewMap(), nil
	}
	m := value.NewMap()
	if err := m.UnmarshalJSON([]byte(text)); err != nil {
		return nil, err
	}
	return value.StoredMap(m), nil
}

func shortType(kind string) string { return strings.TrimPrefix(kind, "Agents::") }

// view is an agent as templates see it.
func view(a store.Agent) (*liquid.Agent, error) {
	options, err := object(a.Options)
	if err != nil {
		return nil, fmt.Errorf("the options of %q: %w", a.Name, err)
	}
	memory, err := object(a.Memory)
	if err != nil {
		return nil, fmt.Errorf("the memory of %q: %w", a.Name, err)
	}
	return &liquid.Agent{ID: int(a.ID), Name: a.Name, Type: shortType(a.Type), Options: options, Memory: memory}, nil
}

// events turns stored events into those that agents see.
func (e *Engine) events(ctx context.Context, list []store.Event, sources map[int64]*liquid.Agent) ([]agent.Event, error) {
	out := make([]agent.Event, len(list))
	for i, ev := range list {
		source := sources[ev.AgentID]
		if source == nil {
			a, err := e.store.Agent(ctx, ev.AgentID)
			switch {
			case errors.Is(err, store.ErrNotFound): // an event made up for a dry run
				source = &liquid.Agent{Name: ev.AgentName, Type: shortType(ev.AgentType), Options: value.NewMap(), Memory: value.NewMap()}
			case err != nil:
				return nil, err
			default:
				if source, err = view(a); err != nil {
					return nil, err
				}
			}
			sources[ev.AgentID] = source
		}
		payload, err := object(ev.Payload)
		if err != nil {
			return nil, fmt.Errorf("event %d: %w", ev.ID, err)
		}
		out[i] = agent.Event{ID: ev.ID, Source: source, Payload: payload, CreatedAt: ev.CreatedAt.In(e.opt.Now().Location())}
	}
	return out, nil
}

// perform runs the agent's code. What it logs and fetches goes to the record.
func (e *Engine) perform(ctx context.Context, t task, r *record) (agent.Output, error) {
	var none agent.Output
	code, info, ok := e.opt.Lookup(t.agent.Type)
	if !ok {
		r.hopeless = true
		return none, fmt.Errorf("%w: %s", ErrUnsupported, shortType(t.agent.Type))
	}
	if t.trigger == agent.Receive && !info.Receives {
		return none, nil // linked, but it has no use for events
	}
	self, err := view(t.agent)
	if err != nil {
		r.hopeless = true
		return none, err
	}
	// A credential that is missing stops the run before any request.
	for _, name := range store.CredentialNames(t.agent.Type, t.agent.Options) {
		if _, err := e.credential(ctx, r, name); err != nil {
			return none, err
		}
	}
	if err := r.missingError(); err != nil {
		return none, err
	}

	in := agent.Input{Trigger: t.trigger, Request: t.request, Options: self.Options,
		Memory: json.RawMessage(value.Dump(self.Memory)), Env: e.env(ctx, t, r, self)}
	if in.Events, err = e.events(ctx, t.events, map[int64]*liquid.Agent{}); err != nil {
		return none, err
	}

	type outcome struct {
		out agent.Output
		err error
	}
	ended := make(chan outcome, 1)
	go func() {
		var o outcome
		defer func() {
			if p := recover(); p != nil {
				r.log(agent.Error, fmt.Sprintf("The agent crashed: %v\n%s", p, debug.Stack()))
				o = outcome{err: fmt.Errorf("the agent crashed: %v", p)}
			}
			ended <- o
		}()
		o.out, o.err = code.Run(ctx, in)
	}()
	var o outcome
	select {
	case o = <-ended:
	case <-ctx.Done():
		late := time.NewTimer(grace)
		defer late.Stop()
		select {
		case o = <-ended:
		case <-late.C:
			// Give the worker free. This is a bug in the agent type.
			slog.Error("an agent did not stop at the end of its run", "agent", t.agent.ID, "type", t.agent.Type)
			o.err = ctx.Err()
		}
	}
	if o.err == nil {
		o.err = r.missingError()
	}
	if o.err == nil {
		o.err = ctx.Err()
	}
	return o.out, o.err
}

// env is what the agent may do.
func (e *Engine) env(ctx context.Context, t task, r *record, self *liquid.Agent) agent.Env {
	env := agent.Env{
		DryRun:  t.dry != nil,
		BaseURL: strings.TrimSuffix(e.opt.BaseURL(), "/"),
		Log:     r.log,
		Matched: r.match,
	}
	env.Fetch = func(ctx context.Context, q fetch.Request) (*fetch.Response, error) {
		if err := r.missingError(); err != nil {
			return nil, err
		}
		do := e.opt.Fetch
		if t.dry != nil {
			do = t.dry.fetch(e.opt.Fetch)
		}
		res, err := do(ctx, q)
		if err == nil {
			r.response(res)
		}
		return res, err
	}
	env.Send = func(ctx context.Context, m agent.Mail) error {
		if err := errors.Join(ctx.Err(), r.missingError()); err != nil {
			return err
		}
		if t.dry != nil {
			t.dry.mail(m)
			return nil
		}
		return e.opt.Send(ctx, m)
	}
	list := func(get func(context.Context, int64, int) ([]store.Event, error)) func(context.Context, int) ([]agent.Event, error) {
		return func(ctx context.Context, limit int) ([]agent.Event, error) {
			if t.agent.ID == 0 {
				return nil, nil
			}
			found, err := get(ctx, t.agent.ID, limit)
			if err != nil {
				return nil, err
			}
			return e.events(ctx, found, map[int64]*liquid.Agent{})
		}
	}
	env.Made = list(e.store.Made)
	env.Received = list(e.store.Received)
	env.Events = func(ctx context.Context, ids []int64) ([]agent.Event, error) {
		found, err := e.store.EventsByID(ctx, ids)
		if err != nil {
			return nil, err
		}
		return e.events(ctx, found, map[int64]*liquid.Agent{})
	}
	env.Scope = &liquid.Scope{
		Agent: self,
		Now:   e.opt.Now,
		Credential: func(name string) string {
			v, err := e.credential(ctx, r, name)
			if err != nil {
				r.log(agent.Error, err.Error())
			}
			return v
		},
		// Not env.Fetch: following a short link says nothing about the run.
		Expand: liquid.Expander(e.opt.Fetch),
	}
	return env
}

func (e *Engine) newRecord() *record {
	return &record{now: e.now, secrets: map[string]string{}}
}

// readable refuses an output that could be saved but not read again, which
// would stop every receiver, or the agent itself for good.
func readable(out agent.Output) error {
	for _, ev := range out.Events {
		if ev.Payload != nil && nesting(value.Dump(ev.Payload)) > maxNesting {
			return fmt.Errorf("an event has more than %d lists and objects inside each other", maxNesting)
		}
	}
	if nesting(string(out.Memory)) > maxNesting {
		return fmt.Errorf("the new memory has more than %d lists and objects inside each other", maxNesting)
	}
	return nil
}

// maxNesting is what the value package reads.
const maxNesting = 200

// nesting is how many lists and objects of a JSON text are inside each other.
func nesting(text string) int {
	deepest, now, quoted := 0, 0, false
	for i := 0; i < len(text); i++ {
		switch c := text[i]; {
		case quoted && c == '\\':
			i++
		case c == '"':
			quoted = !quoted
		case quoted:
		case c == '{' || c == '[':
			now++
			deepest = max(deepest, now)
		case c == '}' || c == ']':
			now--
		}
	}
	return deepest
}

// conclude turns the end of a run into what is saved. parent is the context
// that a shutdown cancels, and limited the one of the run.
func (e *Engine) conclude(parent, limited context.Context, run store.Run, t task, r *record, out agent.Output, err error) store.Result {
	if err == nil {
		err = readable(out)
	}
	hide := r.close()
	res := store.Result{Run: run, Finished: e.now(), Status: r.status, Matches: r.matches, Logs: r.logs, Error: r.failure}
	switch {
	case err != nil && parent.Err() != nil:
		res.Failed, res.Interrupted, res.Error = true, true, stopped
	case err != nil && errors.Is(limited.Err(), context.DeadlineExceeded):
		res.Failed, res.Error = true, fmt.Sprintf("The run passed its time limit of %s.", e.opt.RunLimit)
	case err != nil:
		res.Failed, res.Error = true, hide(err.Error())
	case r.failure != "" && len(out.Events) == 0 && len(out.Touch) == 0 && out.Memory == nil && out.Response == nil:
		// It only logged errors and has nothing to save: it failed.
		res.Failed = true
	}
	if !res.Failed {
		hops := map[int64]int{}
		var last int64
		for _, ev := range t.events {
			hops[ev.ID] = ev.Hops
			last = ev.ID
		}
		for _, ev := range out.Events {
			parent := ev.Parent
			if _, received := hops[parent]; !received {
				parent = last
			}
			payload := "{}"
			if ev.Payload != nil {
				payload = value.Dump(value.StoredMap(ev.Payload))
			}
			res.Events = append(res.Events, store.NewEvent{Payload: payload, Parent: parent, Hops: hops[parent] + 1})
		}
		res.Touch = out.Touch
		if out.Memory != nil {
			memory := string(out.Memory)
			res.Memory = &memory
		}
	}
	if n := len(run.EventIDs); n > 0 {
		res.Position = run.EventIDs[n-1]
	}
	e.plan(&res, r)
	return res
}

// plan decides whether and when a run that went wrong is tried again.
func (e *Engine) plan(res *store.Result, r *record) {
	if res.Error == "" {
		return
	}
	run := res.Run
	if run.Trigger == store.Check && r.wait > 0 {
		// Skip the checks that come before the server wants to hear from us.
		until := res.Finished.Add(r.wait)
		if a, err := e.store.Agent(context.Background(), run.AgentID); err == nil && a.NextRun.Before(until) {
			res.NextCheck = Next(a.Schedule, until)
		}
	}
	if !res.Failed || run.Trigger != store.Receive || run.Manual || r.hopeless {
		return
	}
	switch {
	case res.Interrupted: // not a failed try
		res.Retry, res.RetryAttempt = res.Finished, run.Attempt
	case run.Attempt < len(retryAfter):
		res.Retry, res.RetryAttempt = res.Finished.Add(max(retryAfter[run.Attempt], r.wait)), run.Attempt+1
	}
}

// queued does one run of the queue, from its start to its saved end.
func (e *Engine) queued(ctx context.Context, ready store.ReadyRun) {
	db := context.WithoutCancel(ctx)
	job, err := e.store.Begin(db, ready.ID, e.now(), func(a store.Agent) int {
		options, err := object(a.Options)
		if err == nil && agent.OneByOne(a.Type, options) {
			return 1 // so at most one send repeats after a crash
		}
		return batch
	})
	if errors.Is(err, store.ErrNotFound) {
		return // the agent went away, or nothing is left to receive
	}
	if err != nil {
		e.trouble("starting a run", err)
		return
	}
	e.logStart(job)

	limited, cancel := context.WithTimeout(ctx, e.opt.RunLimit)
	defer cancel()
	r := e.newRecord()
	t := task{agent: job.Agent, events: job.Events}
	if job.Run.Trigger == store.Receive {
		t.trigger = agent.Receive
	}
	t.events, err = e.stopLoops(limited, t, r)
	var out agent.Output
	if err == nil {
		out, err = e.perform(limited, t, r)
	}
	e.save(ctx, e.conclude(ctx, limited, job.Run, t, r, out, err), r)
}

// stopLoops drops the events that have come too far and says which agents they
// went round. It is an error if none is left.
func (e *Engine) stopLoops(ctx context.Context, t task, r *record) ([]store.Event, error) {
	var kept []store.Event
	var problem string
	for _, ev := range t.events {
		if ev.Hops < maxHops {
			kept = append(kept, ev)
			continue
		}
		problem = fmt.Sprintf("Event %d is %d steps from its origin and was stopped.", ev.ID, ev.Hops)
		loop, err := e.store.Loop(ctx, ev.ID)
		if err == nil && len(loop) > 0 {
			names := make([]string, len(loop))
			for i, a := range loop {
				names[i] = fmt.Sprintf("%q", a.Name)
			}
			problem += " The links form a loop: " + strings.Join(names, " → ") + "."
		} else {
			problem += fmt.Sprintf(" The links form a loop that passes %q.", t.agent.Name)
		}
		r.log(agent.Error, problem)
	}
	if problem != "" && len(kept) == 0 {
		r.hopeless = true
		return nil, errors.New(problem)
	}
	return kept, nil
}

// save writes the end of a run. If the database refuses, the run is held until
// it accepts, so that nothing is done twice when the disk was full.
func (e *Engine) save(ctx context.Context, res store.Result, r *record) {
	for {
		db, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		_, _, err := e.store.Finish(db, res)
		cancel()
		if errors.Is(err, store.ErrNotFound) {
			return // the agent was deleted meanwhile
		}
		if err == nil {
			e.fine(true)
			if e.opt.Finished != nil {
				e.opt.Finished(res)
			}
			return
		}
		e.trouble("saving a run", err)
		if !store.IsFull(err) && !res.Failed {
			// Perhaps it is the output that cannot be saved.
			res.Failed, res.Error = true, "The result could not be saved: "+err.Error()
			e.plan(&res, r)
			continue
		}
		select {
		case <-ctx.Done():
			return // the next start finds the run and treats it as failed
		case <-time.After(pause):
		}
	}
}

// webWait is how long a request waits for the agent's current run.
const webWait = 30 * time.Second

func text(status int, body string) *agent.WebResponse {
	return &agent.WebResponse{Status: status, ContentType: "text/plain; charset=utf-8", Header: http.Header{}, Body: []byte(body)}
}

// knows reports whether a secret is one of those in an agent's options. A type
// without such an option decides by itself.
func (e *Engine) knows(ctx context.Context, a store.Agent, given string) bool {
	self, err := view(a)
	if err != nil {
		slog.Error("the secret of an agent cannot be read", "agent", a.ID, "error", err)
		return false
	}
	wanted, ok := self.Options.Lookup("secret")
	if list, has := self.Options.Lookup("secrets"); has {
		wanted, ok = list, true
	}
	if !ok {
		return true
	}
	r := e.newRecord()
	scope := &liquid.Scope{Agent: self, Now: e.opt.Now, Credential: func(name string) string {
		v, err := e.credential(ctx, r, name)
		if err != nil {
			r.log(agent.Error, err.Error())
		}
		return v
	}}
	ctx, cancel := context.WithTimeout(ctx, e.opt.RunLimit)
	defer cancel()
	out, err := agent.Interpolate(ctx, value.NewMap("secret", wanted), scope)
	if err == nil {
		err = r.missingError()
	}
	if err == nil && r.failure != "" {
		err = errors.New(r.failure)
	}
	if err != nil {
		slog.Error("the secret of an agent cannot be read", "agent", a.ID, "error", err)
		return false
	}
	list, ok := out.Get("secret").([]any)
	if !ok {
		list = []any{out.Get("secret")}
	}
	known := false
	for _, v := range list {
		if text, ok := v.(string); ok && text != "" && secret.Equal(text, given) {
			known = true
		}
	}
	return known
}

// Web answers a request to an agent's own address. An agent that is unknown,
// disabled or without an address gets the same answer as a wrong secret. An
// error means that the run failed or could not be saved; its text may be about
// the agent's insides, so do not send it.
func (e *Engine) Web(ctx context.Context, id int64, req *agent.WebRequest) (*agent.WebResponse, error) {
	unknown := text(http.StatusNotFound, "agent not found")
	usable := func() (store.Agent, bool, error) {
		a, err := e.store.Agent(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			return a, false, nil
		}
		_, info, ok := e.opt.Lookup(a.Type)
		return a, err == nil && ok && info.Web && !a.Disabled && !a.Placeholder, err
	}
	first, ok, err := usable()
	if err != nil || !ok {
		return unknown, err
	}
	// The agent checks its secret itself. Asked only there, a stranger could
	// tell that the agent exists: from a wait while it is busy, or from an error
	// that comes before the check.
	if !e.knows(ctx, first, req.Secret) {
		return unknown, nil
	}
	e.mu.Lock()
	closing := e.closing
	e.mu.Unlock()
	busy := text(http.StatusServiceUnavailable, "try again later")
	busy.Header.Set("Retry-After", "30")
	if closing {
		return busy, nil
	}
	waiting, cancel := context.WithTimeout(ctx, webWait)
	defer cancel()
	if err := e.lock(waiting, id); err != nil {
		return busy, nil
	}
	defer func() {
		e.unlock(id)
		e.Wake()
	}()
	// Read again: the run before may have changed the memory.
	a, ok, err := usable()
	if err != nil || !ok {
		return unknown, err
	}

	// From here on a client that hangs up does not stop the run.
	parent := context.WithoutCancel(ctx)
	limited, stop := context.WithTimeout(parent, e.opt.RunLimit)
	defer stop()
	r := e.newRecord()
	run := store.Run{AgentID: id, Trigger: store.Web, Started: e.now()}
	t := task{agent: a, trigger: agent.Web, request: req}
	out, err := e.perform(limited, t, r)
	res := e.conclude(parent, limited, run, t, r, out, err)
	if res.Memory != nil && *res.Memory == a.Memory {
		res.Memory = nil
	}
	// Reading a feed or guessing a secret leaves no run behind.
	if res.Error != "" || len(res.Events) > 0 || res.Memory != nil || len(res.Touch) > 0 {
		if _, _, err := e.store.Finish(limited, res); err != nil {
			e.trouble("saving a web request", err)
			return nil, err
		}
	}
	if res.Failed {
		return nil, errors.New(res.Error)
	}
	if out.Response == nil {
		return text(http.StatusOK, ""), nil
	}
	return out.Response, nil
}
