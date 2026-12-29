package web

import (
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// stateTab is one choice of the state filter.
type stateTab struct {
	Name, Words, URL string
	Count            int
	Current          bool
}

type agentListView struct {
	Board     *board // nil if there is nothing to show
	Scenarios []Ref
	Scenario  int64
	Query     string
	State     string
	Tabs      []stateTab
	Filtered  bool
}

func (s *server) agentList(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	v := agentListView{Scenario: queryID(r, "scenario"), Query: strings.TrimSpace(q.Get("q")), State: q.Get("state")}
	all, err := s.backend.Agents(r.Context(), AgentFilter{Scenario: v.Scenario, Query: v.Query})
	if err != nil {
		return err
	}
	scenarios, err := s.backend.Scenarios(r.Context())
	if err != nil {
		return err
	}
	for _, sc := range scenarios {
		v.Scenarios = append(v.Scenarios, Ref{sc.ID, sc.Name})
	}

	count := map[AgentState]int{}
	for _, a := range all {
		count[a.State]++
	}
	tab := func(state AgentState, words string, n int) {
		keep := url.Values{}
		if v.Scenario > 0 {
			keep.Set("scenario", strconv.FormatInt(v.Scenario, 10))
		}
		if v.Query != "" {
			keep.Set("q", v.Query)
		}
		if state != "" {
			keep.Set("state", string(state))
		}
		to := "/agents"
		if len(keep) > 0 {
			to += "?" + keep.Encode()
		}
		v.Tabs = append(v.Tabs, stateTab{string(state), words, to, n, v.State == string(state)})
	}
	known := v.State == ""
	tab("", "All", len(all))
	for _, st := range []struct {
		state AgentState
		words string
	}{{Working, "Working"}, {Failing, "Failing"}, {Waiting, "Not run yet"}, {Disabled, "Disabled"}, {Unsupported, "Not supported"}} {
		if count[st.state] > 0 || v.State == string(st.state) {
			tab(st.state, st.words, count[st.state])
		}
		known = known || v.State == string(st.state)
	}
	if !known {
		v.State = ""
		v.Tabs[0].Current = true
	}
	rows := all
	if v.State != "" {
		rows = nil
		for _, a := range all {
			if string(a.State) == v.State {
				rows = append(rows, a)
			}
		}
	}
	v.Filtered = v.Scenario > 0 || v.Query != "" || v.State != ""
	if len(rows) > 0 {
		links, err := s.backend.Links(r.Context())
		if err != nil {
			return err
		}
		if v.Scenario > 0 { // all are in this one
			scenarios = nil
		}
		in, err := s.backend.Memberships(r.Context())
		if err != nil {
			return err
		}
		if v.Board, err = s.loadBoard(r, rows, links, scenarios, in); err != nil {
			return err
		}
	}
	return s.render(w, r, "agents", &page{Title: "Agents", Section: "agents", Data: v})
}

// agentPage is the data of every tab of an agent.
type agentPage struct {
	A       AgentView
	Tab     string // "runs", "events", "options" or "links"
	Runs    []RunRow
	Events  []EventRow
	Pager   pager
	Address string // full address of a webhook or feed
	Map     *mapView
	Last    *RunRow // the latest run that is over, on the first page of runs
	Fix     string  // advice if it failed
	Active  *RunRow // the run that goes on or waits
	History *history
}

// CanCheck: "Run now" makes sense for types that act on their own.
func (v agentPage) CanCheck() bool {
	return v.A.State != Unsupported && v.A.Info.Schedule
}

// CanDryRun: a placeholder has nothing to run.
func (v agentPage) CanDryRun() bool {
	return v.A.State != Unsupported && (v.A.Info.Schedule || v.A.Info.Receives)
}

// agentTab loads the agent, lets fill add the tab's content, and renders.
func (s *server) agentTab(w http.ResponseWriter, r *http.Request, tab string, fill func(*agentPage) error) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	a, err := s.backend.Agent(r.Context(), id)
	if err != nil {
		return err
	}
	v := agentPage{A: a, Tab: tab, Map: s.layoutStrip(a)}
	if a.Address != "" {
		v.Address = strings.TrimSuffix(s.opts.BaseURL, "/") + a.Address
		if s.opts.BaseURL == "" {
			scheme := "http://"
			if s.secure(r) {
				scheme = "https://"
			}
			v.Address = scheme + r.Host + a.Address
		}
	}
	if fill != nil {
		if err := fill(&v); err != nil {
			return err
		}
	}
	return s.render(w, r, "agent", &page{Title: a.Name, Section: "agents", Data: v})
}

