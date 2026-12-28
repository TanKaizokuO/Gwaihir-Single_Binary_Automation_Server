// Package engine runs agents: the scheduler, the worker pool, and the life of
// a run.
//
// Phase 0 code: throwaway.
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"runtime/debug"
	"strings"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/spike/agent"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/spike/fetch"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/spike/liquid"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/spike/store"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/spike/value"
)

// The limits of SPEC.md section 7.
const (
	Workers  = 64
	PerHost  = fetch.PerHost
	RunLimit = 120 * time.Second
	// ShutdownWait is how long running runs get to finish.
	ShutdownWait = 20 * time.Second
	maxHops      = 50
	batch        = 100 // events one receive run takes
	idle         = time.Second
)

var retryAfter = []time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute}

// Engine runs the agents of a store.
type Engine struct {
	Store *store.Store
	Fetch func(context.Context, fetch.Request) (*fetch.Response, error)
	// Lookup finds the code of an agent type; agent.Lookup unless a test
	// says otherwise.
	Lookup func(string) (agent.Agent, bool)
	// Starts gets one JSON line for every run that starts.
	Starts io.Writer
	// Limit is the time one run may take.
	Limit time.Duration
	// Wait is how long running runs get to finish on shutdown.
	Wait time.Duration
	// Finished, when set, hears of every run once it is saved.
	Finished func(store.Run, store.Result)
}

// New returns an engine with the limits of the specification.
func New(s *store.Store, client *fetch.Client, starts io.Writer) *Engine {
	return &Engine{Store: s, Fetch: client.Do, Lookup: agent.Lookup, Starts: starts, Limit: RunLimit, Wait: ShutdownWait}
}

type start struct {
	Run     int64     `json:"run"`
	Agent   int64     `json:"agent"`
	Name    string    `json:"name"`
	Trigger string    `json:"trigger"`
	Planned time.Time `json:"planned"`
	Started time.Time `json:"started"`
	LateMS  int64     `json:"late_ms"`
}

type finished struct {
	run  int64
	host string
}

// host is the remote host an agent's options name, if they name one plainly.
func host(options string) string {
	var o struct {
		URL     any `json:"url"`
		PostURL any `json:"post_url"`
	}
	if json.Unmarshal([]byte(options), &o) != nil {
		return ""
	}
	for _, v := range []any{o.URL, o.PostURL} {
		if list, ok := v.([]any); ok && len(list) > 0 {
			v = list[0]
		}
		if s, ok := v.(string); ok && !strings.Contains(s, "{") {
			if u, err := url.Parse(s); err == nil {
				return u.Hostname()
			}
		}
	}
	return ""
}

// Run schedules and runs agents until the context ends. It then starts no new
// run, waits for the running ones for ShutdownWait and cancels the rest.
func (e *Engine) Run(ctx context.Context) error {
	if err := e.Store.Recover(ctx, time.Now()); err != nil {
		return err
	}
	// Runs outlive ctx for the length of the shutdown wait.
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	// A shutdown does not break off a scheduling pass halfway.
	db := context.WithoutCancel(ctx)

	done := make(chan finished, Workers)
	busy := 0
	hosts := map[string]int{}
	timer := time.NewTimer(0)
	defer timer.Stop()
	var expired time.Time

	end := func(f finished) {
		busy--
		if f.host != "" {
			hosts[f.host]--
		}
	}
	for {
		select {
		case <-ctx.Done():
			wait := time.NewTimer(e.Wait)
			defer wait.Stop()
			for busy > 0 {
				select {
				case f := <-done:
					end(f)
				case <-wait.C:
					cancel()
				}
			}
			return nil
		case f := <-done:
			end(f)
		case <-timer.C:
		}
		if ctx.Err() != nil {
			continue // shutting down: start nothing
		}

		now := time.Now()
		if now.Sub(expired) >= time.Minute {
			if err := e.Store.Expire(db, now); err != nil {
				slog.Error("deleting old events", "error", err)
			}
			expired = now
		}
		skipped, earliest, err := e.Store.Schedule(db, now, Next)
		if err != nil {
			slog.Error("scheduling", "error", err)
		}
		for _, id := range skipped {
			slog.Warn("scheduled check skipped: the agent is still running", "agent", id)
		}
		ready, err := e.Store.Ready(db, time.Now())
		if err != nil {
			slog.Error("reading the queue", "error", err)
		}
		started := map[int64]bool{} // one run per agent
		for _, run := range ready {
			if busy >= Workers || ctx.Err() != nil {
				break
			}
			if started[run.AgentID] {
				continue
			}
			a, err := e.Store.Agent(db, run.AgentID)
			if err != nil {
				slog.Error("reading an agent", "agent", run.AgentID, "error", err)
				continue
			}
			h := host(a.Options)
			if h != "" && hosts[h] >= PerHost {
				continue // other hosts' runs go first
			}
			began := time.Now()
			if err := e.Store.Start(db, run.ID, began); err != nil {
				slog.Error("starting a run", "run", run.ID, "error", err)
				continue
			}
			e.logStart(start{run.ID, a.ID, a.Name, run.Trigger, run.Planned, began, began.Sub(run.Planned).Milliseconds()})
			started[a.ID] = true
			busy++
			if h != "" {
				hosts[h]++
			}
			go func() {
				defer func() { done <- finished{run.ID, h} }()
				e.execute(runCtx, run, a)
			}()
		}

		// Sleep until the next due time. The short upper bound picks up what
		// another process imported.
		retry, err := e.Store.NextRetry(db, time.Now())
		if err != nil {
			slog.Error("reading the queue", "error", err)
		}
		sleep := idle
		for _, at := range []time.Time{earliest, retry} {
			if d := time.Until(at); !at.IsZero() && d < sleep {
				sleep = max(d, time.Millisecond)
			}
		}
		timer.Reset(sleep)
	}
}

