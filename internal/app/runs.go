package app

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/engine"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/store"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/web"
)

const shownEvents = 50 // of one run, or on one side of a trail

func matches(list []store.Match) []web.Match {
	var out []web.Match
	for _, m := range list {
		out = append(out, web.Match{Name: m.Name, Count: m.Count})
	}
	return out
}

func logLines(list []store.Log) []web.LogLine {
	var out []web.LogLine
	for _, l := range list {
		out = append(out, web.LogLine{At: l.At, Level: agent.Level(l.Level), Text: l.Message})
	}
	return out
}

func runRow(r store.Run) web.RunRow {
	out := web.RunRow{
		ID: r.ID, Agent: web.Ref{ID: r.AgentID, Name: r.AgentName}, Kind: shortType(r.AgentType), Trigger: r.Trigger,
		Queued: r.Planned, Started: r.Started, Took: r.Took(), HTTPStatus: r.Status, Matches: matches(r.Matches),
		Created: r.EventsMade, Received: len(r.EventIDs),
	}
	switch r.State {
	case store.Waiting:
		out.Status = web.RunQueued
	case store.Running:
		out.Status = web.RunRunning
	case store.Failed:
		out.Status, out.Error = web.RunFailed, r.Error
		if !r.RetryAt.IsZero() {
			out.Status = web.RunRetrying
		}
	default:
		out.Status = web.RunOK
		nothing := len(r.Matches) > 0 && !slices.ContainsFunc(r.Matches, func(m store.Match) bool { return m.Count > 0 })
		switch {
		case r.Error != "": // it went on after an error
			out.Warning = r.Error
		case nothing:
			out.Warning = "matched nothing"
		}
	}
	return out
}

func runPage(p store.Paged[store.Run]) web.Paged[web.RunRow] {
	out := web.Paged[web.RunRow]{Older: p.Older, Newer: p.Newer}
	for _, r := range p.Items {
		out.Items = append(out.Items, runRow(r))
	}
	return out
}

func page(p web.Page) store.Page { return store.Page{Before: p.Before, After: p.After, Limit: p.Limit} }

// AgentRuns implements web.Runs.
func (a *App) AgentRuns(ctx context.Context, id int64, p web.Page) (web.Paged[web.RunRow], error) {
	list, err := a.store.Runs(ctx, store.RunFilter{Agent: id, Page: page(p)})
	return runPage(list), known(err)
}

// RunHistory implements web.Runs.
func (a *App) RunHistory(ctx context.Context, id int64, from time.Time, width time.Duration) ([]web.RunSlot, error) {
	list, err := a.store.RunHistory(ctx, id, from, width)
	out := make([]web.RunSlot, 0, len(list))
	for _, s := range list {
		out = append(out, web.RunSlot(s))
	}
	return out, err
}

// RunHistories implements web.Runs.
func (a *App) RunHistories(ctx context.Context, from time.Time, width time.Duration) (map[int64][]web.RunSlot, error) {
	h := &a.histories
	h.mu.Lock()
	defer h.mu.Unlock()
	if gap := from.Sub(h.from).Abs(); h.width == width && gap < 2*time.Second && time.Since(h.at) < 2*time.Second {
		return h.slots, nil
	}
	all, err := a.store.RunHistories(ctx, from, width)
	if err != nil {
		return nil, err
	}
	slots := make(map[int64][]web.RunSlot, len(all))
	for id, list := range all {
		for _, s := range list {
			slots[id] = append(slots[id], web.RunSlot(s))
		}
	}
	h.at, h.width, h.from, h.slots = time.Now(), width, from, slots
	return slots, nil
}

// Run implements web.Runs.
func (a *App) Run(ctx context.Context, id int64) (web.RunView, error) {
	d, err := a.store.RunDetail(ctx, id)
	if err != nil {
		return web.RunView{}, known(err)
	}
	v := web.RunView{
		RunRow: runRow(d.Run), Attempt: d.Attempt + 1, RetryAt: d.RetryAt, Log: logLines(d.Logs),
		Events: eventRows(d.Made[:min(len(d.Made), shownEvents)]),
		Inputs: eventRows(d.Received[:min(len(d.Received), shownEvents)]),
	}
	switch {
	case d.State != store.Failed:
	case d.Trigger == store.Check:
		v.CanRetry = true
	case d.Trigger == store.Receive:
		v.CanRetry = len(d.Received) > 0
	}
	return v, nil
}

