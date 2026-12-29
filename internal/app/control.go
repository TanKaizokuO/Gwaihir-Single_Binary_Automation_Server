package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/scenario"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/store"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/web"
)

// Checked is an import report for the terminal.
type Checked struct {
	Text string
	OK   bool // every agent would work
}

// Imported is what an import from the terminal did.
type Imported struct {
	web.ImportResult
	Text string // the report
}

// Control is what the commands ask for, either of an open data folder (App) or
// of the server that has it open (over the socket).
type Control interface {
	CheckFile(ctx context.Context, data []byte) (Checked, error)
	ImportFile(ctx context.Context, data []byte, start bool) (Imported, error)
	ExportNamed(ctx context.Context, name string) (web.Export, error)
	DryRunNamed(ctx context.Context, name, event string) (web.DryRunResult, error)
	Backup(ctx context.Context, w io.Writer) error
	ResetPassword(ctx context.Context, password string) error
	Close() error
}

// ErrNotScenario marks a file that is not a scenario.
var ErrNotScenario = errNotScenario

// CheckFile reports what an import would do. It changes nothing.
func (a *App) CheckFile(ctx context.Context, data []byte) (Checked, error) {
	up, err := a.parse(ctx, data)
	if err != nil {
		return Checked{}, err
	}
	have, err := a.existing(ctx, up.file)
	if err != nil {
		return Checked{}, err
	}
	r := scenario.Check(up.file, have)
	return Checked{Text: reportText(r, up), OK: r.OK()}, nil
}

// ImportFile imports a scenario. For agents that are here already, the file
// wins.
func (a *App) ImportFile(ctx context.Context, data []byte, start bool) (Imported, error) {
	up, err := a.parse(ctx, data)
	if err != nil {
		return Imported{}, err
	}
	res, r, err := a.save(ctx, up, web.ImportChoice{Start: start})
	if err != nil {
		return Imported{}, err
	}
	return Imported{ImportResult: res, Text: reportText(r, up)}, nil
}

func reportText(r *scenario.Report, up upload) string {
	if list := fileHosts(up.file); len(list) > 0 {
		r.Warnings = append(r.Warnings, "It contacts: "+strings.Join(list, ", "))
	}
	for i := range r.Agents {
		if key := up.made[r.Agents[i].GUID]; key != "" {
			r.Agents[i].Warnings = append(r.Agents[i].Warnings, fmt.Sprintf("The file has no %q, so it gets a random one.", key))
		}
	}
	return r.Text()
}

// ExportNamed exports the scenario with this name, guid or number.
func (a *App) ExportNamed(ctx context.Context, name string) (web.Export, error) {
	s, err := a.findScenario(ctx, name)
	if err != nil {
		return web.Export{}, err
	}
	return a.ExportScenario(ctx, s.ID)
}

// DryRunNamed makes a dry run of the agent with this name, guid or number.
func (a *App) DryRunNamed(ctx context.Context, name, event string) (web.DryRunResult, error) {
	x, err := a.findAgent(ctx, name)
	if err != nil {
		return web.DryRunResult{}, err
	}
	return a.DryRun(ctx, web.DryRunRequest{Form: web.AgentForm{ID: x.ID}, Event: event})
}

// ---- The socket ----

const (
	socketName = "gwaihir.sock"
	maxBody    = 8 << 20
)

// ErrNoFolder means that the data folder does not exist or holds no database.
var ErrNoFolder = errors.New("there is no data folder")

