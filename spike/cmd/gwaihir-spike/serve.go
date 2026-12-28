package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/spike/engine"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/spike/fetch"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/spike/scenario"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/spike/store"
)

var statusPage = template.Must(template.New("status").Funcs(template.FuncMap{
	"when": func(t time.Time) string {
		if t.IsZero() {
			return "-"
		}
		return t.Format("2006-01-02 15:04:05")
	},
}).Parse(`<!DOCTYPE html>
<html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width">
<title>Gwaihir spike</title>
<style>:root{color-scheme:light dark}body{font:14px system-ui,sans-serif;margin:1rem}table{border-collapse:collapse}td,th{border-bottom:1px solid #8884;padding:.25rem .6rem;text-align:left}</style>
<h1>Gwaihir spike</h1>
<p>Time zone: {{.Zone}}. Runs: {{range $state, $n := .Counts}}{{$state}} {{$n}} {{end}}</p>
<table><tr><th>Agent<th>Type<th>State<th>Schedule<th>Last run<th>Next run<th>Events<th>Last error</tr>
{{range .Agents}}<tr><td>{{.Agent.Name}}<td>{{.Agent.Type}}<td>{{if .Agent.Disabled}}disabled{{else}}{{or .State "not run yet"}}{{end}}<td>{{.Agent.Schedule}}<td>{{when .LastRun}}<td>{{when .Agent.NextRun}}<td>{{.Events}}<td>{{.Error}}</tr>
{{end}}</table></html>
`))

func status(s *store.Store) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		agents, err := s.Statuses(r.Context())
		if err != nil {
			slog.Error("status page", "error", err)
			http.Error(w, "the database could not be read", http.StatusInternalServerError)
			return
		}
		counts, err := s.Counts(r.Context())
		if err != nil {
			slog.Error("status page", "error", err)
			http.Error(w, "the database could not be read", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := statusPage.Execute(w, map[string]any{"Agents": agents, "Counts": counts, "Zone": time.Now().Format("MST")}); err != nil {
			slog.Error("status page", "error", err)
		}
	})
	return mux
}

func serve(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	data := flags.String("data", "data", "data folder")
	listen := flags.String("listen", "127.0.0.1:3000", "address of the status page")
	private := flags.Bool("allow-private", false, "let agents reach private and local addresses")
	if err := flags.Parse(args); err != nil {
		return err
	}
	s, err := store.Open(ctx, *data)
	if err != nil {
		return err
	}
	defer func() { _ = s.Close() }()

	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	server := &http.Server{Handler: status(s), ReadHeaderTimeout: 10 * time.Second}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	served := make(chan error, 1)
	go func() {
		served <- server.Serve(listener)
		cancel()
	}()
	fmt.Fprintf(os.Stderr, "listening on http://%s\n", listener.Addr())

	// Standard output carries only the JSON lines of run starts.
	err = engine.New(s, fetch.New(*private), os.Stdout).Run(ctx)

	closing, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	shut := server.Shutdown(closing)
	if serveErr := <-served; !errors.Is(serveErr, http.ErrServerClosed) {
		return errors.Join(err, serveErr)
	}
	return errors.Join(err, shut)
}

func importFile(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("import", flag.ContinueOnError)
	data := flags.String("data", "data", "data folder")
	start := flags.Bool("start", false, "turn the imported agents on")
	if err := flags.Parse(args); err != nil {
		return err
	}
	// FILE may come before or after the flags.
	var files []string
	for flags.NArg() > 0 {
		files = append(files, flags.Arg(0))
		if err := flags.Parse(flags.Args()[1:]); err != nil {
			return err
		}
	}
	if len(files) != 1 {
		return errUsage
	}
	raw, err := os.ReadFile(files[0])
	if err != nil {
		return err
	}
	plan, err := scenario.Read(raw, *start, time.Now())
	if err != nil {
		return err
	}
	s, err := store.Open(ctx, *data)
	if err != nil {
		return err
	}
	defer func() { _ = s.Close() }()
	if err := scenario.Save(ctx, s, plan); err != nil {
		return err
	}
	totals := map[scenario.Outcome]int{}
	for _, l := range plan.Report {
		totals[l.Outcome]++
		if l.Outcome != scenario.Works {
			fmt.Fprintf(os.Stderr, "%s\n", strings.Join(append([]string{l.Name + " (" + l.Type + "): " + string(l.Outcome)}, l.Problems...), "; "))
		}
	}
	fmt.Printf("%q: %d agents, %d links: %d work, %d need you, %d not supported\n",
		plan.Name, len(plan.Agents), len(plan.Links), totals[scenario.Works], totals[scenario.NeedsYou], totals[scenario.NotSupported])
	return nil
}