func (e *Engine) logStart(s start) {
	if e.Starts == nil {
		return
	}
	if err := json.NewEncoder(e.Starts).Encode(s); err != nil {
		slog.Error("writing the start log", "error", err)
	}
}

func object(text string) (*value.Map, error) {
	m := value.NewMap()
	err := m.UnmarshalJSON([]byte(text))
	return m, err
}

// execute does one run and saves it.
func (e *Engine) execute(ctx context.Context, run store.Run, a store.Agent) {
	limited, cancel := context.WithTimeout(ctx, e.Limit)
	defer cancel()

	result := store.Result{Run: run, KeepFor: a.KeepFor}
	err := e.attempt(limited, run, a, &result)
	result.Finished = time.Now()
	if err == nil && limited.Err() != nil {
		err = limited.Err()
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(limited.Err(), context.DeadlineExceeded) {
		err = fmt.Errorf("the run passed its time limit of %s: %w", e.Limit, context.DeadlineExceeded)
	}
	// A run that only logged errors has nothing to save: it failed.
	if err != nil {
		result.Error, result.Failed = err.Error(), true
	} else if result.Error != "" && len(result.Events) == 0 {
		result.Failed = true
	}
	if result.Failed && run.Trigger == store.Receive && run.Attempt < len(retryAfter) {
		result.Retry = result.Finished.Add(retryAfter[run.Attempt])
	}
	// Saving must work also when the run was cancelled.
	save, stop := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer stop()
	if err := e.Store.Finish(save, result); err != nil {
		slog.Error("saving a run", "run", run.ID, "error", err)
	}
	if e.Finished != nil {
		e.Finished(run, result)
	}
}

// attempt runs the agent and fills in what it made.
func (e *Engine) attempt(ctx context.Context, run store.Run, a store.Agent, result *store.Result) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("the agent crashed: %v\n%s", r, debug.Stack())
		}
	}()
	code, ok := e.Lookup(a.Type)
	if !ok {
		return fmt.Errorf("agent type %s is not supported", a.Type)
	}
	options, err := object(a.Options)
	if err != nil {
		return err
	}
	memory, err := object(a.Memory)
	if err != nil {
		return err
	}
	kind := strings.TrimPrefix(a.Type, "Agents::")
	self := &liquid.Agent{ID: int(a.ID), Name: a.Name, Type: kind, Options: options, Memory: memory}
	logged := func(level agent.Level, message string) {
		if len(result.Logs) < 1000 {
			result.Logs = append(result.Logs, store.Log{Level: string(level), Message: message})
		}
		if level == agent.Error && result.Error == "" {
			result.Error = message
		}
	}
	in := agent.Input{Options: options, Memory: json.RawMessage(a.Memory), Env: agent.Env{
		Scope: &liquid.Scope{Agent: self, Now: time.Now},
		Fetch: e.Fetch,
		Log:   logged,
		Previous: func(ctx context.Context, limit int) ([]agent.Previous, error) {
			events, err := e.Store.Latest(ctx, a.ID, limit)
			if err != nil {
				return nil, err
			}
			out := make([]agent.Previous, len(events))
			for i, ev := range events {
				payload, err := object(ev.Payload)
				if err != nil {
					return nil, err
				}
				out[i] = agent.Previous{ID: ev.ID, Payload: payload}
			}
			return out, nil
		},
	}}

	result.Hops = 1
	if run.Trigger == store.Receive {
		in.Trigger = agent.Receive
		limit := batch
		if kind == "PostAgent" {
			limit = 1 // at most one send repeats after a crash
		}
		events, err := e.Store.Pending(ctx, a.ID, limit)
		if err != nil {
			return err
		}
		if len(events) == 0 {
			return nil
		}
		// Set first: a run given up after its retries must move past them.
		result.Position = events[len(events)-1].ID
		sources := map[int64]*liquid.Agent{}
		for _, ev := range events {
			if ev.Hops >= maxHops {
				logged(agent.Error, fmt.Sprintf("an event went through %d agents: the links form a loop at %q", ev.Hops, a.Name))
				continue
			}
			result.Hops = max(result.Hops, ev.Hops+1)
			source := sources[ev.AgentID]
			if source == nil {
				from, err := e.Store.Agent(ctx, ev.AgentID)
				if err != nil {
					return err
				}
				fromOptions, err := object(from.Options)
				if err != nil {
					return err
				}
				source = &liquid.Agent{ID: int(from.ID), Name: from.Name, Type: strings.TrimPrefix(from.Type, "Agents::"), Options: fromOptions, Memory: value.NewMap()}
				sources[ev.AgentID] = source
			}
			payload, err := object(ev.Payload)
			if err != nil {
				return err
			}
			in.Events = append(in.Events, agent.Event{ID: ev.ID, Source: source, Payload: payload, CreatedAt: ev.CreatedAt})
		}
	}

	out, err := code.Run(ctx, in)
	if err != nil {
		return err
	}
	for _, ev := range out.Events {
		result.Events = append(result.Events, value.Dump(ev.Payload))
	}
	result.Touch = out.Touch
	if out.Memory != nil {
		memory := string(out.Memory)
		result.Memory = &memory
	}
	return nil
}
