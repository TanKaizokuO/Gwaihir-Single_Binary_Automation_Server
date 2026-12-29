package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/store"
)

// The test binary is the program itself when this variable is set.
const asProgram = "GWAIHIR_TEST_AS_PROGRAM"

func TestMain(m *testing.M) {
	if os.Getenv(asProgram) != "" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type output struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.b.Write(p)
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.b.String()
}

func program(t *testing.T, args ...string) (*exec.Cmd, *output) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	out := &output{}
	c := exec.Command(self, args...)
	c.Env = append(os.Environ(), asProgram+"=1")
	c.Stdout, c.Stderr = out, out
	return c, out
}

// execute runs the program to its end and returns the exit code.
func execute(t *testing.T, args ...string) (int, string) {
	t.Helper()
	c, out := program(t, args...)
	err := c.Run()
	var e *exec.ExitError
	if err != nil && !errors.As(err, &e) {
		t.Fatal(err)
	}
	return c.ProcessState.ExitCode(), out.String()
}

// server starts the program as a server and waits until it listens.
func server(t *testing.T, dir string) (*exec.Cmd, string, *output) {
	t.Helper()
	c, out := program(t, "serve", "--data", dir, "--listen", "127.0.0.1:0", "--allowed-addresses", "127.0.0.1")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if c.ProcessState == nil {
			_ = c.Process.Kill()
			_ = c.Wait()
		}
	})
	address := regexp.MustCompile(`address=(http\S+)`)
	var base string
	wait(t, "the server", func() bool {
		if m := address.FindStringSubmatch(out.String()); m != nil {
			base = m[1]
		}
		return base != ""
	})
	return c, base, out
}

func wait(t *testing.T, what string, ready func() bool) {
	t.Helper()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ready() {
			return
		}
	}
	t.Fatalf("waited in vain for %s", what)
}

