// Package web serves the screens, the webhooks and the feeds. Pages are
// finished HTML: every main action is a plain form and works without
// JavaScript. See README.md for the pieces to build a new screen from.
package web

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// Options sets up the handler. All fields are optional.
type Options struct {
	Log     *slog.Logger
	Version string
	// SourceURL is where the source of this version can be had (AGPL-3.0).
	SourceURL string
	// BaseURL is the public address. If it starts with https://, cookies are
	// marked Secure even when a proxy ends TLS.
	BaseURL string
	// TrustProxy believes X-Forwarded-For and X-Forwarded-Proto. Set it only
	// behind a proxy that overwrites them.
	TrustProxy bool
}

const (
	maxForm    = 6 << 20 // an import may hold 5 MB
	pageSize   = 50
	defaultURL = "https://github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server"
)

type server struct {
	backend  Backend
	opts     Options
	log      *slog.Logger
	assets   *assets
	pages    map[string]*pageTemplate
	logins   *limiter
	hooks    *limiter      // per webhook address
	agents   *limiter      // per agent, all addresses together
	hashing  chan struct{} // password checks at the same time
	hasAdmin atomic.Bool
}

// handler is a page or an action. Its error becomes an error page.
type handler func(w http.ResponseWriter, r *http.Request) error

// New returns the handler for everything the server answers.
func New(b Backend, o Options) http.Handler {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.SourceURL == "" {
		o.SourceURL = defaultURL
	}
	s := &server{
		backend: b,
		opts:    o,
		log:     o.Log,
		assets:  loadAssets(),
		logins:  newLimiter(5, 30*time.Second),
		hooks:   newLimiter(100, 50*time.Millisecond),
		agents:  newLimiter(500, 10*time.Millisecond),
		hashing: make(chan struct{}, 2),
	}
	s.pages = s.loadPages()

	app := http.NewServeMux()
	s.routes(app)
	guard := http.NewCrossOriginProtection()
	guard.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.fail(w, r, errForbidden)
	}))

	root := http.NewServeMux()
	root.Handle("/", s.headers(guard.Handler(app)))
	root.HandleFunc("/static/", s.assets.serve)
	root.HandleFunc("GET /healthz", s.health)
	// Other systems call these, so they stay outside the cross-origin check.
	root.HandleFunc("/users/{user}/web_requests/{agent}/{secret}", s.webRequest)
	return s.recover(root)
}

func (s *server) routes(m *http.ServeMux) {
	// open routes need no login.
	open := func(pattern string, h handler) { m.Handle(pattern, s.wrap(h)) }
	in := func(pattern string, h handler) { m.Handle(pattern, s.wrap(s.signedIn(h))) }

	open("GET /login", s.loginPage)
	open("POST /login", s.login)
	open("POST /logout", s.logout)
	open("GET /setup/{token}", s.setupPage)
	open("POST /setup/{token}", s.setup)

	in("GET /{$}", s.home)
	in("GET /terrain.svg", s.terrain)

	in("GET /agents", s.agentList)
	in("GET /agents/{id}", s.agentRuns)
	in("GET /agents/{id}/events", s.agentEvents)
	in("GET /agents/{id}/options", s.agentOptions)
	in("GET /agents/{id}/links", s.agentLinks)
	in("POST /agents/{id}/run", s.agentRun)
	in("POST /agents/{id}/dry-run", s.agentDryRun)
	in("POST /agents/{id}/enable", s.agentEnable)
	in("POST /agents/{id}/disable", s.agentDisable)
	in("POST /agents/{id}/duplicate", s.agentDuplicate)
	in("GET /agents/{id}/clear-memory", s.agentClearMemoryPage)
	in("POST /agents/{id}/clear-memory", s.agentClearMemory)
	in("GET /agents/{id}/delete", s.agentDeletePage)
	in("POST /agents/{id}/delete", s.agentDelete)

	in("GET /runs/{id}", s.runPage)
	in("POST /runs/{id}/retry", s.runRetry)

	in("GET /events", s.eventList)
	in("GET /events/{id}", s.eventPage)
	in("GET /events/{id}/payload", s.eventPayload)
	in("POST /events/{id}/reemit", s.eventReemit)

	s.editRoutes(in)
	s.adminRoutes(in)

	in("/", func(http.ResponseWriter, *http.Request) error { return ErrNotFound })
}

// headers sets the security headers of every page.
func (s *server) headers(next http.Handler) http.Handler {
	const policy = "default-src 'none'; style-src 'self'; script-src 'self'; img-src 'self'; " +
		"connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"
	rules := `"` + s.assets.url("speculation.json") + `"`
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", policy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		// Not no-referrer: browsers would then send "Origin: null", which the
		// cross-origin check has to refuse on plain HTTP.
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		h.Set("Cache-Control", "private, no-cache")
		// Browsers that know it fetch a page while the pointer rests on its link.
		h.Set("Speculation-Rules", rules)
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, maxForm)
		}
		next.ServeHTTP(w, r)
	})
}

