package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/engine"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/liquid"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/store"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/web"
)

var states = map[store.State]web.AgentState{
	store.Working:     web.Working,
	store.Failing:     web.Failing,
	store.Disabled:    web.Disabled,
	store.Unsupported: web.Unsupported,
	store.New:         web.Waiting,
}

func agentRow(r store.AgentRow) web.AgentRow {
	out := web.AgentRow{
		ID: r.ID, Name: r.Name, Type: shortType(r.Type), State: states[r.State()], Since: r.FailingSince,
		Running: r.Running, Schedule: scheduleOf(r.Agent), LastRun: r.LastRun, Events24h: r.EventsToday,
		LastID: r.LastRunID, Error: r.LastError, Creates: true,
	}
	if _, info, ok := agent.Lookup(r.Type); ok {
		out.Creates = info.Creates
	}
	if !r.Disabled && !r.Placeholder {
		out.NextRun = r.NextRun
	}
	return out
}

// scheduleOf is an agent's schedule, "" for a type that has none.
func scheduleOf(a store.Agent) string {
	if _, info, ok := agent.Lookup(a.Type); ok && !info.Schedule {
		return ""
	}
	return a.Schedule
}

// Agents implements web.Agents.
func (a *App) Agents(ctx context.Context, f web.AgentFilter) ([]web.AgentRow, error) {
	rows, err := a.store.AgentsByID(ctx, nil)
	if err != nil {
		return nil, err
	}
	made, err := a.countEvents(ctx)
	if err != nil {
		return nil, err
	}
	var in map[int64][]store.Ref
	if f.Scenario != 0 {
		if in, err = a.store.Memberships(ctx); err != nil {
			return nil, err
		}
	}
	query := strings.ToLower(f.Query)
	var out []web.AgentRow
	for _, r := range rows {
		if !strings.Contains(strings.ToLower(r.Name), query) ||
			f.Scenario != 0 && !slices.ContainsFunc(in[r.ID], func(s store.Ref) bool { return s.ID == f.Scenario }) {
			continue
		}
		r.EventsToday = made[r.ID]
		out = append(out, agentRow(r))
	}
	return out, nil
}

// Memberships implements web.Agents.
func (a *App) Memberships(ctx context.Context) (map[int64][]web.Ref, error) {
	in, err := a.store.Memberships(ctx)
	out := make(map[int64][]web.Ref, len(in))
	for id, list := range in {
		out[id] = refs(list)
	}
	return out, err
}

// Links implements web.Agents.
func (a *App) Links(ctx context.Context) ([]web.Link, error) {
	events, controls, err := a.store.Links(ctx, 0)
	out := make([]web.Link, 0, len(events)+len(controls))
	for _, l := range events {
		out = append(out, web.Link{From: l.Source, To: l.Receiver})
	}
	for _, l := range controls {
		out = append(out, web.Link{From: l.Source, To: l.Receiver, Control: true})
	}
	return out, err
}

// eventCounts remembers the events of the last 24 hours for a moment: Home and
// the agent pages show them, and counting is slow.
type eventCounts struct {
	mu   sync.Mutex
	at   time.Time
	made map[int64]int
}

// runHistories remembers the runs of the last 24 hours in the same way.
type runHistories struct {
	mu    sync.Mutex
	at    time.Time
	width time.Duration
	from  time.Time
	slots map[int64][]web.RunSlot
}

func (a *App) countEvents(ctx context.Context) (map[int64]int, error) {
	a.counts.mu.Lock()
	defer a.counts.mu.Unlock()
	if time.Since(a.counts.at) < 2*time.Second {
		return a.counts.made, nil
	}
	made, err := a.store.EventCounts(ctx, time.Now().Add(-24*time.Hour))
	if err != nil {
		return nil, err
	}
	a.counts.at, a.counts.made = time.Now(), made
	return made, nil
}