// history is the chart of an agent's runs in the last 24 hours. Events go up from
// the middle line, or the runs of an agent that makes no events, and failed runs
// go down, so that no meaning hangs on colour.
type history struct {
	Bars                  []historyBar
	Hours                 []string
	Runs, Failed, Created int
	Creates               bool
}

type historyBar struct {
	X, Y, H int
	Class   string // "made", "none" or "failed"
	Title   string
}

const (
	historySlot = 30 * time.Minute
	historyLine = 74 // where the middle line runs, of a height of 100
)

func drawHistory(slots []RunSlot, from time.Time, creates bool) *history {
	h := &history{Creates: creates}
	up := func(x RunSlot) int {
		if creates {
			return x.Created
		}
		return x.Runs - x.Failed
	}
	most := 0
	for _, x := range slots {
		h.Runs, h.Failed, h.Created = h.Runs+x.Runs, h.Failed+x.Failed, h.Created+x.Created
		most = max(most, up(x))
	}
	for _, x := range slots {
		at := from.Add(time.Duration(x.Slot) * historySlot)
		title := at.Format("15:04") + " to " + at.Add(historySlot).Format("15:04") + ": " + plural(x.Runs, "run")
		if creates {
			title += ", " + plural(x.Created, "event")
		}
		if x.Failed > 0 {
			title += ", " + number(x.Failed) + " failed"
		}
		left := min(x.Slot, 47)*10 + 1
		if n := up(x); n > 0 {
			tall := 12 + int(56*math.Log1p(float64(n))/math.Log1p(float64(most)))
			h.Bars = append(h.Bars, historyBar{left, historyLine - tall, tall, "made", title})
		} else if x.Runs > x.Failed {
			h.Bars = append(h.Bars, historyBar{left, historyLine - 5, 5, "none", title})
		}
		if x.Failed > 0 {
			h.Bars = append(h.Bars, historyBar{left, historyLine + 3, 20, "failed", title})
		}
	}
	h.Hours = dayHours(from)
	return h
}

func (s *server) agentRuns(w http.ResponseWriter, r *http.Request) error {
	return s.agentTab(w, r, "runs", func(v *agentPage) error {
		page := pageOf(r)
		l, err := s.backend.AgentRuns(r.Context(), v.A.ID, page)
		v.Runs = l.Items
		v.Pager = pagerFor(r, l, func(x RunRow) int64 { return x.ID })
		if err != nil || page.Before != 0 || page.After != 0 || len(v.Runs) == 0 {
			return err
		}
		for i := range v.Runs {
			if st := v.Runs[i].Status; st != RunRunning && st != RunQueued {
				v.Last = &v.Runs[i]
				break
			} else if v.Active == nil {
				v.Active = &v.Runs[i]
			}
		}
		if v.Last != nil && v.Last.Error != "" {
			v.Fix = suggest(v.Last.Error)
		}
		from := time.Now().Add(-24 * time.Hour)
		slots, err := s.backend.RunHistory(r.Context(), v.A.ID, from, historySlot)
		v.History = drawHistory(slots, from.In(s.zone()), v.A.Info.Creates || v.A.Info.Name == "")
		return err
	})
}

func (s *server) agentEvents(w http.ResponseWriter, r *http.Request) error {
	return s.agentTab(w, r, "events", func(v *agentPage) error {
		l, err := s.backend.Events(r.Context(), EventFilter{Agent: v.A.ID, Page: pageOf(r)})
		v.Events = l.Items
		v.Pager = pagerFor(r, l, func(x EventRow) int64 { return x.ID })
		return err
	})
}

func (s *server) agentOptions(w http.ResponseWriter, r *http.Request) error {
	return s.agentTab(w, r, "options", nil)
}

func (s *server) agentLinks(w http.ResponseWriter, r *http.Request) error {
	return s.agentTab(w, r, "links", nil)
}

// ---- Actions ----

func agentURL(id int64) string { return fmt.Sprintf("/agents/%d", id) }
func runURL(id int64) string   { return fmt.Sprintf("/runs/%d", id) }
func eventURL(id int64) string { return fmt.Sprintf("/events/%d", id) }

