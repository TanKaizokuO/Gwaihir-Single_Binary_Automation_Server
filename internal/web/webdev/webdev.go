// Package webdev is a web.Backend in memory with invented data. It is only for
// looking at the screens: nothing is stored, fetched or sent.
package webdev

import (
	"cmp"
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/web"
)

// The sample account.
const (
	UserName   = "admin"
	Password   = "sample-password"
	SetupToken = "sample-setup-token"
)

// Options chooses the sample data.
type Options struct {
	Events     int // old events to invent
	NeedsSetup bool
	Empty      bool
	Sample     string // another set of agents, one of Samples
}

type sampleAgent struct {
	web.AgentView
	sources []int64
	runs    []int64 // oldest first
}

type sampleRun struct {
	web.RunView
	made, inputs []int64
	ends         time.Time // set while it pretends to run
}

type sampleEvent struct {
	id, agent, run int64
	at             time.Time
	payload        *value.Map
	causes         []int64
	effects        []int64
}

// Backend holds the sample data.
type Backend struct {
	mu        sync.Mutex
	user      web.User
	password  string
	sessions  map[string]time.Time
	agents    map[int64]*sampleAgent
	runs      map[int64]*sampleRun
	events    []*sampleEvent // by id, oldest first
	scenarios map[int64]*web.ScenarioView
	creds     map[string]time.Time
	settings  web.SettingsView
	lastID    int64
	reports   map[string]web.ImportReport
}

var _ web.Backend = (*Backend)(nil)

// New invents the data.
func New(o Options) *Backend {
	b := &Backend{
		sessions:  map[string]time.Time{},
		agents:    map[int64]*sampleAgent{},
		runs:      map[int64]*sampleRun{},
		scenarios: map[int64]*web.ScenarioView{},
		creds:     map[string]time.Time{},
		reports:   map[string]web.ImportReport{},
		settings: web.SettingsView{
			Mail:             web.MailSettings{Host: "mail.example.com", Port: 587, Security: "starttls", User: "alerts", HasPassword: true, From: "alerts@example.com"},
			BaseURL:          "http://127.0.0.1:3000",
			AllowedAddresses: []string{"192.168.1.20/32"},
			KeepRuns:         30 * 24 * time.Hour,
			KeepEvents:       30 * 24 * time.Hour,
			Fixed:            map[string]string{"base_url": "GWAIHIR_BASE_URL"},
		},
	}
	if !o.NeedsSetup {
		b.user, b.password = web.User{ID: 1, Name: UserName}, Password
	}
	if fill := samples[o.Sample]; fill != nil {
		fill(b)
	} else if !o.Empty {
		b.fill(o.Events)
	}
	return b
}

func (b *Backend) nextID() int64 { b.lastID++; return b.lastID }

func (b *Backend) agent(id int64) (*sampleAgent, error) {
	a, ok := b.agents[id]
	if !ok {
		return nil, fmt.Errorf("agent %d: %w", id, web.ErrNotFound)
	}
	return a, nil
}

func (b *Backend) event(id int64) (*sampleEvent, error) {
	i, ok := slices.BinarySearchFunc(b.events, id, func(e *sampleEvent, id int64) int { return cmp.Compare(e.id, id) })
	if !ok {
		return nil, fmt.Errorf("event %d: %w", id, web.ErrNotFound)
	}
	return b.events[i], nil
}

// ---- Accounts ----

// NeedsSetup implements web.Accounts.
func (b *Backend) NeedsSetup(context.Context) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.user.ID == 0, nil
}

// SetupTokenValid implements web.Accounts.
func (b *Backend) SetupTokenValid(_ context.Context, token string) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.user.ID == 0 && subtle.ConstantTimeCompare([]byte(token), []byte(SetupToken)) == 1, nil
}

// CreateAdmin implements web.Accounts.
func (b *Backend) CreateAdmin(ctx context.Context, token, name, password string) (web.User, error) {
	if ok, _ := b.SetupTokenValid(ctx, token); !ok {
		return web.User{}, web.ErrNotFound
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.user, b.password = web.User{ID: 1, Name: name}, password
	return b.user, nil
}

// CheckPassword implements web.Accounts.
func (b *Backend) CheckPassword(_ context.Context, name, password string) (web.User, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.user.ID == 0 || name != b.user.Name || password != b.password {
		return web.User{}, web.ErrNotFound
	}
	return b.user, nil
}

// ChangePassword implements web.Accounts.
func (b *Backend) ChangePassword(_ context.Context, _ int64, current, next, keep string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if current != b.password {
		return invalid("current", "This is not your current password.")
	}
	b.password = next
	for h := range b.sessions {
		if h != keep {
			delete(b.sessions, h)
		}
	}
	return nil
}

// SaveSession implements web.Accounts.
func (b *Backend) SaveSession(_ context.Context, hash string, _ int64, expires time.Time) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sessions[hash] = expires
	return nil
}