// Connect returns the running server of a data folder, or else opens the
// folder itself. It never makes a folder; only Serve does. A folder without a
// database is refused too, unless start says to make one in it.
func Connect(ctx context.Context, dir string, start bool, o Options) (Control, error) {
	path, done := reachable(filepath.Join(dir, socketName))
	if conn, err := net.DialTimeout("unix", path, 2*time.Second); err == nil {
		_ = conn.Close()
		t := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", path)
		}}
		return &remote{http: &http.Client{Transport: t}, done: done}, nil
	}
	done()
	needed := dir
	if !start {
		needed = filepath.Join(dir, store.FileName)
	}
	_, err := os.Stat(dir)
	if err == nil {
		_, err = os.Stat(needed)
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w at %s; name yours with --data, or start the server once to make one", ErrNoFolder, dir)
	}
	a, err := Open(ctx, dir, o)
	if errors.Is(err, store.ErrLocked) {
		return nil, fmt.Errorf("%w, and it does not answer; it may be starting, stopping or another command: try again", err)
	}
	if err != nil {
		return nil, err
	}
	return a, nil
}

// failure is an error on its way through the socket.
type failure struct {
	Kind     string
	Message  string
	Problems []agent.Problem
}

const (
	kindMissing  = "missing"
	kindFile     = "file"
	kindRefused  = "refused"
	kindProblems = "problems"
	kindOther    = "other"
)

func (f failure) Error() string { return f.Message }

func (f failure) Unwrap() error {
	switch f.Kind {
	case kindMissing:
		return web.ErrNotFound
	case kindFile:
		return errNotScenario
	case kindRefused:
		return &web.UserError{Message: f.Message}
	case kindProblems:
		return &web.FormError{Problems: f.Problems}
	}
	return nil
}

func toFailure(err error) failure {
	f := failure{Kind: kindOther, Message: err.Error()}
	var refused *web.UserError
	var form *web.FormError
	switch {
	case errors.Is(err, web.ErrNotFound):
		f.Kind = kindMissing
	case errors.Is(err, errNotScenario):
		f.Kind = kindFile
	case errors.As(err, &refused):
		f.Kind = kindRefused
	case errors.As(err, &form):
		f.Kind, f.Problems = kindProblems, form.Problems
	}
	return f
}

// ask is the body of every request on the socket.
type ask struct {
	Name, Event, Password string
	Data                  []byte
	Start                 bool
}

// controlHandler answers the commands. Whoever can open the socket may do
// everything, so its file belongs to the user alone.
func (a *App) controlHandler(log *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	handle := func(path string, do func(ctx context.Context, q ask) (any, error)) {
		mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
			var q ask
			err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&q)
			var out any
			if err == nil {
				out, err = do(r.Context(), q)
			}
			w.Header().Set("Content-Type", "application/json")
			if err != nil {
				w.WriteHeader(http.StatusUnprocessableEntity)
				out = toFailure(err)
			}
			if err := json.NewEncoder(w).Encode(out); err != nil {
				log.Warn("a command got no answer", "error", err)
			}
		})
	}
	handle("/check", func(ctx context.Context, q ask) (any, error) { return a.CheckFile(ctx, q.Data) })
	handle("/import", func(ctx context.Context, q ask) (any, error) { return a.ImportFile(ctx, q.Data, q.Start) })
	handle("/export", func(ctx context.Context, q ask) (any, error) { return a.ExportNamed(ctx, q.Name) })
	handle("/dry-run", func(ctx context.Context, q ask) (any, error) { return a.DryRunNamed(ctx, q.Name, q.Event) })
	handle("/reset-password", func(ctx context.Context, q ask) (any, error) { return struct{}{}, a.ResetPassword(ctx, q.Password) })
	mux.HandleFunc("POST /backup", func(w http.ResponseWriter, r *http.Request) {
		c := &counted{w: w}
		err := a.Backup(r.Context(), c)
		switch {
		case err == nil:
		case c.begun:
			log.Error("backup broke off", "error", err)
			panic(http.ErrAbortHandler) // so that the command sees a broken answer
		default:
			w.WriteHeader(http.StatusUnprocessableEntity)
			_ = json.NewEncoder(w).Encode(toFailure(err))
		}
	})
	return mux
}

type counted struct {
	w     io.Writer
	begun bool
}