func scenarioFile(t *testing.T, address string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "s.json")
	text := fmt.Sprintf(`{"schema_version":1,"name":"S","guid":"s","links":[{"source":0,"receiver":1}],"agents":[
		{"type":"Agents::WebhookAgent","guid":"hook","name":"hook","options":{"secret":"sample-secret-of-a-webhook","expected_receive_period_in_days":"1","payload_path":"$"}},
		{"type":"Agents::PostAgent","guid":"post","name":"post","options":{"post_url":%q,"expected_receive_period_in_days":"1","payload":{"a":"{{a}}"}}}]}`, address)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestKilledDuringARun(t *testing.T) {
	ctx := context.Background()
	arrived, leave := make(chan struct{}, 8), make(chan struct{})
	target := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		select {
		case <-leave:
		case <-r.Context().Done():
		}
	}))
	defer target.Close()
	defer close(leave)
	dir := t.TempDir()
	c, base, out := server(t, dir)
	if code, text := execute(t, "import", scenarioFile(t, target.URL), "--start", "--data", dir); code != 0 {
		t.Fatalf("import: %d %s", code, text)
	}
	res, err := http.Post(base+"/users/1/web_requests/1/sample-secret-of-a-webhook", "application/json", strings.NewReader(`{"a":1}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	select {
	case <-arrived:
	case <-time.After(15 * time.Second):
		t.Fatalf("the receiver did not run: %s", out)
	}
	if err := c.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = c.Wait()

	// The next start marks the run as failed, plans a retry and serves again.
	_, base, out = server(t, dir)
	if res, err := http.Get(base + "/healthz"); err != nil || res.StatusCode != 200 {
		t.Errorf("health: %v, %v", res, err)
	}
	var s *store.Store
	var list store.Paged[store.Run]
	wait(t, "the end of the run that was cut", func() bool {
		folder := t.TempDir() // the folder of the server is locked, so look at a backup
		if code, text := execute(t, "backup", filepath.Join(folder, store.FileName), "--data", dir); code != 0 {
			t.Fatalf("backup: %d %s; %s", code, text, out)
		}
		if s, err = store.Open(ctx, folder); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		post, err := s.AgentByGUID(ctx, "post")
		if err != nil {
			t.Fatal(err)
		}
		if list, err = s.Runs(ctx, store.RunFilter{Agent: post.ID}); err != nil {
			t.Fatal(err)
		}
		return len(list.Items) == 2
	})
	retry, cut := list.Items[0], list.Items[1]
	if cut.State != store.Failed || !strings.Contains(cut.Error, "server stopped") || len(cut.EventIDs) != 1 {
		t.Errorf("the run that was cut: %+v", cut)
	}
	if retry.Attempt != 1 || len(retry.EventIDs) != 1 || retry.EventIDs[0] != cut.EventIDs[0] || !retry.Started.IsZero() {
		t.Errorf("its retry: %+v", retry)
	}
	if n, err := s.CountEvents(ctx, 1); err != nil || n != 1 {
		t.Errorf("%d events, %v", n, err)
	}
}

func TestExitCodesAndMessages(t *testing.T) {
	dir := t.TempDir()
	notScenario := filepath.Join(t.TempDir(), "x.json")
	if err := os.WriteFile(notScenario, []byte(`[1]`), 0o600); err != nil {
		t.Fatal(err)
	}
	file := scenarioFile(t, "http://out.example/")
	for _, x := range []struct {
		code int
		says string
		args []string
	}{
		{0, "gwaihir import", []string{"help"}},
		{1, "no command", []string{"fly"}},
		{0, "", []string{"import", file, "--check", "--data", filepath.Join(dir, "none")}},
		{2, "", []string{"import", notScenario, "--data", dir}},
		{0, "", []string{"import", file, "--data", dir}},
		{2, "", []string{"export", "nothing", "--data", dir}},
		{0, `"guid"`, []string{"export", "S", "--data", dir}},
		{0, "", []string{"backup", filepath.Join(t.TempDir(), "copy.db"), "--data", dir}},
	} {
		if code, text := execute(t, x.args...); code != x.code || !strings.Contains(text, x.says) {
			t.Errorf("%q: %d %s", x.args, code, text)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "none")); !errors.Is(err, os.ErrNotExist) {
		t.Error("--check made a data folder")
	}
	_, _, _ = server(t, dir)
	if code, text := execute(t, "serve", "--data", dir, "--listen", "127.0.0.1:0"); code != 1 || strings.Contains(text, "panic") {
		t.Errorf("a second server: %d %s", code, text)
	} else {
		t.Log(text)
	}
	newer := t.TempDir()
	s, err := store.Open(context.Background(), newer)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	path := filepath.Join(newer, store.FileName)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw[63] = 99 // the last byte of user_version in the header of SQLite
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, text := execute(t, "serve", "--data", newer, "--listen", "127.0.0.1:0"); code != 1 || !strings.Contains(text, "newer") {
		t.Errorf("a newer database: %d %s", code, text)
	}
}

func TestOnlyServeMakesADataFolder(t *testing.T) {
	file := scenarioFile(t, "http://out.example/")
	commands := func(importToo bool) [][]string {
		list := [][]string{
			{"export", "S"},
			{"backup", filepath.Join(t.TempDir(), "copy.db")},
			{"reset-password"},
			{"run", "hook", "--dry"},
		}
		if importToo {
			list = append(list, []string{"import", file}, []string{"import", file, "--start"})
		}
		return list
	}
	in := func(dir string, args []string) {
		t.Helper()
		c, out := program(t, args...)
		c.Dir, c.Env = dir, append(c.Env, "GWAIHIR_DATA=") // the default, ./data
		var e *exec.ExitError
		if err := c.Run(); err != nil && !errors.As(err, &e) {
			t.Fatal(err)
		}
		if code := c.ProcessState.ExitCode(); code != 1 || !strings.Contains(out.String(), "there is no data folder") {
			t.Errorf("%q: %d %s", args, code, out)
		}
	}
	entries := func(dir string) (names []string) {
		t.Helper()
		list, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range list {
			names = append(names, e.Name())
		}
		return names
	}
	for _, args := range commands(true) {
		dir := t.TempDir()
		in(dir, args)
		if made := entries(dir); len(made) != 0 {
			t.Errorf("%q made %v", args, made)
		}
	}
	// A folder without a database holds nothing to read or change.
	for _, args := range commands(false) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "data"), 0o700); err != nil {
			t.Fatal(err)
		}
		in(dir, args)
		if made := entries(filepath.Join(dir, "data")); len(made) != 0 {
			t.Errorf("%q made %v in ./data", args, made)
		}
	}
}
