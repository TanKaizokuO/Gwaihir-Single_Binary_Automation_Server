package web

// laterRoutes routes the screens that live in their own files: the agent
// editor, and scenarios, credentials and settings.
func (s *server) laterRoutes(in func(string, handler)) {
	s.editRoutes(in)
	s.adminRoutes(in)
}
