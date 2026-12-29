package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/web"
)

// ServeOptions set up the server.
type ServeOptions struct {
	Options
	Listen     string
	TrustProxy bool
	// Notes gets the lines meant for the person at the terminal, such as the
	// setup link.
	Notes io.Writer
}

const (
	stopWait  = 25 * time.Second // for open requests
	writeWait = time.Minute      // without any progress
)

// Serve opens a data folder and serves it until ctx ends. Then it lets running
// work finish and closes everything.
func Serve(ctx context.Context, dir string, o ServeOptions) (err error) {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	a, err := Open(ctx, dir, o.Options)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, a.Close()) }()

	public, err := net.Listen("tcp", o.Listen)
	if err != nil {
		return fmt.Errorf("cannot listen on %s: %w", o.Listen, err)
	}
	defer func() { _ = public.Close() }()
	local := localURL(public.Addr())
	a.local.Store(&local)

	var handler atomic.Pointer[http.Handler]
	build := func() {
		h := web.New(a, web.Options{Log: o.Log, Version: o.Version, BaseURL: a.live.Load().baseURL, TrustProxy: o.TrustProxy})
		handler.Store(&h)
	}
	a.rebuilt = build
	build()
	site := &http.Server{
		Handler: patient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			(*handler.Load()).ServeHTTP(w, r)
		})),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       time.Minute,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          slog.NewLogLogger(o.Log.Handler(), slog.LevelDebug),
	}

	socket, forget, err := listenControl(dir)
	if err != nil {
		return fmt.Errorf("cannot open the control socket: %w", err)
	}
	defer forget()
	defer func() { _ = socket.Close() }()
	commands := &http.Server{Handler: a.controlHandler(o.Log), ReadHeaderTimeout: 10 * time.Second}

	ctx, stop := context.WithCancel(ctx)
	defer stop()
	ended := make(chan error, 3)
	run := func(what string, f func() error) {
		go func() {
			err := f()
			if errors.Is(err, http.ErrServerClosed) || errors.Is(err, context.Canceled) {
				err = nil
			}
			if err != nil {
				err = fmt.Errorf("%s: %w", what, err)
			}
			stop() // one that ends takes the others with it
			ended <- err
		}()
	}
	run("engine", func() error { return a.engine.Run(ctx) })
	run("web server", func() error { return site.Serve(public) })
	run("control socket", func() error { return commands.Serve(socket) })

	o.Log.Info("Gwaihir is running", "address", local, "data", dir, "version", o.Version)
	a.greet(ctx, o.Notes, public.Addr(), local)

	<-ctx.Done()
	o.Log.Info("stopping; running agents may finish")
	limit, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopWait)
	defer cancel()
	for _, s := range []*http.Server{site, commands} {
		go func() {
			if s.Shutdown(limit) != nil {
				_ = s.Close()
			}
		}()
	}
	for range 3 {
		err = errors.Join(err, <-ended)
	}
	// Serve returns when shutting down begins. Wait for its end too.
	if site.Shutdown(limit) != nil {
		_ = site.Close()
	}
	if commands.Shutdown(limit) != nil {
		_ = commands.Close()
	}
	o.Log.Info("stopped")
	return err
}

// greet tells the person at the terminal what they need to know.
func (a *App) greet(ctx context.Context, w io.Writer, addr net.Addr, local string) {
	if w == nil {
		return
	}
	if tcp, ok := addr.(*net.TCPAddr); ok && !tcp.IP.IsLoopback() {
		fmt.Fprintln(w, "Other computers can reach this server. Put a proxy with HTTPS in front of it; see docs/security.md.")
	}
	fresh, err := a.NeedsSetup(ctx)
	if err != nil {
		a.log.Error("cannot read the account", "error", err)
		return
	}
	if fresh {
		if u := a.live.Load().baseURL; u != "" {
			local = u
		}
		fmt.Fprintf(w, "\nThere is no account yet. Open this link to create it. It works once, until the server stops:\n\n  %s/setup/%s\n\n",
			local, url.PathEscape(a.setup.Token()))
	}
}

// localURL is the address of a listener as a browser on this machine needs it.
func localURL(addr net.Addr) string {
	host, port, err := net.SplitHostPort(addr.String())
	if err != nil {
		return "http://" + addr.String()
	}
	if ip := net.ParseIP(host); ip == nil || ip.IsUnspecified() {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}

// patient drops a client that takes nothing for a minute. There is no limit on
// the whole answer, since a backup may be long.
func patient(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := &patientWriter{ResponseWriter: w, control: http.NewResponseController(w)}
		next.ServeHTTP(p, r)
		// What is still in the buffer goes out after this. It also replaces the
		// limit of an earlier request on the same connection.
		_ = p.control.SetWriteDeadline(time.Now().Add(writeWait))
	})
}

type patientWriter struct {
	http.ResponseWriter
	control *http.ResponseController
	set     time.Time
}

func (p *patientWriter) Write(b []byte) (int, error) {
	if now := time.Now(); now.Sub(p.set) > time.Second {
		p.set = now
		_ = p.control.SetWriteDeadline(now.Add(writeWait))
	}
	return p.ResponseWriter.Write(b)
}

func (p *patientWriter) Unwrap() http.ResponseWriter { return p.ResponseWriter }
