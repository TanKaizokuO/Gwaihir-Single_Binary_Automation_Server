package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agents"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/store"
)

// text is a buffer that a server writes while a test reads.
type text struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (t *text) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.b.Write(p)
}

func (t *text) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.b.String()
}

// site is a whole server on a data folder.
type site struct {
	*testing.T
	dir, base, setup string
	log, notes       *text
	stop             func()
}

const (
	password = "sample-secret-password"
	newWord  = "sample-secret-changed"
)

func serveAt(t *testing.T, dir string, overrides map[string]string) *site {
	t.Helper()
	s := &site{T: t, dir: dir, log: &text{}, notes: &text{}}
	o := ServeOptions{Listen: "127.0.0.1:0", Notes: s.notes}
	o.Log = slog.New(slog.NewTextHandler(s.log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	o.Overrides = map[string]Override{}
	for k, v := range overrides {
		o.Overrides[k] = Override{Value: v, From: "test"}
	}
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- Serve(ctx, dir, o) }()
	s.stop = sync.OnceFunc(func() {
		cancel()
		select {
		case err := <-ended:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(30 * time.Second):
			t.Error("the server did not stop")
		}
	})
	t.Cleanup(s.stop)
	address := regexp.MustCompile(`address=(\S+)`)
	s.wait("the start", func() bool {
		if m := address.FindStringSubmatch(s.log.String()); m != nil {
			s.base = m[1]
		}
		return s.base != ""
	})
	return s
}

func serve(t *testing.T, overrides map[string]string) *site {
	t.Helper()
	s := serveAt(t, t.TempDir(), overrides)
	link := regexp.MustCompile(`http://\S+(/setup/\S+)`)
	s.wait("the setup link", func() bool {
		if m := link.FindStringSubmatch(s.notes.String()); m != nil {
			s.setup = m[1]
		}
		return s.setup != ""
	})
	return s
}

func (s *site) wait(what string, ready func() bool) {
	s.Helper()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ready() {
			return
		}
	}
	s.Fatalf("waited in vain for %s; log:\n%s", what, s.log)
}

// browser is a client with cookies of its own that follows no redirect.
type browser struct {
	*site
	http *http.Client
}

