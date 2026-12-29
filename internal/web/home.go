package web

import "net/http"

type homeView struct {
	Home
	Next *Upcoming // the soonest check
}

func (s *server) home(w http.ResponseWriter, r *http.Request) error {
	h, err := s.backend.Home(r.Context())
	if err != nil {
		return err
	}
	v := homeView{Home: h}
	if len(h.Upcoming) > 0 {
		v.Next = &h.Upcoming[0]
	}
	return s.render(w, r, "home", &page{Title: "Home", Section: "home", Data: v})
}