// Agent implements web.Agents.
func (a *App) Agent(ctx context.Context, id int64) (web.AgentView, error) {
	d, err := a.store.AgentDetail(ctx, id)
	if err != nil {
		return web.AgentView{}, known(err)
	}
	all := []int64{id}
	for _, list := range [][]store.Ref{d.Sources, d.Receivers, d.Controls, d.ControlledBy} {
		all = append(all, refIDs(list)...)
	}
	list, err := a.store.AgentsByID(ctx, all)
	if err != nil {
		return web.AgentView{}, err
	}
	counts, err := a.countEvents(ctx)
	if err != nil {
		return web.AgentView{}, err
	}
	rows := map[int64]web.AgentRow{}
	for _, r := range list {
		r.EventsToday = counts[r.ID]
		rows[r.ID] = agentRow(r)
	}
	pick := func(list []store.Ref) []web.AgentRow {
		var out []web.AgentRow
		for _, r := range list {
			if row, ok := rows[r.ID]; ok {
				out = append(out, row)
			}
		}
		return out
	}
	self, ok := rows[id]
	if !ok {
		return web.AgentView{}, web.ErrNotFound
	}
	_, info, _ := agent.Lookup(d.Type)
	tags := map[int64]web.Colours{}
	for _, r := range d.Scenarios {
		s, err := a.store.Scenario(ctx, r.ID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return web.AgentView{}, err
		}
		tags[s.ID] = colours(s)
	}
	backlog, err := a.store.Backlog(ctx, []int64{id})
	if err != nil {
		return web.AgentView{}, err
	}
	v := web.AgentView{
		Tags: tags, Backlog: backlog[id],
		AgentRow: self, Info: info, Options: d.Options, KeepEvents: d.KeepFor, PropagateImmediately: d.Propagate,
		Created: d.CreatedAt, Updated: d.UpdatedAt, Scenarios: refs(d.Scenarios),
		Sources: pick(d.Sources), Receivers: pick(d.Receivers), Controllers: pick(d.ControlledBy), Controls: pick(d.Controls),
		Address: a.address(ctx, d.Agent), Hosts: hosts(d.Type, decoded(d.Options)),
	}
	if d.Placeholder {
		v.Info = agent.TypeInfo{}
		if d.Extra != "" && d.Extra != "{}" {
			v.Options = pretty(decoded(d.Extra))
		}
	}
	if d.Memory != "" && d.Memory != "{}" {
		v.MemorySize = len(d.Memory)
	}
	return v, nil
}

// address is the public path of a webhook or feed, or "".
func (a *App) address(ctx context.Context, x store.Agent) string {
	if x.Placeholder || !agentHasAddress(x.Type) {
		return ""
	}
	options := decoded(x.Options)
	key, format := options.Get("secret"), ""
	if shortType(x.Type) == "DataOutputAgent" {
		format = ".xml"
		list, _ := options.Get("secrets").([]any)
		if len(list) == 0 {
			return ""
		}
		key = list[0]
	}
	text := value.ToS(key)
	if strings.Contains(text, "{") {
		// The secret may be a template that names a credential.
		var failed error
		scope := &liquid.Scope{Now: a.now, Credential: func(name string) string {
			v, ok, err := a.credential(ctx, name)
			if err != nil || !ok {
				failed = errors.Join(err, errors.New("no such credential"))
			}
			return v
		}}
		out, err := liquid.RenderString(ctx, text, scope)
		if err != nil || failed != nil {
			return ""
		}
		text = out
	}
	if text == "" {
		return ""
	}
	return fmt.Sprintf("/users/%d/web_requests/%d/%s%s", adminID, x.ID, url.PathEscape(text), format)
}

// CountAgentEvents implements web.Agents.
func (a *App) CountAgentEvents(ctx context.Context, id int64) (int, error) {
	return a.store.CountEvents(ctx, id)
}

// RunAgent implements web.Agents.
func (a *App) RunAgent(ctx context.Context, id int64) (int64, error) {
	run, err := a.engine.RunNow(ctx, id)
	return run, refusal(err)
}

// SetAgentDisabled implements web.Agents.
func (a *App) SetAgentDisabled(ctx context.Context, id int64, disabled bool) error {
	x, err := a.store.Agent(ctx, id)
	if err != nil {
		return known(err)
	}
	if x.Placeholder {
		return refusal(engine.ErrUnsupported)
	}
	defer a.engine.Wake()
	return a.store.SetDisabled(ctx, []int64{id}, disabled, false)
}

// EnableSkipping implements web.Agents.
func (a *App) EnableSkipping(ctx context.Context, id int64) error {
	x, err := a.store.Agent(ctx, id)
	if err != nil {
		return known(err)
	}
	if x.Placeholder {
		return refusal(engine.ErrUnsupported)
	}
	defer a.engine.Wake()
	return a.store.SetDisabled(ctx, []int64{id}, false, true)
}

// DuplicateAgent implements web.Agents.
func (a *App) DuplicateAgent(ctx context.Context, id int64) (int64, error) {
	made, err := a.store.DuplicateAgent(ctx, id)
	return made, known(err)
}

// ClearMemory implements web.Agents.
func (a *App) ClearMemory(ctx context.Context, id int64) error {
	return known(a.store.SetMemory(ctx, id, ""))
}

