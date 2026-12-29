package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
)

const (
	sessionCookie = "gwaihir_session"
	flashCookie   = "gwaihir_flash"
	sessionLife   = 30 * 24 * time.Hour
	minPassword   = 10
	maxPassword   = 200
)

type userKey struct{}

// userOf returns who is signed in, or a zero User.
func userOf(r *http.Request) User {
	u, _ := r.Context().Value(userKey{}).(User)
	return u
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// sessionHash is the stored form of the caller's cookie, or "".
func sessionHash(r *http.Request) string {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return ""
	}
	return hashToken(c.Value)
}

// signedIn lets only signed-in users through. The others go to the login page
// and come back afterwards.
func (s *server) signedIn(h handler) handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		hash := sessionHash(r)
		if hash == "" {
			return s.toLogin(w, r)
		}
		u, err := s.backend.SessionUser(r.Context(), hash)
		if errors.Is(err, ErrNotFound) {
			return s.toLogin(w, r)
		}
		if err != nil {
			return err
		}
		r = r.WithContext(context.WithValue(r.Context(), userKey{}, u))
		// Errors are shown here, so that their page knows who is signed in.
		if err := h(w, r); err != nil {
			s.fail(w, r, err)
		}
		return nil
	}
}

func (s *server) toLogin(w http.ResponseWriter, r *http.Request) error {
	to := "/login"
	if r.Method == http.MethodGet && r.URL.Path != "/" {
		to += "?next=" + url.QueryEscape(r.URL.RequestURI())
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
	return nil
}

func (s *server) startSession(w http.ResponseWriter, r *http.Request, u User) error {
	token := rand.Text() + rand.Text() // about 260 random bits
	expires := time.Now().Add(sessionLife)
	if err := s.backend.SaveSession(r.Context(), hashToken(token), u.ID, expires); err != nil {
		return err
	}
	// A new sign-in replaces the old session of this browser.
	if old := sessionHash(r); old != "" {
		if err := s.backend.DeleteSession(r.Context(), old); err != nil && !errors.Is(err, ErrNotFound) {
			s.log.Warn("old session not removed", "error", err)
		}
	}
	http.SetCookie(w, s.cookie(r, sessionCookie, token, int(sessionLife.Seconds())))
	return nil
}

func (s *server) cookie(r *http.Request, name, value string, age int) *http.Cookie {
	return &http.Cookie{
		Name: name, Value: value, Path: "/", MaxAge: age,
		HttpOnly: true, Secure: s.secure(r), SameSite: http.SameSiteLaxMode,
	}
}

// ---- Login ----

// gateScene is the mountains behind the sign-in and setup forms.
type gateScene struct{ Back, Front, Ground string }

var gate = sync.OnceValue(func() gateScene {
	return gateScene{
		Back:   ridge([]summit{{X: 1080, Rise: 6}, {X: 1440, Rise: 3}, {X: 1760, Rise: 7}}, 0, 8, 34, 100),
		Front:  ridge([]summit{{X: 940, Rise: 4}, {X: 1310, Rise: 1}, {X: 1660, Rise: 3}}, 0, 21, 14, 68),
		Ground: ridge(nil, 0, 5, 0, 22),
	}
})

type loginView struct {
	NeedsSetup bool
	Name, Next string
	Error      string
	Scene      gateScene
}

// needsSetup asks the backend until there is an account.
func (s *server) needsSetup(ctx context.Context) (bool, error) {
	if s.hasAdmin.Load() {
		return false, nil
	}
	needs, err := s.backend.NeedsSetup(ctx)
	if err == nil && !needs {
		s.hasAdmin.Store(true)
	}
	return needs, err
}

func (s *server) loginPage(w http.ResponseWriter, r *http.Request) error {
	needs, err := s.needsSetup(r.Context())
	if err != nil {
		return err
	}
	return s.showLogin(w, r, http.StatusOK, loginView{NeedsSetup: needs, Next: localPath(r.URL.Query().Get("next"))})
}

func (s *server) showLogin(w http.ResponseWriter, r *http.Request, status int, v loginView) error {
	v.Scene = gate()
	return s.render(w, r, "login", &page{Title: "Sign in", Status: status, Bare: true, Data: v})
}

func (s *server) login(w http.ResponseWriter, r *http.Request) error {
	if err := r.ParseForm(); err != nil {
		return formError(err)
	}
	v := loginView{Name: strings.TrimSpace(r.PostForm.Get("name")), Next: localPath(r.PostForm.Get("next"))}
	key := s.remote(r)
	if wait, ok := s.logins.take(key); !ok {
		seconds := int(wait.Seconds()) + 1
		w.Header().Set("Retry-After", strconv.Itoa(seconds))
		v.Error = "Too many attempts. Wait " + plural(seconds, "second") + " and try again."
		return s.showLogin(w, r, http.StatusTooManyRequests, v)
	}
	// Each check needs a lot of memory on purpose, so only a few run at once.
	select {
	case s.hashing <- struct{}{}:
		defer func() { <-s.hashing }()
	case <-r.Context().Done():
		return r.Context().Err()
	}
	password := r.PostForm.Get("password")
	if len(password) > maxPassword {
		password = ""
	}
	u, err := s.backend.CheckPassword(r.Context(), v.Name, password)
	if errors.Is(err, ErrNotFound) {
		s.log.Warn("failed sign-in", "remote", key)
		v.Error = "Name or password is wrong. If you have lost the password, run “gwaihir reset-password” on the server."
		return s.showLogin(w, r, http.StatusUnauthorized, v)
	}
	if err != nil {
		return err
	}
	s.logins.forget(key)
	if err := s.startSession(w, r, u); err != nil {
		return err
	}
	if v.Next == "" {
		v.Next = "/"
	}
	http.Redirect(w, r, v.Next, http.StatusSeeOther)
	return nil
}

func (s *server) logout(w http.ResponseWriter, r *http.Request) error {
	if hash := sessionHash(r); hash != "" {
		if err := s.backend.DeleteSession(r.Context(), hash); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	http.SetCookie(w, s.cookie(r, sessionCookie, "", -1))
	http.Redirect(w, r, "/login", http.StatusSeeOther)
	return nil
}

// ---- First admin ----

type setupView struct {
	Name   string
	Errors fieldErrors
	Min    int
	Scene  gateScene
}

func (s *server) setupAllowed(r *http.Request) error {
	// The token is random, but slow down guessing all the same.
	if _, ok := s.logins.take("setup " + s.remote(r)); !ok {
		return &UserError{Message: "Too many attempts. Wait a minute and open the link again."}
	}
	ok, err := s.backend.SetupTokenValid(r.Context(), r.PathValue("token"))
	if err != nil {
		return err
	}
	if !ok {
		return ErrNotFound
	}
	s.logins.forget("setup " + s.remote(r))
	return nil
}

func (s *server) showSetup(w http.ResponseWriter, r *http.Request, status int, v setupView) error {
	v.Min, v.Scene = minPassword, gate()
	return s.render(w, r, "setup", &page{Title: "Set up Gwaihir", Status: status, Bare: true, Data: v})
}

func (s *server) setupPage(w http.ResponseWriter, r *http.Request) error {
	if err := s.setupAllowed(r); err != nil {
		return err
	}
	return s.showSetup(w, r, http.StatusOK, setupView{Name: "admin"})
}

func (s *server) setup(w http.ResponseWriter, r *http.Request) error {
	if err := r.ParseForm(); err != nil {
		return formError(err)
	}
	if err := s.setupAllowed(r); err != nil {
		if r.Context().Err() == nil && !errors.Is(err, ErrNotFound) {
			return s.showSetup(w, r, http.StatusTooManyRequests, setupView{Errors: fieldErrors{"": err.Error()}})
		}
		return err
	}
	v := setupView{Name: strings.TrimSpace(r.PostForm.Get("name")), Errors: fieldErrors{}}
	password := r.PostForm.Get("password")
	if v.Name == "" || len(v.Name) > 100 {
		v.Errors["name"] = "Enter a name of up to 100 characters."
	}
	if msg := passwordProblem(password); msg != "" {
		v.Errors["password"] = msg
	} else if password != r.PostForm.Get("repeat") {
		v.Errors["repeat"] = "The two passwords are not the same."
	}
	if len(v.Errors) > 0 {
		return s.showSetup(w, r, http.StatusUnprocessableEntity, v)
	}
	u, err := s.backend.CreateAdmin(r.Context(), r.PathValue("token"), v.Name, password)
	var invalid *FormError
	if errors.As(err, &invalid) {
		v.Errors = errorsOf(invalid.Problems)
		return s.showSetup(w, r, http.StatusUnprocessableEntity, v)
	}
	if err != nil {
		return err
	}
	if err := s.startSession(w, r, u); err != nil {
		return err
	}
	s.flash(w, r, flashOK, "Your account is ready. Import a scenario or make your first agent.")
	http.Redirect(w, r, "/", http.StatusSeeOther)
	return nil
}

func passwordProblem(p string) string {
	switch {
	case len(p) < minPassword:
		return "Use at least " + strconv.Itoa(minPassword) + " characters."
	case len(p) > maxPassword:
		return "Use at most " + strconv.Itoa(maxPassword) + " characters."
	}
	return ""
}

// ---- Form errors ----

// fieldErrors holds one message per form field; "" is for the whole form.
type fieldErrors map[string]string

// errorsOf sorts problems by field, keeping the first of each.
func errorsOf(problems []agent.Problem) fieldErrors {
	e := fieldErrors{}
	for _, p := range problems {
		if _, taken := e[p.Field]; !taken {
			e[p.Field] = p.Message
		}
	}
	return e
}

// formError tells a form that is too large from one that is broken.
func formError(err error) error {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return err
	}
	return errBadInput
}

// ---- Messages after an action ----

type flashMessage struct {
	Kind, Text string
}

const (
	flashOK    = "ok"
	flashError = "error"
)

// flash keeps a message for the next page.
func (s *server) flash(w http.ResponseWriter, r *http.Request, kind, text string) {
	if len(text) > 1000 {
		text = cut(text, 1000)
	}
	value := kind + "." + base64.RawURLEncoding.EncodeToString([]byte(text))
	http.SetCookie(w, s.cookie(r, flashCookie, value, 60))
}

// takeFlash reads the message and removes it.
func (s *server) takeFlash(w http.ResponseWriter, r *http.Request) *flashMessage {
	c, err := r.Cookie(flashCookie)
	if err != nil || c.Value == "" {
		return nil
	}
	http.SetCookie(w, s.cookie(r, flashCookie, "", -1))
	kind, code, _ := strings.Cut(c.Value, ".")
	text, err := base64.RawURLEncoding.DecodeString(code)
	if err != nil || len(text) == 0 {
		return nil
	}
	if kind != flashError {
		kind = flashOK
	}
	return &flashMessage{kind, string(text)}
}

// ---- Local addresses ----

// localPath returns p if it is a page of this server, else "". It stops a
// login link from sending the user to another site.
func localPath(p string) string {
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.ContainsAny(p, "\\\r\n\t") {
		return ""
	}
	u, err := url.Parse(p)
	if err != nil || u.Host != "" || u.Scheme != "" {
		return ""
	}
	return p
}

// refererPath is the path of the page a request came from, if it is ours.
func refererPath(r *http.Request) string {
	u, err := url.Parse(r.Referer())
	if err != nil || u.Host != r.Host {
		return ""
	}
	return u.RequestURI()
}
