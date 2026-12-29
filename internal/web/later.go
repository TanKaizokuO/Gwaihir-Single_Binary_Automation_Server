package web

import "net/http"

// laterRoutes holds the screens that are not built yet. Replace each stub with
// a real handler; the Backend methods for them exist.
//
// Still to route: /agents/new, /agents/{id}/edit, /scenarios..., /credentials...,
// /settings... and their actions.
func (s *server) laterRoutes(in func(string, handler)) {
	stub := func(section, title, text string) handler {
		return func(w http.ResponseWriter, r *http.Request) error {
			return s.render(w, r, "later", &page{Title: title, Section: section, Data: text})
		}
	}
	in("GET /agents/new", stub("agents", "New agent", "Making agents on a form"))
	in("GET /agents/{id}/edit", stub("agents", "Edit agent", "Changing an agent's options"))
	in("GET /scenarios", stub("scenarios", "Scenarios", "Importing, exporting and drawing scenarios"))
	in("GET /credentials", stub("credentials", "Credentials", "Setting credentials"))
	in("GET /settings", stub("settings", "Settings", "Changing the mail server, time zone and limits"))
}