func (s *server) recover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			if v == http.ErrAbortHandler {
				panic(v)
			}
			s.log.Error("panic in a page", "path", logPath(r), "panic", v, "stack", string(debug.Stack()))
			http.Error(w, "Something went wrong. Details are in the server's log.", http.StatusInternalServerError)
		}()
		next.ServeHTTP(w, r)
	})
}

type startKey struct{}

// wrap turns a handler's error into a page and remembers when it began.
func (s *server) wrap(h handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(context.WithValue(r.Context(), startKey{}, time.Now()))
		if err := h(w, r); err != nil {
			s.fail(w, r, err)
		}
	})
}

var (
	errForbidden = errors.New("forbidden")
	errBadInput  = errors.New("bad request")
)

// errorView is the data of an error page.
type errorView struct {
	Heading, Text string
	Reference     string // to find a 500 in the log
}

// fail writes the page for an error.
func (s *server) fail(w http.ResponseWriter, r *http.Request, err error) {
	var refused *UserError
	var invalid *FormError
	var tooLarge *http.MaxBytesError
	switch {
	case r.Context().Err() != nil:
		return // the browser has gone
	case errors.Is(err, ErrNotFound):
		s.errorPage(w, r, http.StatusNotFound, errorView{
			Heading: "Nothing here",
			Text:    "This page does not exist, or what it showed was deleted. Old events and runs are removed after a while.",
		})
	case errors.Is(err, errForbidden):
		s.errorPage(w, r, http.StatusForbidden, errorView{
			Heading: "Refused",
			Text: "This request came from another site, so nothing was changed. Open the page here and try again. " +
				"If you use a reverse proxy, it must pass on the Host header.",
		})
	case errors.As(err, &tooLarge):
		s.errorPage(w, r, http.StatusRequestEntityTooLarge, errorView{
			Heading: "Too large",
			Text:    fmt.Sprintf("At most %d MB can be sent at once. Nothing was changed.", maxForm>>20),
		})
	case errors.Is(err, errBadInput):
		s.errorPage(w, r, http.StatusBadRequest, errorView{
			Heading: "That request could not be read",
			Text:    "Go back, reload the page and try again.",
		})
	case errors.As(err, &refused):
		// An action was refused: say so on the page the user came from.
		if r.Method == http.MethodPost {
			s.flash(w, r, flashError, refused.Message)
			http.Redirect(w, r, s.back(r), http.StatusSeeOther)
			return
		}
		s.errorPage(w, r, http.StatusConflict, errorView{Heading: "That did not work", Text: refused.Message})
	case errors.As(err, &invalid):
		s.errorPage(w, r, http.StatusUnprocessableEntity, errorView{Heading: "That did not work", Text: invalid.Error()})
	default:
		ref := strings.ToLower(rand.Text()[:8])
		s.log.Error("page failed", "path", logPath(r), "method", r.Method, "error", err, "reference", ref)
		s.errorPage(w, r, http.StatusInternalServerError, errorView{
			Heading:   "Something went wrong",
			Text:      "Your agents are not affected by this page. Try again; if it stays, look for the reference below in the server's log.",
			Reference: ref,
		})
	}
}

func (s *server) errorPage(w http.ResponseWriter, r *http.Request, status int, v errorView) {
	if err := s.render(w, r, "error", &page{Title: v.Heading, Status: status, Data: v}); err != nil {
		s.log.Error("error page failed", "error", err)
		http.Error(w, v.Heading, status)
	}
}

// back is the local page that a form was sent from, or a page above it.
func (s *server) back(r *http.Request) string {
	if from := localPath(refererPath(r)); from != "" && from != r.URL.Path {
		return from
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) >= 2 && parts[0] != "setup" {
		return "/" + parts[0] + "/" + parts[1]
	}
	return "/"
}

// logPath leaves out secrets that are part of an address.
func logPath(r *http.Request) string {
	p := r.URL.Path
	if strings.HasPrefix(p, "/setup/") {
		return "/setup/..."
	}
	if strings.HasPrefix(p, "/users/") {
		if i := strings.LastIndexByte(p, '/'); i > 0 {
			return p[:i] + "/..."
		}
	}
	return p
}

// pathID reads {id}. A bad number is simply not found.
func pathID(r *http.Request) (int64, error) {
	return parseID(r.PathValue("id"))
}

func parseID(s string) (int64, error) {
	id, err := strconv.ParseInt(s, 10, 64)
	if err != nil || id <= 0 {
		return 0, ErrNotFound
	}
	return id, nil
}

// queryID reads an optional id from the query. Nonsense counts as absent.
func queryID(r *http.Request, name string) int64 {
	id, err := parseID(r.URL.Query().Get(name))
	if err != nil {
		return 0
	}
	return id
}

func (s *server) health(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := s.backend.Health(r.Context()); err != nil {
		s.log.Error("health check failed", "error", err)
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprintln(w, "not healthy, see the server's log")
		return
	}
	fmt.Fprintln(w, "ok")
}