func (c *counted) Write(p []byte) (int, error) {
	c.begun = true
	return c.w.Write(p)
}

// remote is a server that has the data folder open.
type remote struct {
	http *http.Client
	done func()
}

func (r *remote) post(ctx context.Context, path string, q ask) (*http.Response, error) {
	body, err := json.Marshal(q)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://gwaihir"+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	res, err := r.http.Do(req)
	if err != nil {
		var u *url.Error
		if errors.As(err, &u) {
			err = u.Err
		}
		return nil, fmt.Errorf("the running server did not answer: %w", err)
	}
	if res.StatusCode == http.StatusOK {
		return res, nil
	}
	defer func() { _ = res.Body.Close() }()
	var f failure
	if err := json.NewDecoder(res.Body).Decode(&f); err != nil {
		return nil, fmt.Errorf("the running server answered with status %d; is it another version?", res.StatusCode)
	}
	return nil, f
}

func call[T any](ctx context.Context, r *remote, path string, q ask) (out T, err error) {
	res, err := r.post(ctx, path, q)
	if err != nil {
		return out, err
	}
	defer func() { _ = res.Body.Close() }()
	return out, json.NewDecoder(res.Body).Decode(&out)
}

func (r *remote) CheckFile(ctx context.Context, data []byte) (Checked, error) {
	return call[Checked](ctx, r, "/check", ask{Data: data})
}

func (r *remote) ImportFile(ctx context.Context, data []byte, start bool) (Imported, error) {
	return call[Imported](ctx, r, "/import", ask{Data: data, Start: start})
}

func (r *remote) ExportNamed(ctx context.Context, name string) (web.Export, error) {
	return call[web.Export](ctx, r, "/export", ask{Name: name})
}

func (r *remote) DryRunNamed(ctx context.Context, name, event string) (web.DryRunResult, error) {
	return call[web.DryRunResult](ctx, r, "/dry-run", ask{Name: name, Event: event})
}

func (r *remote) ResetPassword(ctx context.Context, password string) error {
	_, err := call[struct{}](ctx, r, "/reset-password", ask{Password: password})
	return err
}

func (r *remote) Backup(ctx context.Context, w io.Writer) error {
	res, err := r.post(ctx, "/backup", ask{})
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if _, err := io.Copy(w, res.Body); err != nil {
		return fmt.Errorf("the backup broke off: %w", err)
	}
	return nil
}

func (r *remote) Close() error {
	r.http.CloseIdleConnections()
	r.done()
	return nil
}

// listenControl opens the socket. The caller holds the lock on the folder, so
// a socket that is there was left behind.
func listenControl(dir string) (net.Listener, func(), error) {
	full := filepath.Join(dir, socketName)
	if err := os.Remove(full); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, nil, err
	}
	path, done := reachable(full)
	defer done()
	l, err := listenPrivate(path)
	if err != nil {
		return nil, nil, err
	}
	l.SetUnlinkOnClose(false) // the short path may be gone by then
	return l, func() { _ = os.Remove(full) }, nil
}

// maxSocketPath is safe on every system: Linux takes 107 bytes, others 103.
const maxSocketPath = 100

// reachable returns a path to the socket that is short enough for the system.
func reachable(path string) (string, func()) {
	nothing := func() {}
	if len(path) <= maxSocketPath {
		return path, nothing
	}
	if full, err := filepath.Abs(path); err == nil {
		if cwd, err := os.Getwd(); err == nil {
			if short, err := filepath.Rel(cwd, full); err == nil && len(short) <= maxSocketPath {
				return short, nothing
			}
		}
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return path, nothing
	}
	short := fmt.Sprintf("/proc/self/fd/%d", d.Fd())
	if _, err := os.Stat(short); err != nil {
		_ = d.Close()
		return path, nothing
	}
	return short + "/" + filepath.Base(path), func() { _ = d.Close() }
}
