package web

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// adminRoutes holds the scenario, import, credential and settings screens.
func (s *server) adminRoutes(in func(string, handler)) {
	in("GET /scenarios", s.scenarioList)
	in("GET /scenarios/new", s.scenarioNew)
	in("POST /scenarios", s.scenarioCreate)
	in("GET /scenarios/diagram", s.allDiagram)
	in("GET /scenarios/import", s.importPage)
	in("POST /scenarios/import", s.importCheck)
	in("POST /scenarios/import/confirm", s.importApply)
	in("GET /scenarios/{id}", s.scenarioPage)
	in("GET /scenarios/{id}/edit", s.scenarioEdit)
	in("POST /scenarios/{id}", s.scenarioUpdate)
	in("POST /scenarios/{id}/enable", s.scenarioEnable)
	in("POST /scenarios/{id}/disable", s.scenarioDisable)
	in("GET /scenarios/{id}/delete", s.scenarioDeletePage)
	in("POST /scenarios/{id}/delete", s.scenarioDelete)
	in("GET /scenarios/{id}/export", s.scenarioExport)
	in("GET /scenarios/{id}/export/file", s.scenarioDownload)

	in("GET /credentials", s.credentialList)
	in("GET /credentials/set", s.credentialPage)
	in("POST /credentials", s.credentialSave)
	in("GET /credentials/delete", s.credentialDeletePage)
	in("POST /credentials/delete", s.credentialDelete)

	in("GET /settings", s.settingsShow)
	in("POST /settings", s.settingsSave)
	in("POST /settings/test-mail", s.settingsTestMail)
	in("POST /settings/password", s.settingsPassword)
	in("POST /settings/backup", s.settingsBackup)
}

func scenarioURL(id int64) string { return fmt.Sprintf("/scenarios/%d", id) }

// flowScripts names the script of the diagram, if it has been built.
func (s *server) flowScripts() []string {
	if _, ok := s.assets.byName["diagram.js"]; ok {
		return []string{"diagram.js"}
	}
	return nil
}

// ---- List ----

type stateCount struct {
	Mark  template.HTML
	Words string
}

type scenarioLine struct {
	ScenarioRow
	Names   []Ref // the first few agents
	More    int
	States  []stateCount
	LastRun time.Time
}

func countStates(rows []AgentRow) []stateCount {
	var out []stateCount
	for _, st := range []struct {
		state AgentState
		words string
	}{{Failing, "failing"}, {Unsupported, "not supported"}, {Working, "working"}, {Waiting, "not run yet"}, {Disabled, "disabled"}} {
		n := 0
		for _, a := range rows {
			if a.State == st.state {
				n++
			}
		}
		if n > 0 {
			out = append(out, stateCount{stateMark(AgentRow{State: st.state}), number(n) + " " + st.words})
		}
	}
	return out
}

func (s *server) scenarioList(w http.ResponseWriter, r *http.Request) error {
	list, err := s.backend.Scenarios(r.Context())
	if err != nil {
		return err
	}
	lines := make([]scenarioLine, 0, len(list))
	for _, sc := range list {
		members, err := s.backend.Agents(r.Context(), AgentFilter{Scenario: sc.ID})
		if err != nil {
			return err
		}
		l := scenarioLine{ScenarioRow: sc, States: countStates(members)}
		for i, a := range members {
			if i < 4 {
				l.Names = append(l.Names, Ref{a.ID, a.Name})
			}
			if a.LastRun.After(l.LastRun) {
				l.LastRun = a.LastRun
			}
		}
		l.More = len(members) - len(l.Names)
		lines = append(lines, l)
	}
	return s.render(w, r, "scenarios", &page{Title: "Scenarios", Section: "scenarios", Data: lines})
}

// ---- One scenario ----

type scenarioData struct {
	S    ScenarioView
	Flow *flowView
}

func (s *server) loadScenario(r *http.Request) (ScenarioView, error) {
	id, err := pathID(r)
	if err != nil {
		return ScenarioView{}, err
	}
	return s.backend.Scenario(r.Context(), id)
}

