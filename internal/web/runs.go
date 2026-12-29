package web

import "net/http"

type runView struct {
	RunView
	Active bool // not finished: the page reloads itself
}

func (s *server) runPage(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	run, err := s.backend.Run(r.Context(), id)
	if err != nil {
		return err
	}
	if run.Fix == "" {
		run.Fix = suggest(run.Error)
	}
	v := runView{RunView: run, Active: run.Status == RunQueued || run.Status == RunRunning}
	p := &page{Title: "Run of " + run.Agent.Name, Section: "agents", Data: v}
	if v.Active {
		p.Refresh = 1
	}
	return s.render(w, r, "run", p)
}

func (s *server) runRetry(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	run, err := s.backend.RetryRun(r.Context(), id)
	if err != nil {
		return err
	}
	return s.done(w, r, runURL(run), "")
}
