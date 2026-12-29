package app

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/store"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/web"
)

const (
	homeAttention = 50
	homeEvents    = 10
	homeUpcoming  = 6
)

// Zone implements web.Overview.
func (a *App) Zone() *time.Location { return a.live.Load().location }

// Health implements web.Overview.
func (a *App) Health(ctx context.Context) error {
	if problem := a.engine.Health().Problem; problem != "" {
		return errors.New(problem)
	}
	return a.store.Ping(ctx)
}

var attentionKinds = map[store.Concern]web.AttentionKind{
	store.IsFailing:         web.NeedsFailing,
	store.MissingCredential: web.NeedsCredential,
	store.IsPlaceholder:     web.NeedsReplacement,
	store.IsQuiet:           web.NeedsLook,
}

// Home implements web.Overview.
func (a *App) Home(ctx context.Context) (web.Home, error) {
	h := web.Home{Notice: a.engine.Health().Problem}
	if h.Notice == "" {
		if _, err := a.box(false); err != nil && !errors.Is(err, errNoSecrets) {
			h.Notice = "Stored credentials cannot be used. " + sentence(err)
		}
	}
	rows, err := a.store.AgentsByID(ctx, nil)
	if err != nil {
		return h, err
	}
	made, err := a.countEvents(ctx)
	if err != nil {
		return h, err
	}
	for _, r := range rows {
		r.EventsToday = made[r.ID]
		h.Agents = append(h.Agents, agentRow(r))
	}
	if h.Links, err = a.Links(ctx); err != nil {
		return h, err
	}
	in, err := a.store.Memberships(ctx)
	if err != nil {
		return h, err
	}
	h.Scenarios = make(map[int64][]web.Ref, len(in))
	for id, list := range in {
		h.Scenarios[id] = refs(list)
	}

	needs, err := a.store.Attention(ctx, time.Now())
	if err != nil {
		return h, err
	}
	order := []web.AttentionKind{web.NeedsFailing, web.NeedsCredential, web.NeedsReplacement, web.NeedsLook}
	for _, n := range needs {
		h.Attention = append(h.Attention, web.Attention{Kind: attentionKinds[n.Concern], Agent: ref(n.Agent),
			Since: n.Since, Text: n.Detail, Run: n.Run})
	}
	slices.SortStableFunc(h.Attention, func(x, y web.Attention) int {
		return slices.Index(order, x.Kind) - slices.Index(order, y.Kind)
	})
	h.Attention = h.Attention[:min(len(h.Attention), homeAttention)]

	latest, err := a.store.Events(ctx, store.EventFilter{Page: store.Page{Limit: homeEvents}})
	if err != nil {
		return h, err
	}
	h.Latest = eventRows(latest.Items)

	next, err := a.store.Upcoming(ctx, homeUpcoming)
	if err != nil {
		return h, err
	}
	for _, u := range next {
		h.Upcoming = append(h.Upcoming, web.Upcoming{Agent: ref(u.Agent), At: u.At})
	}
	return h, nil
}

func ref(r store.Ref) web.Ref { return web.Ref{ID: r.ID, Name: r.Name} }

func refs(list []store.Ref) []web.Ref {
	var out []web.Ref
	for _, r := range list {
		out = append(out, ref(r))
	}
	return out
}

func refIDs(list []store.Ref) []int64 {
	out := []int64{}
	for _, r := range list {
		out = append(out, r.ID)
	}
	return out
}

func eventRow(e store.Event) web.EventRow {
	return web.EventRow{ID: e.ID, Agent: web.Ref{ID: e.AgentID, Name: e.AgentName}, Kind: shortType(e.AgentType), At: e.CreatedAt, Summary: web.Summarize(decoded(e.Payload))}
}

func eventRows(list []store.Event) []web.EventRow {
	var out []web.EventRow
	for _, e := range list {
		out = append(out, eventRow(e))
	}
	return out
}

// decoded reads a stored JSON object. What cannot be read shows as empty.
func decoded(text string) *value.Map {
	m := value.NewMap()
	if text != "" {
		if err := m.UnmarshalJSON([]byte(text)); err != nil {
			return value.NewMap()
		}
	}
	return m
}