func (s *server) scenarioPage(w http.ResponseWriter, r *http.Request) error {
	v, err := s.loadScenario(r)
	if err != nil {
		return err
	}
	d := scenarioData{S: v}
	p := &page{Title: v.Name, Section: "scenarios"}
	if len(v.Members) > 0 {
		d.Flow = s.layoutFlow(v.Members, v.Links)
		p.Scripts = s.flowScripts()
	}
	p.Data = d
	return s.render(w, r, "scenario", p)
}

// allLinks gathers the links of every agent. The contract has no list of them,
// so each agent is asked in turn.
func (s *server) allLinks(ctx context.Context, rows []AgentRow) ([]Link, error) {
	var links []Link
	for _, a := range rows {
		v, err := s.backend.Agent(ctx, a.ID)
		if err != nil {
			return nil, err
		}
		for _, from := range v.Sources {
			links = append(links, Link{From: from.ID, To: a.ID})
		}
		for _, to := range v.Controls {
			links = append(links, Link{From: a.ID, To: to.ID, Control: true})
		}
	}
	return links, nil
}

func (s *server) allDiagram(w http.ResponseWriter, r *http.Request) error {
	rows, err := s.backend.Agents(r.Context(), AgentFilter{})
	if err != nil {
		return err
	}
	var flow *flowView
	p := &page{Title: "All agents", Section: "scenarios"}
	if len(rows) > 0 {
		links, err := s.allLinks(r.Context(), rows)
		if err != nil {
			return err
		}
		flow = s.layoutFlow(rows, links)
		p.Scripts = s.flowScripts()
	}
	p.Data = flow
	return s.render(w, r, "diagram", p)
}

// ---- Create and change ----

type pickAgent struct {
	AgentRow
	Checked bool
}

type scenarioFormView struct {
	ID                int64
	Name, Description string
	Agents            []pickAgent
	Errors            fieldErrors
}

func (s *server) showScenarioForm(w http.ResponseWriter, r *http.Request, status int, f ScenarioForm, problems fieldErrors) error {
	rows, err := s.backend.Agents(r.Context(), AgentFilter{})
	if err != nil {
		return err
	}
	v := scenarioFormView{ID: f.ID, Name: f.Name, Description: f.Description, Errors: problems}
	for _, a := range rows {
		v.Agents = append(v.Agents, pickAgent{a, slices.Contains(f.Agents, a.ID)})
	}
	title := "New scenario"
	if f.ID != 0 {
		title = "Edit scenario"
	}
	return s.render(w, r, "scenario_form", &page{Title: title, Section: "scenarios", Status: status, Data: v})
}

func (s *server) scenarioNew(w http.ResponseWriter, r *http.Request) error {
	return s.showScenarioForm(w, r, http.StatusOK, ScenarioForm{}, nil)
}

func (s *server) scenarioEdit(w http.ResponseWriter, r *http.Request) error {
	v, err := s.loadScenario(r)
	if err != nil {
		return err
	}
	f := ScenarioForm{ID: v.ID, Name: v.Name, Description: v.Description}
	for _, a := range v.Members {
		f.Agents = append(f.Agents, a.ID)
	}
	return s.showScenarioForm(w, r, http.StatusOK, f, nil)
}

func (s *server) scenarioCreate(w http.ResponseWriter, r *http.Request) error {
	return s.saveScenario(w, r, 0, "Scenario made.")
}

func (s *server) scenarioUpdate(w http.ResponseWriter, r *http.Request) error {
	v, err := s.loadScenario(r)
	if err != nil {
		return err
	}
	return s.saveScenario(w, r, v.ID, "Saved.")
}

func (s *server) saveScenario(w http.ResponseWriter, r *http.Request, id int64, said string) error {
	if err := r.ParseForm(); err != nil {
		return formError(err)
	}
	f := ScenarioForm{
		ID:          id,
		Name:        strings.TrimSpace(r.PostForm.Get("name")),
		Description: strings.ReplaceAll(r.PostForm.Get("description"), "\r\n", "\n"),
	}
	for _, x := range r.PostForm["agent"] {
		n, err := strconv.ParseInt(x, 10, 64)
		if err != nil {
			return errBadInput
		}
		f.Agents = append(f.Agents, n)
	}
	if f.Name == "" {
		return s.showScenarioForm(w, r, http.StatusUnprocessableEntity, f, fieldErrors{"name": "Enter a name."})
	}
	saved, err := s.backend.SaveScenario(r.Context(), f)
	if problems, ok := asForm(err); ok {
		return s.showScenarioForm(w, r, http.StatusUnprocessableEntity, f, problems)
	}
	if err != nil {
		return err
	}
	return s.done(w, r, scenarioURL(saved), said)
}