// SessionUser implements web.Accounts.
func (b *Backend) SessionUser(_ context.Context, hash string) (web.User, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if t, ok := b.sessions[hash]; !ok || time.Now().After(t) {
		return web.User{}, web.ErrNotFound
	}
	return b.user, nil
}

// DeleteSession implements web.Accounts.
func (b *Backend) DeleteSession(_ context.Context, hash string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.sessions, hash)
	return nil
}

func invalid(field, message string) error {
	return &web.FormError{Problems: []agent.Problem{{Field: field, Message: message}}}
}

func refuse(format string, args ...any) error {
	return &web.UserError{Message: fmt.Sprintf(format, args...)}
}

// ---- Overview ----

// Zone implements web.Overview.
func (b *Backend) Zone() *time.Location { return time.Local }

// Health implements web.Overview.
func (b *Backend) Health(context.Context) error { return nil }

// links lists every link between the agents.
func (b *Backend) links() []web.Link {
	var out []web.Link
	for _, a := range b.sorted() {
		for _, from := range a.sources {
			out = append(out, web.Link{From: from, To: a.ID})
		}
		for _, to := range a.Controls {
			out = append(out, web.Link{From: a.ID, To: to.ID, Control: true})
		}
	}
	return out
}

// Links implements web.Agents.
func (b *Backend) Links(context.Context) ([]web.Link, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.links(), nil
}

// Home implements web.Overview.
func (b *Backend) Home(context.Context) (web.Home, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.settle()
	h := web.Home{Links: b.links(), Scenarios: map[int64][]web.Ref{}}
	for _, a := range b.sorted() {
		h.Agents = append(h.Agents, a.AgentRow)
		h.Scenarios[a.ID] = a.Scenarios
		ref := web.Ref{ID: a.ID, Name: a.Name}
		switch a.State {
		case web.Working:
			if a.Name == "Conference deadlines" {
				h.Attention = append(h.Attention, web.Attention{Kind: web.NeedsLook, Agent: ref, Since: time.Now().Add(-19 * 24 * time.Hour),
					Text: "It used to find something about every 3 days. The page may have changed."})
			}
		case web.Failing:
			at := web.Attention{Kind: web.NeedsFailing, Agent: ref, Since: a.Since}
			if n := len(a.runs); n > 0 {
				at.Run = a.runs[n-1]
				at.Text = b.runs[at.Run].Error
			}
			h.Attention = append(h.Attention, at)
		case web.Unsupported:
			h.Attention = append(h.Attention, web.Attention{Kind: web.NeedsReplacement, Agent: ref, Text: a.Type + " does nothing here."})
		}
		if strings.Contains(a.Options, "ntfy_token") && b.creds["ntfy_token"].IsZero() {
			h.Attention = append(h.Attention, web.Attention{Kind: web.NeedsCredential, Agent: ref, Text: "The options use “ntfy_token”, which has no value yet."})
		}
		if !a.NextRun.IsZero() {
			h.Upcoming = append(h.Upcoming, web.Upcoming{Agent: ref, At: a.NextRun})
		}
	}
	order := map[web.AttentionKind]int{web.NeedsFailing: 0, web.NeedsCredential: 1, web.NeedsReplacement: 2, web.NeedsLook: 3}
	slices.SortStableFunc(h.Attention, func(x, y web.Attention) int { return order[x.Kind] - order[y.Kind] })
	slices.SortFunc(h.Upcoming, func(x, y web.Upcoming) int { return x.At.Compare(y.At) })
	h.Upcoming = h.Upcoming[:min(6, len(h.Upcoming))]
	for i := len(b.events) - 1; i >= 0 && len(h.Latest) < 10; i-- {
		h.Latest = append(h.Latest, b.row(b.events[i]))
	}
	return h, nil
}

// ---- Agents ----

func (b *Backend) sorted() []*sampleAgent {
	all := make([]*sampleAgent, 0, len(b.agents))
	for _, a := range b.agents {
		all = append(all, a)
	}
	slices.SortFunc(all, func(x, y *sampleAgent) int {
		return cmp.Or(strings.Compare(strings.ToLower(x.Name), strings.ToLower(y.Name)), cmp.Compare(x.ID, y.ID))
	})
	return all
}

// Memberships implements web.Agents.
func (b *Backend) Memberships(context.Context) (map[int64][]web.Ref, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := map[int64][]web.Ref{}
	for id, a := range b.agents {
		if len(a.Scenarios) > 0 {
			out[id] = slices.Clone(a.Scenarios)
		}
	}
	return out, nil
}

// Agents implements web.Agents.
func (b *Backend) Agents(_ context.Context, f web.AgentFilter) ([]web.AgentRow, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.settle()
	var rows []web.AgentRow
	for _, a := range b.sorted() {
		if f.Query != "" && !strings.Contains(strings.ToLower(a.Name), strings.ToLower(f.Query)) {
			continue
		}
		if f.Scenario > 0 && !slices.ContainsFunc(a.Scenarios, func(r web.Ref) bool { return r.ID == f.Scenario }) {
			continue
		}
		rows = append(rows, a.AgentRow)
	}
	return rows, nil
}