// done says what happened and shows a page.
func (s *server) done(w http.ResponseWriter, r *http.Request, to, text string) error {
	if text != "" {
		s.flash(w, r, flashOK, text)
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
	return nil
}

func (s *server) agentRun(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	run, err := s.backend.RunAgent(r.Context(), id)
	if err != nil {
		return err
	}
	return s.done(w, r, runURL(run), "")
}

func (s *server) agentEnable(w http.ResponseWriter, r *http.Request) error {
	if r.PostFormValue("skip") != "" {
		id, err := pathID(r)
		if err != nil {
			return err
		}
		if err := s.backend.EnableSkipping(r.Context(), id); err != nil {
			return err
		}
		return s.done(w, r, agentURL(id), "Enabled. The events that were waiting are skipped; it receives only new ones.")
	}
	return s.setDisabled(w, r, false, "Enabled. It runs again on its schedule and receives new events.")
}

func (s *server) agentDisable(w http.ResponseWriter, r *http.Request) error {
	return s.setDisabled(w, r, true, "Disabled. It keeps its memory and events, and does nothing until you enable it.")
}

func (s *server) setDisabled(w http.ResponseWriter, r *http.Request, disabled bool, text string) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if err := s.backend.SetAgentDisabled(r.Context(), id, disabled); err != nil {
		return err
	}
	return s.done(w, r, agentURL(id), text)
}

func (s *server) agentDuplicate(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	copied, err := s.backend.DuplicateAgent(r.Context(), id)
	if err != nil {
		return err
	}
	return s.done(w, r, agentURL(copied), "This is the copy. It is disabled until you enable it.")
}

// confirmView is a page that asks before something that cannot be undone.
type confirmView struct {
	Heading string
	Text    []string
	Action  string // where the form goes
	Label   string // the button
	Back    string
}

func (s *server) confirm(w http.ResponseWriter, r *http.Request, section string, v confirmView) error {
	return s.render(w, r, "confirm", &page{Title: v.Heading, Section: section, Data: v})
}

func (s *server) agentClearMemoryPage(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	a, err := s.backend.Agent(r.Context(), id)
	if err != nil {
		return err
	}
	return s.confirm(w, r, "agents", confirmView{
		Heading: "Clear the memory of “" + a.Name + "”?",
		Text: []string{
			"The agent forgets what it has seen (" + sizeOf(a.MemorySize) + "). Its next run may report old things as new, and send them on.",
			"Its options, events and runs stay.",
		},
		Action: agentURL(id) + "/clear-memory", Label: "Clear memory", Back: agentURL(id),
	})
}

func (s *server) agentClearMemory(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if err := s.backend.ClearMemory(r.Context(), id); err != nil {
		return err
	}
	return s.done(w, r, agentURL(id), "Memory cleared.")
}

func (s *server) agentDeletePage(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	a, err := s.backend.Agent(r.Context(), id)
	if err != nil {
		return err
	}
	n, err := s.backend.CountAgentEvents(r.Context(), id)
	if err != nil {
		return err
	}
	text := []string{"Its " + plural(n, "event") + " and the record of its runs are deleted too. This cannot be undone."}
	if len(a.Receivers) > 0 {
		names := make([]string, 0, 5)
		for i, x := range a.Receivers {
			if i == 5 {
				names = append(names, number(len(a.Receivers)-5)+" more")
				break
			}
			names = append(names, x.Name)
		}
		text = append(text, "These agents will no longer get events from it: "+strings.Join(names, ", ")+".")
	}
	if a.State != Disabled && a.State != Unsupported {
		text = append(text, "If you only want it to stop, disable it instead.")
	}
	return s.confirm(w, r, "agents", confirmView{
		Heading: "Delete “" + a.Name + "”?", Text: text,
		Action: agentURL(id) + "/delete", Label: "Delete agent", Back: agentURL(id),
	})
}

func (s *server) agentDelete(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if err := s.backend.DeleteAgent(r.Context(), id); err != nil {
		return err
	}
	return s.done(w, r, "/agents", "Agent deleted.")
}

type dryRunView struct {
	Agent  Ref
	Result DryRunResult
}

// Fix is advice for the error of the dry run.
func (v dryRunView) Fix() string { return suggest(v.Result.Error) }

// agentDryRun runs the saved agent. The edit screen has its own dry run for
// options that are not saved yet.
func (s *server) agentDryRun(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	a, err := s.backend.Agent(r.Context(), id)
	if err != nil {
		return err
	}
	res, err := s.backend.DryRun(r.Context(), DryRunRequest{Form: AgentForm{ID: id}})
	if err != nil {
		return err
	}
	return s.render(w, r, "dryrun", &page{
		Title: "Dry run of " + a.Name, Section: "agents",
		Data: dryRunView{Ref{a.ID, a.Name}, res},
	})
}