// ---- Enable, disable, delete ----

func (s *server) scenarioEnable(w http.ResponseWriter, r *http.Request) error {
	return s.scenarioSwitch(w, r, false)
}

func (s *server) scenarioDisable(w http.ResponseWriter, r *http.Request) error {
	return s.scenarioSwitch(w, r, true)
}

func (s *server) scenarioSwitch(w http.ResponseWriter, r *http.Request, disabled bool) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	skip := !disabled && r.PostFormValue("skip") != ""
	var n int
	if skip {
		n, err = s.backend.EnableScenarioSkipping(r.Context(), id)
	} else {
		n, err = s.backend.SetScenarioDisabled(r.Context(), id, disabled)
	}
	if err != nil {
		return err
	}
	word := "Enabled "
	if disabled {
		word = "Disabled "
	}
	text := word + plural(n, "agent") + "."
	if skip {
		text += " The events that were waiting for them are skipped."
	}
	if n == 0 {
		text = "Nothing to change."
	}
	return s.done(w, r, scenarioURL(id), text)
}

func (s *server) scenarioDeletePage(w http.ResponseWriter, r *http.Request) error {
	v, err := s.loadScenario(r)
	if err != nil {
		return err
	}
	return s.render(w, r, "scenario_delete", &page{Title: "Delete " + v.Name, Section: "scenarios", Data: v})
}

func (s *server) scenarioDelete(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if err := r.ParseForm(); err != nil {
		return formError(err)
	}
	with := r.PostForm.Get("agents") == "delete"
	if err := s.backend.DeleteScenario(r.Context(), id, with); err != nil {
		return err
	}
	text := "Scenario deleted. Its agents are kept."
	if with {
		text = "Scenario deleted, with the agents that were only in it."
	}
	return s.done(w, r, "/scenarios", text)
}

// ---- Export ----

type exportView struct {
	S        Ref
	Filename string
	Size     int
	Warnings []string
}

func (s *server) export(r *http.Request) (ScenarioView, Export, error) {
	v, err := s.loadScenario(r)
	if err != nil {
		return v, Export{}, err
	}
	e, err := s.backend.ExportScenario(r.Context(), v.ID)
	return v, e, err
}

// scenarioExport shows the warnings before the download.
func (s *server) scenarioExport(w http.ResponseWriter, r *http.Request) error {
	v, e, err := s.export(r)
	if err != nil {
		return err
	}
	return s.render(w, r, "scenario_export", &page{
		Title: "Export " + v.Name, Section: "scenarios",
		Data: exportView{Ref{v.ID, v.Name}, e.Filename, len(e.JSON), e.Warnings},
	})
}

func (s *server) scenarioDownload(w http.ResponseWriter, r *http.Request) error {
	_, e, err := s.export(r)
	if err != nil {
		return err
	}
	attach(w, "application/json", e.Filename)
	w.Header().Set("Content-Length", strconv.Itoa(len(e.JSON)))
	w.Write(e.JSON)
	return nil
}

// attach sets the headers of a download.
func attach(w http.ResponseWriter, kind, filename string) {
	h := w.Header()
	h.Set("Content-Type", kind)
	d := mime.FormatMediaType("attachment", map[string]string{"filename": filename})
	if d == "" {
		d = "attachment"
	}
	h.Set("Content-Disposition", d)
	h.Set("Cache-Control", "no-store")
}

// asForm gives the messages of a *FormError, one per field.
func asForm(err error) (fieldErrors, bool) {
	var invalid *FormError
	if !errors.As(err, &invalid) {
		return nil, false
	}
	return errorsOf(invalid.Problems), true
}