func (s *site) browser() *browser {
	jar, _ := cookiejar.New(nil)
	return &browser{s, &http.Client{Jar: jar, Timeout: 60 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (b *browser) do(method, path string, body io.Reader, header map[string]string) (*http.Response, string) {
	b.Helper()
	req, err := http.NewRequest(method, b.base+path, body)
	if err != nil {
		b.Fatal(err)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	res, err := b.http.Do(req)
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	text, err := io.ReadAll(res.Body)
	if err != nil {
		b.Fatal(err)
	}
	return res, string(text)
}

func (b *browser) get(path string) (*http.Response, string) {
	b.Helper()
	return b.do("GET", path, nil, nil)
}

func (b *browser) post(path string, form ...string) (*http.Response, string) {
	b.Helper()
	v := url.Values{}
	for i := 0; i < len(form); i += 2 {
		v.Add(form[i], form[i+1])
	}
	return b.do("POST", path, strings.NewReader(v.Encode()), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded", "Origin": b.base, "Sec-Fetch-Site": "same-origin"})
}

// admin makes the account and returns its browser.
func (s *site) admin() *browser {
	s.Helper()
	b := s.browser()
	if res, body := b.post(s.setup, "name", "admin", "password", password, "repeat", password); res.StatusCode != 303 {
		s.Fatalf("setup: %d %s", res.StatusCode, body)
	}
	return b
}

func (b *browser) login(word string) int {
	b.Helper()
	res, _ := b.post("/login", "name", "admin", "password", word)
	return res.StatusCode
}

func (b *browser) isIn() bool {
	b.Helper()
	res, _ := b.get("/agents")
	return res.StatusCode == 200
}

// control asks the running server as the commands do.
func (s *site) control() Control {
	s.Helper()
	c, err := Connect(context.Background(), s.dir, false, Options{})
	if err != nil {
		s.Fatal(err)
	}
	if _, remote := c.(*remote); !remote {
		s.Fatal("the running server was not found")
	}
	s.Cleanup(func() { _ = c.Close() })
	return c
}

// raw reads the database file that a server has open.
func (s *site) raw(query func(*store.Store) error) {
	s.Helper()
	// A copy, since the folder is locked.
	dir := s.TempDir()
	f, err := os.Create(filepath.Join(dir, store.FileName))
	if err != nil {
		s.Fatal(err)
	}
	if err := s.control().Backup(context.Background(), f); err != nil {
		s.Fatal(err)
	}
	_ = f.Close()
	db, err := store.Open(context.Background(), dir)
	if err != nil {
		s.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := query(db); err != nil {
		s.Fatal(err)
	}
}

// scenarioFile writes a scenario of agents, given as JSON objects.
func scenarioFile(guid string, links string, agents ...string) []byte {
	return []byte(`{"schema_version":1,"name":"S ` + guid + `","guid":"` + guid + `","links":[` + links + `],"agents":[` + strings.Join(agents, ",") + `]}`)
}

func agentJSON(kind, guid, options string) string {
	return fmt.Sprintf(`{"type":"Agents::%s","guid":%q,"name":%q,"options":%s}`, kind, guid, "Agent "+guid, options)
}

func (s *site) load(start bool, file []byte) Imported {
	s.Helper()
	r, err := s.control().ImportFile(context.Background(), file, start)
	if err != nil {
		s.Fatal(err)
	}
	return r
}

func (s *site) id(guid string) (id int64) {
	s.Helper()
	s.raw(func(db *store.Store) error {
		a, err := db.AgentByGUID(context.Background(), guid)
		id = a.ID
		return err
	})
	return id
}

// ---- The account ----

func TestSetupLinkWorksOnce(t *testing.T) {
	s := serve(t, nil)
	b := s.browser()
	if res, _ := b.get("/setup/wrong"); res.StatusCode != 404 {
		t.Errorf("a wrong link: %d", res.StatusCode)
	}
	if res, _ := b.post("/setup/wrong", "name", "x", "password", password, "repeat", password); res.StatusCode != 404 {
		t.Errorf("a wrong link: %d", res.StatusCode)
	}
	if res, _ := b.post(s.setup, "name", "admin", "password", "short", "repeat", "short"); res.StatusCode != 422 {
		t.Errorf("a short password: %d", res.StatusCode)
	}
	if admin := s.admin(); !admin.isIn() {
		t.Error("the new admin is not signed in")
	}
	if res, _ := b.get(s.setup); res.StatusCode != 404 {
		t.Errorf("the used link: %d", res.StatusCode)
	}
	if res, _ := b.post(s.setup, "name", "thief", "password", newWord, "repeat", newWord); res.StatusCode != 404 || b.isIn() {
		t.Errorf("the used link: %d", res.StatusCode)
	}
	if token := strings.TrimPrefix(s.setup, "/setup/"); strings.Contains(s.log.String(), token) {
		t.Error("the link is in the log")
	}
	s.stop()
	again := serveAt(t, s.dir, nil)
	if strings.Contains(again.notes.String(), "/setup/") {
		t.Error("a second start offers a setup link")
	}
}

func TestTwoPeopleWithTheSetupLink(t *testing.T) {
	s := serve(t, nil)
	won := make(chan int, 4)
	for range 4 {
		b := s.browser()
		go func() {
			res, err := b.http.PostForm(b.base+s.setup, url.Values{"name": {"x"}, "password": {password}, "repeat": {password}})
			if err != nil {
				won <- 0
				return
			}
			_ = res.Body.Close()
			won <- res.StatusCode
		}()
	}
	n := 0
	for range 4 {
		if <-won == 303 {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d accounts were made", n)
	}
}

func TestSessionsAreHashedAndEndWithThePassword(t *testing.T) {
	ctx := context.Background()
	s := serve(t, nil)
	one, two := s.admin(), s.browser()
	if code := two.login(password); code != 303 || !two.isIn() {
		t.Fatalf("login: %d", code)
	}
	u, _ := url.Parse(s.base)
	cookies := two.http.Jar.Cookies(u)
	if len(cookies) != 1 {
		t.Fatalf("cookies %v", cookies)
	}
	var file bytes.Buffer
	if err := s.control().Backup(ctx, &file); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(file.Bytes(), []byte(cookies[0].Value)) || bytes.Contains(file.Bytes(), []byte(password)) {
		t.Error("a session token or the password is in the database")
	}
	// The stored form is no login.
	s.raw(func(db *store.Store) error {
		if _, err := db.Session(ctx, cookies[0].Value); err == nil {
			t.Error("the token itself is stored")
		}
		return nil
	})

	if res, _ := one.post("/settings/password", "current", "wrong", "password", newWord, "repeat", newWord); res.StatusCode != 422 || !two.isIn() {
		t.Errorf("with a wrong password: %d", res.StatusCode)
	}
	if res, body := one.post("/settings/password", "current", password, "password", newWord, "repeat", newWord); res.StatusCode != 303 {
		t.Fatalf("change: %d %s", res.StatusCode, body)
	}
	if !one.isIn() || two.isIn() {
		t.Errorf("after the change: this browser %v, the other %v", one.isIn(), two.isIn())
	}
	if two.login(password) != 401 || two.login(newWord) != 303 {
		t.Error("the old password works, or the new one does not")
	}
	if err := s.control().ResetPassword(ctx, password); err != nil {
		t.Fatal(err)
	}
	if one.isIn() || two.isIn() {
		t.Error("a session outlived reset-password")
	}
	if two.login(password) != 303 {
		t.Error("the reset password does not work")
	}
	if res, _ := two.post("/logout"); res.StatusCode != 303 {
		t.Error("no logout")
	}
	two.http.Jar.SetCookies(u, two.http.Jar.Cookies(u))
	if two.isIn() {
		t.Error("the session outlived the logout")
	}
}

func TestLoginCookieAndSlowdown(t *testing.T) {
	s := serve(t, nil)
	s.admin()
	b := s.browser()
	res, _ := b.post("/login", "name", "admin", "password", password)
	if c := res.Header.Get("Set-Cookie"); !strings.Contains(c, "HttpOnly") || !strings.Contains(c, "SameSite=Lax") {
		t.Errorf("cookie %q", c)
	}
	guess := s.browser()
	_, name := guess.post("/login", "name", "nobody", "password", "wrong-password")
	_, word := guess.post("/login", "name", "admin", "password", "wrong-password")
	if strings.ReplaceAll(name, "nobody", "admin") != word {
		t.Error("the page tells a wrong name from a wrong password")
	}
	for i := range 3 {
		if code := guess.login("wrong-password"); code != 401 {
			t.Fatalf("guess %d: %d", i+3, code)
		}
	}
	res, _ = guess.post("/login", "name", "admin", "password", password)
	if res.StatusCode != 429 || res.Header.Get("Retry-After") == "" || guess.isIn() {
		t.Errorf("after five guesses: %d", res.StatusCode)
	}
	// A header that anybody can send does not give new tries.
	res, _ = guess.do("POST", "/login", strings.NewReader("name=admin&password="+password),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded", "X-Forwarded-For": "192.0.2.7"})
	if res.StatusCode != 429 {
		t.Errorf("with X-Forwarded-For: %d", res.StatusCode)
	}
}

func TestEveryPageNeedsALogin(t *testing.T) {
	s := serve(t, nil)
	s.admin()
	b := s.browser()
	for _, path := range []string{"/", "/agents", "/agents/1", "/agents/1/options", "/agents/new", "/agents/1/edit", "/runs/1", "/events", "/events/1",
		"/scenarios", "/scenarios/import", "/scenarios/1/export/file", "/credentials", "/credentials/set", "/settings", "/nothing"} {
		res, _ := b.get(path)
		if to := res.Header.Get("Location"); res.StatusCode != 303 || !strings.HasPrefix(to, "/login") {
			t.Errorf("%s: %d to %q", path, res.StatusCode, to)
		}
	}
	for _, path := range []string{"/agents/new", "/agents/1/run", "/credentials", "/settings", "/settings/backup", "/settings/password", "/scenarios/import"} {
		if res, _ := b.post(path); res.StatusCode != 303 || res.Header.Get("Location") != "/login" {
			t.Errorf("POST %s: %d", path, res.StatusCode)
		}
	}
	res, _ := b.get("/login?next=//evil.example/")
	csp := res.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "frame-ancestors 'none'") || strings.Contains(csp, "unsafe") ||
		res.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("headers %v", res.Header)
	}
	res, _ = b.post("/login?next=//evil.example/", "name", "admin", "password", password, "next", "//evil.example/")
	if to := res.Header.Get("Location"); to != "/" {
		t.Errorf("the login leads to %q", to)
	}
}

func TestOtherSitesCannotPost(t *testing.T) {
	s := serve(t, nil)
	b := s.admin()
	form := "name=k&value=sample-secret"
	for what, header := range map[string]map[string]string{
		"cross-site":       {"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"},
		"same-site":        {"Sec-Fetch-Site": "same-site"},
		"old browser":      {"Origin": "https://evil.example"},
		"no origin at all": {"Origin": "null"},
	} {
		header["Content-Type"] = "application/x-www-form-urlencoded"
		for _, path := range []string{"/credentials", "/settings", "/settings/password", "/settings/backup", "/login", "/logout", "/agents/new", "/scenarios/import"} {
			if res, _ := b.do("POST", path, strings.NewReader(form), header); res.StatusCode != 403 {
				t.Errorf("%s to %s: %d", what, path, res.StatusCode)
			}
		}
	}
	if _, page := b.get("/credentials"); strings.Contains(page, "“k”") || !b.isIn() {
		t.Error("a refused request did something")
	}
	if res, _ := b.post("/credentials", "name", "k", "value", "sample-secret"); res.StatusCode != 303 {
		t.Errorf("our own form: %d", res.StatusCode)
	}
}

// ---- Webhooks and feeds ----

// exchange sends a request by hand and returns the whole answer but its date.
func (s *site) exchange(path string) string {
	s.Helper()
	c, err := net.Dial("tcp", strings.TrimPrefix(s.base, "http://"))
	if err != nil {
		s.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_, _ = fmt.Fprintf(c, "POST %s HTTP/1.1\r\nHost: x\r\nConnection: close\r\nContent-Type: application/json\r\nContent-Length: 2\r\n\r\n{}", path)
	all, err := io.ReadAll(bufio.NewReader(c))
	if err != nil {
		s.Fatal(err)
	}
	return regexp.MustCompile(`(?m)^Date: .*\r\n`).ReplaceAllString(string(all), "")
}

const hookSecret = "sample-secret-of-a-webhook"

func hookAgent(guid, more string) string {
	return agentJSON("WebhookAgent", guid, `{"secret":"`+hookSecret+`","expected_receive_period_in_days":"1","payload_path":"$"`+more+`}`)
}

func TestWrongWebhookRequestsGetTheSameBytes(t *testing.T) {
	s := serve(t, nil)
	s.load(true, scenarioFile("s", "", hookAgent("on", ""), hookAgent("broken", `,"response":"{% credential gone %}"`),
		agentJSON("DataOutputAgent", "feed", `{"secrets":["`+hookSecret+`"],"expected_receive_period_in_days":"2","template":{"title":"t","item":{"title":"x"}}}`),
		agentJSON("TriggerAgent", "none", `{"expected_receive_period_in_days":"1","message":"m","rules":[{"type":"field==value","path":"x","value":"y"}]}`)))
	s.load(false, scenarioFile("off", "", hookAgent("off", "")))
	path := func(user string, id int64, secret string) string {
		return fmt.Sprintf("/users/%s/web_requests/%d/%s", user, id, secret)
	}
	on := s.id("on")
	if got := s.exchange(path("1", on, hookSecret)); !strings.HasPrefix(got, "HTTP/1.1 201 ") {
		t.Fatalf("the right request: %s", got)
	}
	want := s.exchange(path("1", 9999, hookSecret))
	if !strings.HasPrefix(want, "HTTP/1.1 404 ") || !strings.Contains(want, "sandbox") {
		t.Fatalf("an unknown agent: %s", want)
	}
	for what, p := range map[string]string{
		"disabled":             path("1", s.id("off"), hookSecret),
		"disabled and wrong":   path("1", s.id("off"), "wrong"),
		"wrong secret":         path("1", on, "wrong"),
		"cut secret":           path("1", on, hookSecret[:5]),
		"wrong with a format":  path("1", on, "wrong.json"),
		"wrong secret of feed": path("1", s.id("feed"), "wrong.xml"),
		"broken agent":         path("1", s.id("broken"), "wrong"),
		"no webhook at all":    path("1", s.id("none"), hookSecret),
		"another user":         path("2", on, hookSecret),
		"no number":            "/users/1/web_requests/x/" + hookSecret,
	} {
		if got := s.exchange(p); got != want {
			t.Errorf("%s:\n%s\nwant:\n%s", what, got, want)
		}
	}
	if strings.Contains(s.log.String(), hookSecret) {
		t.Error("the secret is in the log")
	}
}

func TestBodyLimits(t *testing.T) {
	s := serve(t, nil)
	b := s.admin()
	s.load(true, scenarioFile("s", "", hookAgent("on", "")))
	hook := fmt.Sprintf("/users/1/web_requests/%d/%s", s.id("on"), hookSecret)
	sized := func(n int) string { return `{"a":"` + strings.Repeat("x", n-8) + `"}` }
	kind := map[string]string{"Content-Type": "application/json"}
	if res, _ := b.do("POST", hook, strings.NewReader(sized(1<<20)), kind); res.StatusCode != 201 {
		t.Errorf("1 MB: %d", res.StatusCode)
	}
	for _, path := range []string{hook, "/users/1/web_requests/9999/x"} {
		// The second kind of reader has no length, so the body goes in pieces.
		for _, body := range []io.Reader{strings.NewReader(sized(1<<20 + 1)), io.MultiReader(strings.NewReader(sized(1<<20 + 1)))} {
			if res, _ := b.do("POST", path, body, kind); res.StatusCode != 413 {
				t.Errorf("more than 1 MB to %s: %d", path, res.StatusCode)
			}
		}
	}
	form := map[string]string{"Content-Type": "application/x-www-form-urlencoded"}
	for _, path := range []string{"/login", "/credentials", "/settings"} {
		if res, _ := b.do("POST", path, strings.NewReader("name="+strings.Repeat("x", 7<<20)), form); res.StatusCode != 413 {
			t.Errorf("7 MB to %s: %d", path, res.StatusCode)
		}
	}
	upload := "--b\r\nContent-Disposition: form-data; name=\"text\"\r\n\r\n" + strings.Repeat("x", 7<<20) + "\r\n--b--\r\n"
	res, _ := b.do("POST", "/scenarios/import", strings.NewReader(upload), map[string]string{"Content-Type": "multipart/form-data; boundary=b"})
	if res.StatusCode != 413 {
		t.Errorf("7 MB to the import: %d", res.StatusCode)
	}
	if _, err := s.control().ImportFile(context.Background(), append(scenarioFile("big", ""), bytes.Repeat([]byte(" "), 5<<20)...), false); err == nil {
		t.Error("a scenario of more than 5 MB was imported")
	}
}

func TestWebhookRateLimit(t *testing.T) {
	s := serve(t, nil)
	b := s.browser()
	for i := range 2000 {
		if res, _ := b.post("/users/1/web_requests/9999/x"); res.StatusCode == 429 {
			if i < 100 || res.Header.Get("Retry-After") == "" {
				t.Errorf("refused after %d with %v", i, res.Header)
			}
			// Another address is another caller.
			if res, _ := b.post("/users/1/web_requests/9998/x"); res.StatusCode != 404 {
				t.Errorf("another address: %d", res.StatusCode)
			}
			return
		}
	}
	t.Error("2000 requests were let through")
}

func TestAnswersOfAgentsCannotAttackTheBrowser(t *testing.T) {
	s := serve(t, nil)
	b := s.admin()
	evil := `<script>alert(1)</script>`
	headers := `{"Set-Cookie":"gwaihir_session=x","Content-Security-Policy":"default-src *","X-Content-Type-Options":"off","Content-Type":"text/html",
		"Service-Worker-Allowed":"/","Strict-Transport-Security":"max-age=1","Clear-Site-Data":"*","X-Mine":"yes"}`
	options, _ := json.Marshal(evil)
	s.load(true, scenarioFile("s", `{"source":0,"receiver":1}`,
		hookAgent("on", `,"response":`+string(options)+`,"response_headers":`+headers),
		agentJSON("DataOutputAgent", "feed", `{"secrets":["`+hookSecret+`"],"expected_receive_period_in_days":"2","response_headers":`+headers+
			`,"template":{"title":"t","item":{"title":"{{a}}","description":"{{a}}"}}}`)))
	hook := fmt.Sprintf("/users/1/web_requests/%d/%s", s.id("on"), hookSecret)
	feed := fmt.Sprintf("/users/1/web_requests/%d/%s", s.id("feed"), hookSecret)
	body, _ := json.Marshal(map[string]string{"a": evil})
	check := func(what string, res *http.Response) {
		t.Helper()
		h := res.Header
		if h.Get("Content-Security-Policy") != "sandbox; default-src 'none'" || h.Get("X-Content-Type-Options") != "nosniff" ||
			len(h.Values("Content-Security-Policy")) != 1 || h.Get("Set-Cookie") != "" || h.Get("Service-Worker-Allowed") != "" ||
			h.Get("Strict-Transport-Security") != "" || h.Get("Clear-Site-Data") != "" || h.Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("%s: %v", what, h)
		}
	}
	res, _ := b.do("POST", hook, bytes.NewReader(body), map[string]string{"Content-Type": "application/json"})
	if res.StatusCode != 201 || res.Header.Get("X-Mine") != "yes" {
		t.Errorf("webhook: %d %v", res.StatusCode, res.Header)
	}
	check("webhook", res)
	for _, format := range []string{".xml", ".json"} {
		var page string
		s.wait("the event in the feed", func() bool {
			res, page = b.get(feed + format)
			return strings.Contains(page, "alert")
		})
		check("feed "+format, res)
		if format == ".xml" && strings.Contains(page, "<script>") {
			t.Errorf("the feed has a live script: %s", page)
		}
	}
	// The same text on our own pages.
	var event int64
	s.raw(func(db *store.Store) error {
		list, err := db.Events(context.Background(), store.EventFilter{})
		if err == nil {
			event = list.Items[0].ID
		}
		return err
	})
	for _, path := range []string{"/", "/events", fmt.Sprintf("/events/%d", event), fmt.Sprintf("/agents/%d/options", s.id("on"))} {
		if res, page := b.get(path); res.StatusCode != 200 || !strings.Contains(page, "alert(1)") || strings.Contains(page, evil) {
			t.Errorf("%s: %d, live script: %v", path, res.StatusCode, strings.Contains(page, evil))
		}
	}
	// The payload as a file is whole, and no browser shows it as a page.
	res, file := b.get(fmt.Sprintf("/events/%d/payload", event))
	var payload map[string]any
	if err := json.Unmarshal([]byte(file), &payload); err != nil || payload["a"] != evil || res.Header.Get("Content-Type") != "application/json" ||
		!strings.HasPrefix(res.Header.Get("Content-Disposition"), "attachment") || res.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("payload file: %v, %s, %v", err, file, res.Header)
	}
}

// ---- Secrets ----

func TestSecretsCannotBeReadAnywhere(t *testing.T) {
	ctx := context.Background()
	const credential, mailWord = "sample-secret-of-a-credential", "sample-secret-of-the-mail-server"
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("k") == credential {
			w.Header().Set("X-Seen", "yes")
		}
		http.Error(w, "you sent "+r.URL.RawQuery, http.StatusInternalServerError)
	}))
	defer remote.Close()
	s := serve(t, map[string]string{keyAllowed: "127.0.0.1"})
	b := s.admin()
	if res, _ := b.post("/credentials", "name", "k", "value", credential); res.StatusCode != 303 {
		t.Fatalf("credential: %d", res.StatusCode)
	}
	if res, body := b.post("/settings", "zone", "", "base_url", "", "keep_runs", "30", "keep_events", "0", "mail_host", "127.0.0.1", "mail_port", "1",
		"mail_security", "none", "mail_user", "me", "mail_password", mailWord, "mail_from", "me@example.com"); res.StatusCode != 303 {
		t.Fatalf("settings: %d %s", res.StatusCode, body)
	}
	closed := "http://127.0.0.1:1/?k={% credential k %}"
	r := s.load(true, scenarioFile("s", "",
		agentJSON("WebsiteAgent", "status", `{"expected_update_period_in_days":"2","type":"text","mode":"all","url":"`+remote.URL+`/?k={% credential k %}","extract":{"t":{"regexp":"(.*)","index":1}}}`),
		agentJSON("WebsiteAgent", "refused", `{"expected_update_period_in_days":"2","type":"text","mode":"all","url":"`+closed+`","extract":{"t":{"regexp":"(.*)","index":1}}}`),
		agentJSON("RssAgent", "feed", `{"expected_update_period_in_days":"2","url":"`+closed+`","basic_auth":"me:{% credential k %}"}`)))
	var pages strings.Builder
	for _, guid := range []string{"status", "refused", "feed"} {
		path := fmt.Sprintf("/agents/%d", s.id(guid))
		if res, _ := b.post(path + "/run"); res.StatusCode != 303 {
			t.Fatalf("run: %d", res.StatusCode)
		}
		var page string
		s.wait("the run of "+guid, func() bool {
			s.raw(func(db *store.Store) error {
				list, err := db.Runs(ctx, store.RunFilter{Agent: s.id(guid)})
				if err == nil && len(list.Items) > 0 && !list.Items[0].Finished.IsZero() {
					page = fmt.Sprintf("/runs/%d", list.Items[0].ID)
				}
				return err
			})
			return page != ""
		})
		for _, p := range []string{path, path + "/options", path + "/edit", page} {
			res, text := b.get(p)
			if res.StatusCode != 200 {
				t.Errorf("%s: %d", p, res.StatusCode)
			}
			pages.WriteString(text)
		}
		_, text := b.post(path + "/dry-run")
		pages.WriteString(text)
	}
	if !strings.Contains(pages.String(), "[hidden]") {
		t.Error("no run shows where a secret was hidden, so this test proves little")
	}
	for _, p := range []string{"/", "/credentials", "/credentials/set?name=k", "/settings", "/agents",
		fmt.Sprintf("/scenarios/%d/export", r.Scenario.ID), fmt.Sprintf("/scenarios/%d/export/file", r.Scenario.ID)} {
		_, text := b.get(p)
		pages.WriteString(text)
	}
	_, text := b.post("/settings/test-mail", "to", "me@example.com")
	pages.WriteString(text)
	_, text = b.get("/settings")
	pages.WriteString(text)
	_, copied := b.post("/settings/backup")
	if !strings.HasPrefix(copied, "SQLite format 3") {
		t.Error("no backup came")
	}

	hidden := func(where, text string) {
		t.Helper()
		for _, secret := range []string{credential, mailWord, password} {
			if strings.Contains(text, secret) {
				i := strings.Index(text, secret)
				t.Errorf("%q is in %s: …%q", secret, where, text[max(0, i-80):i])
			}
		}
	}
	hidden("a page", pages.String())
	hidden("the backup", copied)
	hidden("the log", s.log.String())
	files := func() {
		t.Helper()
		list, err := os.ReadDir(s.dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range list {
			if f.Type().IsRegular() {
				raw, err := os.ReadFile(filepath.Join(s.dir, f.Name()))
				if err != nil {
					t.Fatal(err)
				}
				hidden("the file "+f.Name(), string(raw))
				if info, err := f.Info(); err != nil || info.Mode().Perm()&0o077 != 0 {
					t.Errorf("%s can be read by others: %v", f.Name(), info.Mode())
				}
			}
		}
	}
	files()
	s.stop()
	files()
}