// DeleteAgent implements web.Agents.
func (a *App) DeleteAgent(ctx context.Context, id int64) error {
	defer a.engine.Wake()
	return known(a.store.DeleteAgent(ctx, id))
}

// AgentForm implements web.Agents.
func (a *App) AgentForm(ctx context.Context, id int64) (web.AgentForm, error) {
	d, err := a.store.AgentDetail(ctx, id)
	if err != nil {
		return web.AgentForm{}, known(err)
	}
	return web.AgentForm{
		ID: d.ID, Type: shortType(d.Type), Name: d.Name, Schedule: scheduleOf(d.Agent), Disabled: d.Disabled,
		KeepEvents: d.KeepFor, PropagateImmediately: d.Propagate, Options: d.Options,
		Sources: refIDs(d.Sources), Receivers: refIDs(d.Receivers), Scenarios: refIDs(d.Scenarios),
	}, nil
}

// SaveAgent implements web.Agents.
func (a *App) SaveAgent(ctx context.Context, f web.AgentForm) (int64, error) {
	var x store.Agent
	if f.ID != 0 {
		var err error
		if x, err = a.store.Agent(ctx, f.ID); err != nil {
			return 0, known(err)
		}
		if x.Placeholder {
			return 0, refuse("Gwaihir has no code for this type of agent, so it cannot be edited. It is kept for export.")
		}
	}
	var problems []agent.Problem
	add := func(field, message string) {
		problems = append(problems, agent.Problem{Field: field, Message: message})
	}
	kind := f.Type
	if f.ID != 0 {
		kind = x.Type
	}
	_, info, ok := agent.Lookup(kind)
	if !ok {
		return 0, invalid("type", "Choose a type from the list.")
	}
	if x.Name = strings.TrimSpace(f.Name); x.Name == "" {
		add("name", "Enter a name.")
	}
	x.Schedule = "never"
	if info.Schedule && f.Schedule != "" {
		if !slices.ContainsFunc(web.Schedules, func(s web.Schedule) bool { return s.Name == f.Schedule }) {
			add("schedule", "Choose a schedule from the list.")
		}
		x.Schedule = f.Schedule
	}
	if f.KeepEvents < 0 {
		add("keep_events", "This cannot be less than nothing.")
	}
	x.Type, x.KeepFor, x.Propagate, x.Disabled = "Agents::"+info.Name, f.KeepEvents, f.PropagateImmediately, f.Disabled

	text, err := newOptions(kind, f.Options)
	if err != nil {
		add("options", sentence(err))
	} else {
		x.Options = text
		found, err := a.engine.Validate(kind, text)
		if err != nil {
			return 0, refusal(err)
		}
		problems = append(problems, found...)
	}
	r := store.Relations{Sources: f.Sources, Receivers: f.Receivers, Scenarios: f.Scenarios}
	// The form always sends the whole list, so none means none.
	for _, list := range []*[]int64{&r.Sources, &r.Receivers, &r.Scenarios} {
		if *list == nil {
			*list = []int64{}
		}
	}
	for _, l := range []struct {
		field string
		ids   []int64
	}{{"sources", r.Sources}, {"receivers", r.Receivers}} {
		if ok, err := a.exist(ctx, l.ids); err != nil {
			return 0, err
		} else if !ok {
			add(l.field, "One of these agents has been deleted. Reload the page.")
		}
	}
	for _, id := range r.Scenarios {
		if _, err := a.store.Scenario(ctx, id); errors.Is(err, store.ErrNotFound) {
			add("scenarios", "One of these scenarios has been deleted. Reload the page.")
		} else if err != nil {
			return 0, err
		}
	}
	if len(problems) > 0 {
		return 0, &web.FormError{Problems: problems}
	}
	defer a.engine.Wake()
	if f.ID == 0 {
		return a.store.CreateAgent(ctx, x, r)
	}
	return f.ID, known(a.store.UpdateAgent(ctx, x, r))
}

// newOptions checks that the text is a JSON object. A webhook or feed without a
// secret gets a random one here; otherwise the text stays as typed.
func newOptions(kind, text string) (string, error) {
	if strings.TrimSpace(text) == "" {
		text = "{}"
	}
	v, err := value.Decode([]byte(text))
	if err != nil {
		return "", fmt.Errorf("this is not valid JSON: %w", err)
	}
	m, ok := v.(*value.Map)
	if !ok {
		return "", errors.New("the options must be a JSON object, written in { }")
	}
	if _, filled := fillSecret(kind, m); filled {
		return pretty(m), nil
	}
	return text, nil
}

