package web

import (
	"net/http"
	"strings"
)

type homeView struct {
	Home
	Next     *Upcoming // the soonest check
	Total    int
	Working  int
	Headline string
	Bad      bool       // the headline is about a failure
	First    *Attention // what the main button leads to
	Map      *mapView
}

func (s *server) home(w http.ResponseWriter, r *http.Request) error {
	h, err := s.backend.Home(r.Context())
	if err != nil {
		return err
	}
	v := homeView{Home: h, Total: len(h.Agents)}
	if len(h.Upcoming) > 0 {
		v.Next = &h.Upcoming[0]
	}
	if len(h.Attention) > 0 {
		v.First = &h.Attention[0]
	}
	in := mapInput{rows: h.Agents, links: h.Links, scenarios: h.Scenarios, label: "Your agents and the links between them"}
	if len(h.Latest) > 0 {
		in.latest = h.Latest[0].Agent.ID
	}
	if v.Total == 0 {
		in = exampleMap
	}
	v.Map = s.layoutMap(in)
	v.Headline, v.Bad = headline(&v)
	return s.render(w, r, "home", &page{Title: "Home", Section: "home", Wide: true, Data: v})
}

// exampleMap shows an empty server what a set of agents looks like. Without
// ids, the agents are no links.
var exampleMap = mapInput{
	rows: []AgentRow{
		{ID: -1, Name: "Reads a page", Type: "WebsiteAgent", State: Working},
		{ID: -2, Name: "Keeps what matters", Type: "TriggerAgent", State: Working},
		{ID: -3, Name: "Sends you a mail", Type: "EmailAgent", State: Working},
	},
	links:  []Link{{From: -1, To: -2}, {From: -2, To: -3}},
	latest: -2,
	label:  "An example of three agents that work together",
}

// headline says in a few words how things are.
func headline(v *homeView) (text string, bad bool) {
	count := map[AgentState]int{}
	for _, a := range v.Agents {
		count[a.State]++
	}
	v.Working = count[Working]
	failing, on := count[Failing], v.Total-count[Disabled]-count[Unsupported]
	agents := func(n int, verb, verbs string) string {
		switch {
		case n == 1 && on == 1:
			return "Your agent " + verb
		case n == on && n == 2:
			return "Both agents " + verbs
		case n == on:
			return "All " + countWord(n) + " agents " + verbs
		case n == 1:
			return "One agent " + verb
		}
		return capital(countWord(n)) + " agents " + verbs
	}
	switch {
	case v.Total == 0:
		return "Let the eagle keep watch for you", false
	case failing > 0:
		text = agents(failing, "is down", "are down")
		if v.Working == 1 {
			text += ", one is working"
		} else if v.Working > 1 {
			text += ", " + countWord(v.Working) + " are working"
		}
		return text, true
	case len(v.Attention) == 1:
		return "One thing needs a look", false
	case len(v.Attention) > 1:
		return capital(countWord(len(v.Attention))) + " things need a look", false
	case on == 0:
		return "Nothing is switched on", false
	case v.Working == 0:
		return "Ready for the first run", false
	}
	return agents(v.Working, "is working", "are working"), false
}

func capital(s string) string { return strings.ToUpper(s[:1]) + s[1:] }