// Agent implements web.Agents.
func (b *Backend) Agent(_ context.Context, id int64) (web.AgentView, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.settle()
	a, err := b.agent(id)
	if err != nil {
		return web.AgentView{}, err
	}
	v := a.AgentView
	v.Tags = map[int64]web.Colours{}
	for _, r := range v.Scenarios {
		if s := b.scenarios[r.ID]; s != nil {
			v.Tags[r.ID] = s.Colours
		}
	}
	for _, other := range b.sorted() {
		if slices.Contains(a.sources, other.ID) {
			v.Sources = append(v.Sources, other.AgentRow)
		}
		if slices.Contains(other.sources, id) {
			v.Receivers = append(v.Receivers, other.AgentRow)
		}
	}
	return v, nil
}

// CountAgentEvents implements web.Agents.
func (b *Backend) CountAgentEvents(_ context.Context, id int64) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, e := range b.events {
		if e.agent == id {
			n++
		}
	}
	return n, nil
}

// RunAgent implements web.Agents. The run pretends to take three seconds.
func (b *Backend) RunAgent(_ context.Context, id int64) (int64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.settle()
	a, err := b.agent(id)
	switch {
	case err != nil:
		return 0, err
	case a.State == web.Disabled || a.State == web.Unsupported:
		return 0, refuse("“%s” is disabled. Enable it first, or use a dry run.", a.Name)
	case a.Running:
		return 0, refuse("“%s” is running already.", a.Name)
	}
	return b.start(a, "check"), nil
}

func (b *Backend) start(a *sampleAgent, trigger string) int64 {
	now := time.Now()
	r := &sampleRun{ends: now.Add(3 * time.Second)}
	r.RunRow = web.RunRow{ID: b.nextID(), Agent: web.Ref{ID: a.ID, Name: a.Name}, Kind: a.Type, Status: web.RunRunning, Trigger: trigger, Queued: now, Started: now}
	r.Attempt = 1
	r.Log = []web.LogLine{{At: now, Level: agent.Info, Text: "Started by hand"}}
	b.runs[r.ID] = r
	a.runs = append(a.runs, r.ID)
	a.Running = true
	return r.ID
}

// settle finishes the runs whose time is over.
func (b *Backend) settle() {
	now := time.Now()
	for _, r := range b.runs {
		if r.ends.IsZero() || now.Before(r.ends) {
			continue
		}
		r.Took, r.ends = r.ends.Sub(r.Started), time.Time{}
		r.Status, r.HTTPStatus = web.RunOK, 200
		r.Log = append(r.Log, web.LogLine{At: now, Level: agent.Info, Text: "GET https://example.com/ answered 200"},
			web.LogLine{At: now, Level: agent.Info, Text: "Nothing new"})
		if a := b.agents[r.Agent.ID]; a != nil {
			a.Running, a.LastRun, a.State = false, now, web.Working
		}
	}
	for _, a := range b.agents {
		a.Creates, a.LastID, a.Error = a.Info.Creates || a.Info.Name == "", 0, ""
		for _, id := range slices.Backward(a.runs) {
			if r := b.runs[id]; r.Status != web.RunRunning {
				a.LastID, a.Error = r.ID, r.Error
				break
			}
		}
	}
}

// SetAgentDisabled implements web.Agents.
func (b *Backend) SetAgentDisabled(_ context.Context, id int64, disabled bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	a, err := b.agent(id)
	if err != nil {
		return err
	}
	b.disable(a, disabled)
	return nil
}

// EnableSkipping implements web.Agents.
func (b *Backend) EnableSkipping(ctx context.Context, id int64) error {
	b.mu.Lock()
	if a, err := b.agent(id); err == nil {
		a.Backlog = 0
	}
	b.mu.Unlock()
	return b.SetAgentDisabled(ctx, id, false)
}

func (b *Backend) disable(a *sampleAgent, disabled bool) {
	switch {
	case a.State == web.Unsupported:
	case disabled:
		a.State, a.NextRun = web.Disabled, time.Time{}
	case a.State == web.Disabled:
		a.State = web.Waiting
		if len(a.runs) > 0 {
			a.State = web.Working
		}
		if a.Schedule != "" {
			a.NextRun = time.Now().Add(10 * time.Minute)
		}
	}
}

// DuplicateAgent implements web.Agents.
func (b *Backend) DuplicateAgent(_ context.Context, id int64) (int64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	a, err := b.agent(id)
	if err != nil {
		return 0, err
	}
	c := *a
	c.ID, c.Name, c.State, c.runs = b.nextID(), a.Name+" (copy)", web.Disabled, nil
	c.LastRun, c.NextRun, c.Events24h, c.MemorySize, c.Running = time.Time{}, time.Time{}, 0, 0, false
	c.Created, c.Updated = time.Now(), time.Now()
	c.sources = slices.Clone(a.sources)
	b.agents[c.ID] = &c
	return c.ID, nil
}

