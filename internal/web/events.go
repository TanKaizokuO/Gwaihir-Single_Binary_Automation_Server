package web

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

type eventListView struct {
	Days   []eventDay
	Agents []Ref
	Agent  int64
	Pager  pager
}

func (s *server) eventList(w http.ResponseWriter, r *http.Request) error {
	v := eventListView{Agent: queryID(r, "agent")}
	l, err := s.backend.Events(r.Context(), EventFilter{Agent: v.Agent, Page: pageOf(r)})
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	agents, err := s.backend.Agents(r.Context(), AgentFilter{})
	if err != nil {
		return err
	}
	for _, a := range agents {
		v.Agents = append(v.Agents, Ref{a.ID, a.Name})
	}
	v.Days = byDay(l.Items, time.Now(), s.zone())
	v.Pager = pagerFor(r, l, func(x EventRow) int64 { return x.ID })
	return s.render(w, r, "events", &page{Title: "Events", Section: "events", Data: v})
}

func (s *server) eventPage(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	e, err := s.backend.Event(r.Context(), id)
	if err != nil {
		return err
	}
	return s.render(w, r, "event", &page{Title: e.Summary, Section: "events", Data: e})
}

// eventPayload sends the whole payload as a file. The page leaves out what would
// make it huge.
func (s *server) eventPayload(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	e, err := s.backend.Event(r.Context(), id)
	if err != nil {
		return err
	}
	body := []byte(value.Dump(e.Payload))
	attach(w, "application/json", "event-"+strconv.FormatInt(id, 10)+".json")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	_, _ = w.Write(body)
	return nil
}

func (s *server) eventReemit(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	copied, err := s.backend.ReemitEvent(r.Context(), id)
	if err != nil {
		return err
	}
	return s.done(w, r, eventURL(copied), "Sent again. This is the new event; the agents that receive it start now.")
}
