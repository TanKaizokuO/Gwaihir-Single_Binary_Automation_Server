package web

import "net/http"

// laterRoutes holds the screens that are not built yet. Replace each stub with
// a real handler; the Backend methods for them exist.
//
// Still to route: /agents/new, /agents/{id}/edit and their actions.
func (s *server) laterRoutes(in func(string, handler)) {
	s.adminRoutes(in)
	stub := func(section, title, text string) handler {
		return func(w http.ResponseWriter, r *http.Request) error {
			return s.render(w, r, "later", &page{Title: title, Section: section, Data: text})
		}
	}
	in("GET /agents/new", stub("agents", "New agent", "Making agents on a form"))
	in("GET /agents/{id}/edit", stub("agents", "Edit agent", "Changing an agent's options"))
}