// ClearMemory implements web.Agents.
func (b *Backend) ClearMemory(_ context.Context, id int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	a, err := b.agent(id)
	if err == nil {
		a.MemorySize = 0
	}
	return err
}

// DeleteAgent implements web.Agents.
func (b *Backend) DeleteAgent(_ context.Context, id int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	a, err := b.agent(id)
	if err != nil {
		return err
	}
	b.remove(a)
	return nil
}

func (b *Backend) remove(a *sampleAgent) {
	for _, r := range a.runs {
		delete(b.runs, r)
	}
	b.events = slices.DeleteFunc(b.events, func(e *sampleEvent) bool { return e.agent == a.ID })
	delete(b.agents, a.ID)
}

// AgentForm implements web.Agents.
func (b *Backend) AgentForm(_ context.Context, id int64) (web.AgentForm, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	a, err := b.agent(id)
	if err != nil {
		return web.AgentForm{}, err
	}
	f := web.AgentForm{
		ID: a.ID, Type: a.Type, Name: a.Name, Schedule: a.Schedule, Disabled: a.State == web.Disabled,
		KeepEvents: a.KeepEvents, PropagateImmediately: a.PropagateImmediately, Options: a.Options,
		Sources: slices.Clone(a.sources),
	}
	for _, other := range b.sorted() {
		if slices.Contains(other.sources, id) {
			f.Receivers = append(f.Receivers, other.ID)
		}
	}
	for _, s := range a.Scenarios {
		f.Scenarios = append(f.Scenarios, s.ID)
	}
	return f, nil
}

func checkOptions(src string) error {
	v, err := value.Decode([]byte(src))
	if err != nil {
		return invalid("options", "This is not valid JSON: "+err.Error())
	}
	if _, ok := v.(*value.Map); !ok {
		return invalid("options", "The options must be a JSON object, written in { }.")
	}
	return nil
}