// exist reports whether every agent in the list is there.
func (a *App) exist(ctx context.Context, list []int64) (bool, error) {
	if len(list) == 0 {
		return true, nil
	}
	want := map[int64]bool{}
	for _, id := range list {
		want[id] = true
	}
	rows, err := a.store.AgentsByID(ctx, list)
	return len(rows) == len(want), err
}

// DryRun implements web.Agents.
func (a *App) DryRun(ctx context.Context, r web.DryRunRequest) (web.DryRunResult, error) {
	q := engine.DryRequest{Agent: r.Form.ID, Event: r.Event, EventID: r.EventID, Reuse: r.Reuse, CallModel: r.CallModel}
	if r.Form.Type != "" {
		q.Type, q.Name = r.Form.Type, strings.TrimSpace(r.Form.Name)
		text, err := newOptions(q.Type, r.Form.Options)
		if err != nil {
			return web.DryRunResult{}, invalid("options", "%s", sentence(err))
		}
		q.Options = text
	}
	res, err := a.engine.DryRun(ctx, q)
	if err != nil {
		return web.DryRunResult{}, refusal(err)
	}
	if len(res.Problems) > 0 {
		return web.DryRunResult{}, &web.FormError{Problems: res.Problems}
	}
	out := web.DryRunResult{
		Started: res.Started, Took: res.Took, HTTPStatus: res.Status, Matches: matches(res.Matches), Events: res.Events,
		Log: logLines(res.Logs), Memory: res.Memory, Error: res.Error, Reuse: res.Reuse,
	}
	for _, p := range res.Pages {
		if out.Fetched.IsZero() || p.Fetched.Before(out.Fetched) {
			out.Fetched = p.Fetched
		}
	}
	for _, m := range res.Mails {
		out.Would = append(out.Would, a.wouldMail(m))
	}
	for _, c := range res.Calls {
		var b strings.Builder
		_ = c.Header.Write(&b)
		if c.Body != "" {
			b.WriteString("\n" + c.Body)
		}
		out.Would = append(out.Would, web.WouldDo{Kind: "request", Summary: c.Method + " " + c.URL,
			Detail: strings.ReplaceAll(b.String(), "\r\n", "\n")})
	}
	if res.Response != nil {
		status := res.Response.Status
		if status == 0 {
			status = http.StatusOK
		}
		out.Log = append(out.Log, web.LogLine{At: res.Started.Add(res.Took), Level: agent.Info,
			Text: fmt.Sprintf("It would answer the request with %d: %s", status, clip(string(res.Response.Body), 2000))})
	}
	return out, nil
}

func (a *App) wouldMail(m agent.Mail) web.WouldDo {
	from := a.live.Load().mailFrom
	if len(m.To)+len(m.Cc)+len(m.Bcc) == 0 && from != "" {
		m.To = []string{from}
	}
	if m.From == "" {
		m.From = from
	}
	all := slices.Concat(m.To, m.Cc, m.Bcc)
	who := fmt.Sprintf("%d people", len(all))
	switch len(all) {
	case 0:
		who = "nobody, because no recipient is set"
	case 1:
		who = all[0]
	}
	var b strings.Builder
	for _, h := range []struct{ name, text string }{
		{"From", m.From}, {"Reply-To", m.ReplyTo}, {"To", strings.Join(m.To, ", ")}, {"Cc", strings.Join(m.Cc, ", ")},
		{"Bcc", strings.Join(m.Bcc, ", ")}, {"Subject", m.Subject},
	} {
		if h.text != "" {
			fmt.Fprintf(&b, "%s: %s\n", h.name, h.text)
		}
	}
	body := m.Text
	if body == "" {
		body = m.HTML
	}
	b.WriteString("\n" + body)
	return web.WouldDo{Kind: "mail", Summary: "Email to " + who + ": " + m.Subject, Detail: b.String()}
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "..."
	}
	return s
}

// WebRequest implements web.Public.
func (a *App) WebRequest(ctx context.Context, user, id int64, r *agent.WebRequest) (*agent.WebResponse, error) {
	if user != adminID {
		return nil, web.ErrNotFound
	}
	res, err := a.engine.Web(ctx, id, r)
	if err != nil {
		return nil, err
	}
	// The engine's and the agents' answer to an unknown agent or secret. The
	// web package then writes its own, so that all of them are the same.
	if res != nil && res.Status == http.StatusNotFound && string(res.Body) == "agent not found" {
		return nil, web.ErrNotFound
	}
	return res, nil
}