// RetryRun implements web.Runs.
func (a *App) RetryRun(ctx context.Context, id int64) (int64, error) {
	run, err := a.engine.RetryRun(ctx, id)
	return run, refusal(err)
}

// refusal turns the reasons of the engine into words for the user.
func refusal(err error) error {
	switch {
	case errors.Is(err, engine.ErrDisabled):
		return refuse("This agent is disabled. Enable it first, or use a dry run.")
	case errors.Is(err, engine.ErrUnsupported):
		return refuse("Gwaihir has no code for this type of agent, so it cannot run.")
	case errors.Is(err, engine.ErrNoCheck):
		return refuse("This type of agent cannot run by itself: it waits for events or requests. Try a dry run.")
	case errors.Is(err, engine.ErrRunning), errors.Is(err, store.ErrExists):
		return refuse("This agent is running already, or about to.")
	case errors.Is(err, engine.ErrNoRetry):
		return refuse("This run cannot be tried again: it did not fail, or its events are gone.")
	}
	return known(err)
}

// Events implements web.Events.
func (a *App) Events(ctx context.Context, f web.EventFilter) (web.Paged[web.EventRow], error) {
	list, err := a.store.Events(ctx, store.EventFilter{Agent: f.Agent, Page: page(f.Page)})
	return web.Paged[web.EventRow]{Items: eventRows(list.Items), Older: list.Older, Newer: list.Newer}, known(err)
}

// Event implements web.Events.
func (a *App) Event(ctx context.Context, id int64) (web.EventView, error) {
	t, err := a.store.Trail(ctx, id)
	if err != nil {
		return web.EventView{}, known(err)
	}
	v := web.EventView{EventRow: eventRow(t.Event), Payload: decoded(t.Event.Payload), Expires: t.Event.ExpiresAt,
		Run: t.Event.RunID, TrailCut: t.Cut}
	if v.Run != 0 {
		if _, err := a.store.Run(ctx, v.Run); errors.Is(err, store.ErrNotFound) {
			v.Run = 0
		} else if err != nil {
			return v, err
		}
	}

	if n := len(t.Before); n > shownEvents {
		t.Before, v.TrailCut = t.Before[n-shownEvents:], true
	}
	// The trail comes without payloads. Read those that are shown.
	children := map[int64][]store.Event{}
	for _, e := range t.After {
		children[e.Parent] = append(children[e.Parent], e)
	}
	type step struct {
		id    int64
		depth int
	}
	var after []step
	var down func(id int64, depth int)
	down = func(id int64, depth int) {
		for _, e := range children[id] {
			if len(after) >= shownEvents {
				v.TrailCut = true
				return
			}
			after = append(after, step{e.ID, depth})
			down(e.ID, depth+1)
		}
	}
	down(id, 1)
	var ids []int64
	for _, e := range t.Before {
		ids = append(ids, e.ID)
	}
	for _, s := range after {
		ids = append(ids, s.id)
	}
	full, err := a.store.EventsByID(ctx, ids)
	if err != nil {
		return v, err
	}
	rows := map[int64]web.EventRow{}
	for _, e := range full {
		rows[e.ID] = eventRow(e)
	}
	for i, e := range t.Before {
		if r, ok := rows[e.ID]; ok {
			v.Before = append(v.Before, web.TrailStep{EventRow: r, Depth: len(t.Before) - i})
		}
	}
	for _, s := range after {
		if r, ok := rows[s.id]; ok {
			v.After = append(v.After, web.TrailStep{EventRow: r, Depth: s.depth})
		}
	}

	handled, err := a.store.RunsOfEvent(ctx, id)
	for _, r := range handled {
		v.Handled = append(v.Handled, runRow(r))
	}
	return v, err
}

// ReemitEvent implements web.Events.
func (a *App) ReemitEvent(ctx context.Context, id int64) (int64, error) {
	made, err := a.engine.Reemit(ctx, id)
	return made, known(err)
}