// SaveAgent implements web.Agents.
func (b *Backend) SaveAgent(_ context.Context, f web.AgentForm) (int64, error) {
	if strings.TrimSpace(f.Name) == "" {
		return 0, invalid("name", "Enter a name.")
	}
	if err := checkOptions(f.Options); err != nil {
		return 0, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	a := &sampleAgent{}
	if f.ID != 0 {
		var err error
		if a, err = b.agent(f.ID); err != nil {
			return 0, err
		}
	} else {
		a.ID, a.Type, a.State, a.Created = b.nextID(), f.Type, web.Waiting, time.Now()
		a.Info = sampleInfo(f.Type)
		b.agents[a.ID] = a
	}
	a.Name, a.Schedule, a.Options, a.Updated = f.Name, f.Schedule, f.Options, time.Now()
	a.KeepEvents, a.PropagateImmediately = f.KeepEvents, f.PropagateImmediately
	a.sources = slices.Clone(f.Sources)
	for _, other := range b.agents {
		if other.ID == a.ID {
			continue
		}
		had, want := slices.Contains(other.sources, a.ID), slices.Contains(f.Receivers, other.ID)
		if want && !had {
			other.sources = append(other.sources, a.ID)
		} else if had && !want {
			other.sources = slices.DeleteFunc(other.sources, func(id int64) bool { return id == a.ID })
		}
	}
	a.Scenarios = nil
	for _, id := range f.Scenarios {
		if s := b.scenarios[id]; s != nil {
			a.Scenarios = append(a.Scenarios, web.Ref{ID: id, Name: s.Name})
		}
	}
	if f.ID == 0 || f.Disabled != (a.State == web.Disabled) {
		b.disable(a, f.Disabled)
	}
	return a.ID, nil
}

// DryRun implements web.Agents with a fixed answer that depends on the type.
func (b *Backend) DryRun(_ context.Context, r web.DryRunRequest) (web.DryRunResult, error) {
	kind, opts := r.Form.Type, r.Form.Options
	if kind == "" {
		b.mu.Lock()
		a, err := b.agent(r.Form.ID)
		if err != nil {
			b.mu.Unlock()
			return web.DryRunResult{}, err
		}
		kind, opts = a.Type, a.Options
		b.mu.Unlock()
	}
	if err := checkOptions(opts); err != nil {
		return web.DryRunResult{}, err
	}
	now := time.Now()
	res := web.DryRunResult{Started: now, Took: 412 * time.Millisecond}
	log := func(l agent.Level, text string) {
		res.Log = append(res.Log, web.LogLine{At: now, Level: l, Text: text})
	}
	switch kind {
	case "WebsiteAgent", "RssAgent":
		res.HTTPStatus, res.Reuse, res.Fetched = 200, "sample-page", now
		if r.Reuse != "" {
			res.Fetched, res.Took = now.Add(-time.Minute), 9*time.Millisecond
			log(agent.Info, "Used the page fetched a minute ago")
		} else {
			log(agent.Info, "GET https://jobs.example.com/internships answered 200 (48.2 kB)")
		}
		if strings.Contains(opts, "broken") {
			res.Matches = []web.Match{{Name: "title", Count: 3}, {Name: "url", Count: 2}}
			res.Error = "title matched 3, url matched 2"
			log(agent.Error, res.Error)
			return res, nil
		}
		res.Matches = []web.Match{{Name: "title", Count: 2}, {Name: "url", Count: 2}}
		for i := range 2 {
			res.Events = append(res.Events, jobPayload(i))
		}
		res.Memory = `{"seen": ["9f2c", "41ab"]}`
	case "PostAgent":
		res.Would = []web.WouldDo{{Kind: "request", Summary: "POST https://push.example.com/alerts",
			Detail: "Content-Type: application/json\n\n{\"title\": \"Price dropped\", \"message\": \"Two-person tent is now 129.00\"}"}}
		log(agent.Info, "Held back a POST request")
	case "EmailAgent", "EmailDigestAgent":
		res.Would = []web.WouldDo{{Kind: "mail", Summary: "Email to me@example.com: Your morning digest",
			Detail: "To: me@example.com\nSubject: Your morning digest\n\n3 stories today."}}
		log(agent.Info, "Held back 1 email")
	default:
		log(agent.Info, "Handled the newest event it received")
		res.Events = []*value.Map{value.NewMap("title", "Two-person tent", "price", "129.00", "message", "The price is under 150")}
	}
	return res, nil
}

// ---- Runs ----

// window cuts one page out of a list that is sorted by id, oldest first.
func window[T any](all []T, id func(T) int64, p web.Page) (rows []T, older, newer bool) {
	at := func(limit int64) int {
		i, _ := slices.BinarySearchFunc(all, limit, func(x T, id2 int64) int { return cmp.Compare(id(x), id2) })
		return i
	}
	lo, hi := max(0, len(all)-p.Limit), len(all)
	switch {
	case p.Before > 0:
		hi = at(p.Before)
		lo = max(0, hi-p.Limit)
	case p.After > 0:
		lo = at(p.After + 1)
		hi = min(len(all), lo+p.Limit)
	}
	rows = slices.Clone(all[lo:hi])
	slices.Reverse(rows)
	return rows, lo > 0, hi < len(all)
}

// AgentRuns implements web.Runs.
func (b *Backend) AgentRuns(_ context.Context, id int64, p web.Page) (web.Paged[web.RunRow], error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.settle()
	var out web.Paged[web.RunRow]
	a, err := b.agent(id)
	if err != nil {
		return out, err
	}
	ids, older, newer := window(a.runs, func(id int64) int64 { return id }, p)
	for _, id := range ids {
		out.Items = append(out.Items, b.runs[id].RunRow)
	}
	out.Older, out.Newer = older, newer
	return out, nil
}

// RunHistory implements web.Runs.
func (b *Backend) RunHistory(_ context.Context, id int64, from time.Time, width time.Duration) ([]web.RunSlot, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	a, err := b.agent(id)
	if err != nil {
		return nil, err
	}
	return b.history(a, from, width), nil
}

// RunHistories implements web.Runs.
func (b *Backend) RunHistories(_ context.Context, from time.Time, width time.Duration) (map[int64][]web.RunSlot, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := map[int64][]web.RunSlot{}
	for id, a := range b.agents {
		if slots := b.history(a, from, width); len(slots) > 0 {
			out[id] = slots
		}
	}
	return out, nil
}

func (b *Backend) history(a *sampleAgent, from time.Time, width time.Duration) []web.RunSlot {
	var out []web.RunSlot
	for _, id := range a.runs {
		r := b.runs[id]
		if r.Started.Before(from) || r.Status == web.RunRunning {
			continue
		}
		slot := int(r.Started.Sub(from) / width)
		if n := len(out); n == 0 || out[n-1].Slot != slot {
			out = append(out, web.RunSlot{Slot: slot})
		}
		x := &out[len(out)-1]
		x.Runs++
		x.Created += r.Created
		if r.Status == web.RunFailed {
			x.Failed++
		}
	}
	return out
}

// Run implements web.Runs.
func (b *Backend) Run(_ context.Context, id int64) (web.RunView, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.settle()
	r, ok := b.runs[id]
	if !ok {
		return web.RunView{}, web.ErrNotFound
	}
	v := r.RunView
	v.Events, v.Inputs = b.rows(r.made), b.rows(r.inputs)
	return v, nil
}

// RetryRun implements web.Runs.
func (b *Backend) RetryRun(_ context.Context, id int64) (int64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.settle()
	r, ok := b.runs[id]
	if !ok {
		return 0, web.ErrNotFound
	}
	a, err := b.agent(r.Agent.ID)
	if err != nil {
		return 0, err
	}
	if a.Running {
		return 0, refuse("“%s” is running already.", a.Name)
	}
	r.CanRetry = false
	return b.start(a, r.Trigger), nil
}

// ---- Events ----

func (b *Backend) row(e *sampleEvent) web.EventRow {
	r := web.EventRow{ID: e.id, Agent: web.Ref{ID: e.agent}, At: e.at, Summary: web.Summarize(e.payload)}
	if a := b.agents[e.agent]; a != nil {
		r.Agent.Name, r.Kind = a.Name, a.Type
	}
	return r
}

func (b *Backend) rows(ids []int64) []web.EventRow {
	var rows []web.EventRow
	for _, id := range ids {
		if e, err := b.event(id); err == nil {
			rows = append(rows, b.row(e))
		}
	}
	return rows
}

// Events implements web.Events.
func (b *Backend) Events(_ context.Context, f web.EventFilter) (web.Paged[web.EventRow], error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	all := b.events
	if f.Agent > 0 {
		all = nil
		for _, e := range b.events {
			if e.agent == f.Agent {
				all = append(all, e)
			}
		}
	}
	var out web.Paged[web.EventRow]
	page, older, newer := window(all, func(e *sampleEvent) int64 { return e.id }, f.Page)
	for _, e := range page {
		out.Items = append(out.Items, b.row(e))
	}
	out.Older, out.Newer = older, newer
	return out, nil
}

// Event implements web.Events.
func (b *Backend) Event(_ context.Context, id int64) (web.EventView, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e, err := b.event(id)
	if err != nil {
		return web.EventView{}, err
	}
	v := web.EventView{EventRow: b.row(e), Payload: e.payload, Run: e.run, Expires: e.at.Add(30 * 24 * time.Hour)}
	var up, down func(e *sampleEvent, depth int)
	up = func(e *sampleEvent, depth int) {
		for _, id := range e.causes {
			if c, err := b.event(id); err == nil && depth < 50 {
				up(c, depth+1)
				v.Before = append(v.Before, web.TrailStep{EventRow: b.row(c), Depth: depth})
			}
		}
	}
	down = func(e *sampleEvent, depth int) {
		for _, id := range e.effects {
			if c, err := b.event(id); err == nil && depth < 50 {
				v.After = append(v.After, web.TrailStep{EventRow: b.row(c), Depth: depth})
				down(c, depth+1)
			}
		}
	}
	up(e, 1)
	down(e, 1)
	for _, r := range b.runs {
		if slices.Contains(r.inputs, id) {
			v.Handled = append(v.Handled, r.RunRow)
		}
	}
	slices.SortFunc(v.Handled, func(x, y web.RunRow) int { return cmp.Compare(x.ID, y.ID) })
	return v, nil
}

// ReemitEvent implements web.Events.
func (b *Backend) ReemitEvent(_ context.Context, id int64) (int64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e, err := b.event(id)
	if err != nil {
		return 0, err
	}
	return b.emit(e.agent, 0, time.Now(), e.payload).id, nil
}

// ---- Scenarios ----

func (b *Backend) scenario(id int64) (*web.ScenarioView, error) {
	b.settle()
	s, ok := b.scenarios[id]
	if !ok {
		return nil, web.ErrNotFound
	}
	s.Members, s.Links = nil, nil
	s.Agents, s.Enabled, s.Failing, s.Unsupported = 0, 0, 0, 0
	in := map[int64]bool{}
	for _, a := range b.sorted() {
		if !slices.ContainsFunc(a.Scenarios, func(r web.Ref) bool { return r.ID == id }) {
			continue
		}
		in[a.ID] = true
		s.Members = append(s.Members, a.AgentRow)
		s.Agents++
		switch a.State {
		case web.Unsupported:
			s.Unsupported++
		case web.Failing:
			s.Failing++
			s.Enabled++
		case web.Working, web.Waiting:
			s.Enabled++
		}
	}
	for _, m := range s.Members {
		for _, from := range b.agents[m.ID].sources {
			if in[from] {
				s.Links = append(s.Links, web.Link{From: from, To: m.ID})
			}
		}
	}
	return s, nil
}

// Scenarios implements web.Scenarios.
func (b *Backend) Scenarios(context.Context) ([]web.ScenarioRow, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var rows []web.ScenarioRow
	for id := range b.scenarios {
		s, _ := b.scenario(id)
		rows = append(rows, s.ScenarioRow)
	}
	slices.SortFunc(rows, func(x, y web.ScenarioRow) int { return strings.Compare(x.Name, y.Name) })
	return rows, nil
}

// Scenario implements web.Scenarios.
func (b *Backend) Scenario(_ context.Context, id int64) (web.ScenarioView, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s, err := b.scenario(id)
	if err != nil {
		return web.ScenarioView{}, err
	}
	return *s, nil
}

// SaveScenario implements web.Scenarios.
func (b *Backend) SaveScenario(_ context.Context, f web.ScenarioForm) (int64, error) {
	if strings.TrimSpace(f.Name) == "" {
		return 0, invalid("name", "Enter a name.")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if f.ID == 0 {
		f.ID = b.nextID()
		b.scenarios[f.ID] = &web.ScenarioView{ScenarioRow: web.ScenarioRow{ID: f.ID, Created: time.Now()}}
	}
	s, err := b.scenario(f.ID)
	if err != nil {
		return 0, err
	}
	s.Name, s.Description, s.Updated = f.Name, f.Description, time.Now()
	for _, a := range b.agents {
		a.Scenarios = slices.DeleteFunc(slices.Clone(a.Scenarios), func(r web.Ref) bool { return r.ID == f.ID })
		if slices.Contains(f.Agents, a.ID) {
			a.Scenarios = append(a.Scenarios, web.Ref{ID: f.ID, Name: f.Name})
		}
	}
	return f.ID, nil
}

// DeleteScenario implements web.Scenarios.
func (b *Backend) DeleteScenario(_ context.Context, id int64, withAgents bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	s, err := b.scenario(id)
	if err != nil {
		return err
	}
	for _, m := range s.Members {
		a := b.agents[m.ID]
		if withAgents && len(a.Scenarios) == 1 {
			b.remove(a)
			continue
		}
		a.Scenarios = slices.DeleteFunc(slices.Clone(a.Scenarios), func(r web.Ref) bool { return r.ID == id })
	}
	delete(b.scenarios, id)
	return nil
}

// SetScenarioDisabled implements web.Scenarios.
func (b *Backend) SetScenarioDisabled(_ context.Context, id int64, disabled bool) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s, err := b.scenario(id)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, m := range s.Members {
		if m.State != web.Unsupported && disabled != (m.State == web.Disabled) {
			b.disable(b.agents[m.ID], disabled)
			n++
		}
	}
	return n, nil
}

// EnableScenarioSkipping implements web.Scenarios.
func (b *Backend) EnableScenarioSkipping(ctx context.Context, id int64) (int, error) {
	return b.SetScenarioDisabled(ctx, id, false)
}

// ExportScenario implements web.Scenarios.
func (b *Backend) ExportScenario(_ context.Context, id int64) (web.Export, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s, err := b.scenario(id)
	if err != nil {
		return web.Export{}, err
	}
	type entry struct {
		Type    string          `json:"type"`
		Name    string          `json:"name"`
		Options json.RawMessage `json:"options"`
	}
	var agents []entry
	for _, m := range s.Members {
		agents = append(agents, entry{"Agents::" + m.Type, m.Name, json.RawMessage(b.agents[m.ID].Options)})
	}
	out, err := json.MarshalIndent(map[string]any{"schema_version": 1, "name": s.Name, "description": s.Description, "agents": agents}, "", "  ")
	return web.Export{Filename: "scenario.json", JSON: out,
		Warnings: []string{"“Push to phone” holds what looks like a secret in “headers”."}}, err
}

// CheckImport implements web.Scenarios. Any JSON object gives the same report.
func (b *Backend) CheckImport(_ context.Context, src web.ImportSource) (web.ImportReport, error) {
	if src.URL == "" {
		if v, err := value.Decode(src.JSON); err != nil || agent.Map(v) == nil {
			return web.ImportReport{}, invalid("file", "This is not a Huginn scenario: it must be a JSON file with a list of agents.")
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	r := web.ImportReport{
		Token: fmt.Sprintf("sample-import-%d", b.nextID()),
		Name:  "Morning weather and comics", Description: "A sample scenario.",
		Agents: []web.ImportAgent{
			{GUID: "g1", Name: "Comic of the day", Type: "WebsiteAgent", Verdict: web.ImportWorks,
				Warnings: []string{"Not checked, because they are filled in at run time: url."}},
			{GUID: "g2", Name: "Release list", Type: "WebsiteAgent", Verdict: web.ImportChanged, Changes: []web.Change{
				{Field: "options.extract.version.path", Old: "releases.[0].name", New: "$.releases[0].name", Why: "Old JSONPath, rewritten for RFC 9535"}}},
			{GUID: "g3", Name: "Price table", Type: "WebsiteAgent", Verdict: web.ImportNeedsYou, Problems: []agent.Problem{
				{Field: "options.extract.price.css", Message: "The selector “td:gt(0)” is not supported. Try “td:nth-child(n+2)”."}}},
			{GUID: "g4", Name: "Rain today?", Type: "WeatherAgent", Verdict: web.ImportUnsupported},
			{GUID: "g5", Name: "Push to phone", Type: "PostAgent", Verdict: web.ImportWorks,
				Warnings: []string{"Calls an outside service once enabled."}, Differences: []web.Change{
					{Field: "name", Old: `"Push to phone"`, New: `"Morning push"`},
					{Field: "options.post_url", Old: `"https://push.example.com/alerts"`, New: `"https://push.example.com/morning"`}}},
		},
		Hosts:       []string{"comics.example.com", "push.example.com", "releases.example.org"},
		Credentials: []web.NeededCredential{{Name: "ntfy_token"}, {Name: "shop_key", Exists: true}},
		Secrets:     []string{"Push to phone: headers.Authorization"},
	}
	for _, a := range b.sorted() {
		if a.Name == "Push to phone" {
			r.Agents[4].Existing = web.Ref{ID: a.ID, Name: a.Name}
		}
	}
	b.reports[r.Token] = r
	return r, nil
}

// ApplyImport implements web.Scenarios.
func (b *Backend) ApplyImport(_ context.Context, c web.ImportChoice) (web.ImportResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	r, ok := b.reports[c.Token]
	if !ok {
		return web.ImportResult{}, web.ErrNotFound
	}
	delete(b.reports, c.Token)
	id := b.nextID()
	b.scenarios[id] = &web.ScenarioView{ScenarioRow: web.ScenarioRow{ID: id, Name: r.Name, Description: r.Description, Created: time.Now()}}
	res := web.ImportResult{Scenario: web.Ref{ID: id, Name: r.Name}}
	for _, x := range r.Agents {
		if x.Existing.ID > 0 {
			if slices.Contains(c.Keep, x.GUID) || len(x.Differences) > 0 && len(c.KeepFields[x.GUID]) >= len(x.Differences) {
				res.Kept++
			} else {
				res.Updated++
			}
			continue
		}
		state := web.Disabled
		if x.Verdict == web.ImportUnsupported {
			state = web.Unsupported
		} else if c.Start {
			state = web.Waiting
		}
		a := b.add(x.Name, x.Type, "every_1d", state, `{"url": "https://comics.example.com/"}`)
		a.Scenarios = []web.Ref{res.Scenario}
		res.Created++
	}
	return res, nil
}

// ---- Credentials ----

// Credentials implements web.Credentials.
func (b *Backend) Credentials(context.Context) ([]web.CredentialRow, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var rows []web.CredentialRow
	add := func(name string, at time.Time, missing bool) {
		row := web.CredentialRow{Name: name, Updated: at, Missing: missing}
		for _, a := range b.sorted() {
			if strings.Contains(a.Options, name) {
				row.UsedBy = append(row.UsedBy, web.Ref{ID: a.ID, Name: a.Name})
			}
		}
		if !missing || len(row.UsedBy) > 0 {
			rows = append(rows, row)
		}
	}
	for name, at := range b.creds {
		add(name, at, false)
	}
	if _, ok := b.creds["ntfy_token"]; !ok {
		add("ntfy_token", time.Time{}, true)
	}
	slices.SortFunc(rows, func(x, y web.CredentialRow) int { return strings.Compare(x.Name, y.Name) })
	return rows, nil
}

// SetCredential implements web.Credentials.
func (b *Backend) SetCredential(_ context.Context, name, val string) error {
	if strings.TrimSpace(name) == "" {
		return invalid("name", "Enter a name.")
	}
	if val == "" {
		return invalid("value", "Enter a value.")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.creds[name] = time.Now()
	return nil
}

// DeleteCredential implements web.Credentials.
func (b *Backend) DeleteCredential(_ context.Context, name string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.creds[name]; !ok {
		return web.ErrNotFound
	}
	delete(b.creds, name)
	return nil
}

// ---- Settings ----

// Settings implements web.Settings.
func (b *Backend) Settings(context.Context) (web.SettingsView, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.settings, nil
}

// SaveSettings implements web.Settings.
func (b *Backend) SaveSettings(_ context.Context, f web.SettingsForm) error {
	if _, err := time.LoadLocation(f.Zone); err != nil {
		return invalid("zone", "This time zone is not known. Write it like Europe/Vienna.")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	had, fixed := b.settings.Mail.HasPassword, b.settings.Fixed
	b.settings = f.SettingsView
	b.settings.Mail.HasPassword = (had || f.MailPassword != "") && !f.DropPassword
	b.settings.Fixed = fixed
	return nil
}

// SendTestMail implements web.Settings.
func (b *Backend) SendTestMail(_ context.Context, to string) error {
	if !strings.Contains(to, "@") {
		return refuse("“%s” is not an email address.", to)
	}
	return nil
}

// Backup implements web.Settings.
func (b *Backend) Backup(_ context.Context, w io.Writer) error {
	_, err := io.WriteString(w, "This stands in for a copy of the database.\n")
	return err
}

// ---- Webhooks ----

// WebRequest implements web.Public.
func (b *Backend) WebRequest(_ context.Context, user, id int64, r *agent.WebRequest) (*agent.WebResponse, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	a := b.agents[id]
	if a == nil || user != 1 || a.State == web.Disabled || a.Address == "" ||
		subtle.ConstantTimeCompare([]byte(a.Address[strings.LastIndexByte(a.Address, '/')+1:]), []byte(r.Secret)) != 1 {
		return nil, web.ErrNotFound
	}
	v, err := value.Decode(r.Body)
	m := agent.Map(v)
	if err != nil || m == nil {
		m = value.NewMap()
		for k := range r.Form {
			m.Set(k, r.Form.Get(k))
		}
	}
	b.emit(a.ID, 0, time.Now(), m)
	return &agent.WebResponse{Status: 201, Body: []byte("Event Created")}, nil
}
