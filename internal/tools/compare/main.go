// Command compare runs the cases of compare/ through the internal packages and
// compares the results with the answers real Huginn gave.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	_ "github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agents"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/fetch"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/liquid"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

// intended lists where Gwaihir differs from Huginn on purpose. These cases are
// counted apart and never as matches.
var intended = map[string]string{
	"website/charset-none-utf8":    "Huginn garbles UTF-8 text sent without a charset; Gwaihir keeps it",
	"website/charset-xml-conflict": "Huginn garbles text when the XML declaration and the header disagree; Gwaihir keeps it",
	"liquid/increment-tag":         "Huginn crashes on the increment tag; Gwaihir renders it",
}

// caseHost is where the cases expect their documents.
const caseHost = "127.0.0.2:8099"

var kinds = []string{"liquid", "website", "trigger"}

// result is one compared case.
type result struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Pass bool   `json:"pass"`
	// Intended says why a difference is on purpose.
	Intended string `json:"intended_difference,omitempty"`
	// ErrorsInBoth: both sides failed; the messages are not compared.
	ErrorsInBoth bool   `json:"errors_in_both,omitempty"`
	Want         string `json:"want,omitempty"`
	Got          string `json:"got,omitempty"`
	WantError    string `json:"want_error,omitempty"`
	GotError     string `json:"got_error,omitempty"`
}

type answer struct {
	output any
	err    error
}

type compareRun struct {
	cases string
	now   time.Time
	docs  map[string]*document
	local string
	http  *fetch.Client
}

type document struct {
	body        []byte
	contentType string
	status      int
}

func readMap(path string) (*value.Map, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	m := value.NewMap()
	if err := m.UnmarshalJSON(raw); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return m, nil
}

func asMap(v any) *value.Map {
	m, _ := v.(*value.Map)
	return m
}

func asList(v any) []any {
	l, _ := v.([]any)
	return l
}

// sameJSON is equality of JSON values: the order of keys does not matter, but
// 1 and 1.0 and "1" are three different values.
func sameJSON(a, b any) bool {
	switch x := a.(type) {
	case *value.Map:
		y, ok := b.(*value.Map)
		if !ok || x.Len() != y.Len() {
			return false
		}
		for _, k := range x.Keys() {
			v, ok := y.Lookup(k)
			if !ok || !sameJSON(x.Get(k), v) {
				return false
			}
		}
		return true
	case []any:
		y, ok := b.([]any)
		return ok && slices.EqualFunc(x, y, sameJSON)
	case *big.Int:
		y, ok := b.(*big.Int)
		return ok && x.Cmp(y) == 0
	}
	switch b.(type) {
	case *value.Map, []any, *big.Int:
		return false
	}
	return a == b
}

// canonical makes a result look like it does after a trip through JSON.
func canonical(v any) any {
	out, err := value.Decode([]byte(value.Dump(v)))
	if err != nil {
		return v
	}
	return out
}

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "compare:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, w io.Writer) error {
	flags := flag.NewFlagSet("compare", flag.ContinueOnError)
	cases := flags.String("cases", "compare/cases", "folder with the cases")
	golden := flags.String("golden", "compare/golden", "folder with Huginn's answers")
	out := flags.String("json", "", "file to write the results to")
	if err := flags.Parse(args); err != nil {
		return err
	}

	// The clock and zone Huginn had when it answered.
	source, err := readMap(filepath.Join(*golden, "SOURCE.json"))
	if err != nil {
		return fmt.Errorf("no golden answers: %w", err)
	}
	now, err := time.Parse(time.RFC3339, value.ToS(source.Get("clock")))
	if err != nil {
		return err
	}
	zone, ok := map[string]string{"Pacific Time (US & Canada)": "America/Los_Angeles", "UTC": "UTC"}[value.ToS(source.Get("rails_time_zone"))]
	if !ok {
		return errors.New("unknown time zone in SOURCE.json")
	}
	location, err := time.LoadLocation(zone)
	if err != nil {
		return err
	}
	c := &compareRun{cases: *cases, now: now.In(location), docs: map[string]*document{}, http: fetch.New(true)}
	stop, err := c.serveDocuments()
	if err != nil {
		return err
	}
	defer stop()

	var results []result
	missing := 0
	for _, kind := range kinds {
		files, err := filepath.Glob(filepath.Join(*cases, kind, "*.json"))
		if err != nil {
			return err
		}
		for _, file := range files {
			one, err := readMap(file)
			if err != nil {
				return err
			}
			id := strings.TrimSuffix(filepath.Base(file), ".json")
			want, err := readMap(filepath.Join(*golden, kind, id+".json"))
			if errors.Is(err, os.ErrNotExist) {
				missing++
				continue
			} else if err != nil {
				return err
			}
			runCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			got := c.run(runCtx, kind, one)
			cancel()
			results = append(results, judge(kind, id, want, got))
		}
	}
	return report(w, *out, results, missing)
}

func judge(kind, id string, want *value.Map, got answer) result {
	r := result{Kind: kind, ID: id}
	wantError, gotError := "", ""
	if e := want.Get("error"); e != nil {
		wantError = value.ToS(e)
	}
	if got.err != nil {
		gotError = got.err.Error()
	}
	output := canonical(got.output)
	r.Pass = (wantError == "") == (gotError == "") && sameJSON(want.Get("output"), output)
	r.ErrorsInBoth = wantError != "" && gotError != ""
	if !r.Pass {
		r.Intended = intended[kind+"/"+id]
		r.Want, r.Got = value.Dump(want.Get("output")), value.Dump(output)
	}
	if !r.Pass || r.ErrorsInBoth {
		r.WantError, r.GotError = wantError, gotError
	}
	return r
}

// serveDocuments serves the website cases' documents as compare/testserver
// does, on a free loopback port.
func (c *compareRun) serveDocuments() (stop func(), err error) {
	files, err := filepath.Glob(filepath.Join(c.cases, "website", "*.json"))
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		one, err := readMap(file)
		if err != nil {
			return nil, err
		}
		d := asMap(one.Get("document"))
		if d == nil {
			continue
		}
		name := value.ToS(d.Get("file"))
		body, err := os.ReadFile(filepath.Join(c.cases, filepath.FromSlash(name)))
		if err != nil {
			return nil, err
		}
		status := int(value.ToF(d.Get("status")))
		if status == 0 {
			status = http.StatusOK
		}
		c.docs["/case/"+value.ToS(one.Get("id"))+"/"+filepath.Base(name)] = &document{body, value.ToS(d.Get("content_type")), status}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	c.local = listener.Addr().String()
	server := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d, ok := c.docs[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", d.contentType)
		w.WriteHeader(d.status)
		_, _ = w.Write(d.body)
	})}
	go func() { _ = server.Serve(listener) }()
	return func() { _ = server.Close() }, nil
}

func (c *compareRun) fetch(ctx context.Context, r fetch.Request) (*fetch.Response, error) {
	u, err := url.Parse(r.URL)
	if err != nil {
		return nil, err
	}
	if u.Host != caseHost {
		return nil, fmt.Errorf("compare does not reach %s", strconv.Quote(u.Host))
	}
	u.Host = c.local
	r.URL = u.String()
	res, err := c.http.Do(ctx, r)
	if err != nil {
		return nil, err
	}
	res.URL = strings.Replace(res.URL, c.local, caseHost, 1)
	return res, nil
}

// run gives a case to the code under test. What Huginn would have read from
// its database goes through value.Stored, as the store does it.
func (c *compareRun) run(ctx context.Context, kind string, one *value.Map) (got answer) {
	defer func() {
		if r := recover(); r != nil {
			got = answer{err: fmt.Errorf("panic: %v", r)}
		}
	}()
	options := value.StoredMap(asMap(one.Get("options")))
	if options == nil {
		options = value.NewMap()
	}
	self := &liquid.Agent{Name: "Case agent", Options: options, Memory: value.NewMap()}
	source := &liquid.Agent{Name: "Case source", Type: "ManualEventAgent", Options: value.NewMap(), Memory: value.NewMap()}
	scope := &liquid.Scope{Agent: self, Now: func() time.Time { return c.now }}

	if kind == "liquid" {
		self.Type = "ManualEventAgent"
		credentials := asMap(options.Get("credentials"))
		options = options.Clone()
		options.Delete("credentials")
		self.Options = value.StoredMap(value.NewMap("payload", value.NewMap()).Merge(options))
		scope.Credential = func(name string) string { return value.ToS(credentials.Get(name)) }
		s := scope.With(value.StoredMap(asMap(one.Get("context"))), c.now)
		s.Source = source
		out, err := liquid.Render(ctx, value.ToS(one.Get("template")), s)
		return answer{out, err}
	}

	self.Type = map[string]string{"website": "WebsiteAgent", "trigger": "TriggerAgent"}[kind]
	a, _, ok := agent.Lookup(self.Type)
	if !ok {
		return answer{[]any{}, fmt.Errorf("no agent type %s", self.Type)}
	}
	if problems := a.Validate(options); len(problems) > 0 {
		return answer{[]any{}, fmt.Errorf("validation: %s", problems[0])}
	}

	var firstError error
	var made []agent.Event
	earlier := asList(asMap(one.Get("memory")).Get("events"))
	for i := len(earlier) - 1; i >= 0; i-- {
		made = append(made, agent.Event{ID: int64(i + 1), Payload: value.StoredMap(asMap(earlier[i]))})
	}
	in := agent.Input{Trigger: agent.Check, Options: options, Env: agent.Env{
		Scope: scope,
		Fetch: c.fetch,
		Made: func(_ context.Context, limit int) ([]agent.Event, error) {
			return made[:min(limit, len(made))], nil
		},
		Log: func(level agent.Level, message string) {
			if level == agent.Error && firstError == nil {
				firstError = errors.New(message)
			}
		},
	}}
	if events, ok := one.Lookup("events"); ok {
		in.Trigger = agent.Receive
		for i, e := range asList(events) {
			in.Events = append(in.Events, agent.Event{ID: int64(i + 1), Source: source, Payload: value.StoredMap(asMap(e)), CreatedAt: c.now})
		}
	}
	out, err := a.Run(ctx, in)
	if err == nil {
		err = firstError
	}
	payloads := []any{}
	for _, e := range out.Events {
		payloads = append(payloads, e.Payload)
	}
	return answer{payloads, err}
}

func short(s string) string {
	if len(s) <= 160 {
		return s
	}
	return strings.ToValidUTF8(s[:160], "") + "…"
}

// difference shows where two long texts part.
func difference(want, got string) (string, string) {
	i := 0
	for i < len(want) && i < len(got) && want[i] == got[i] {
		i++
	}
	start := max(i-40, 0)
	cut := func(s string) string {
		out := strings.ToValidUTF8(s[start:], "")
		if start > 0 {
			out = "…" + out
		}
		return short(out)
	}
	return cut(want), cut(got)
}

type total struct {
	Cases        int `json:"cases"`
	Match        int `json:"match"`
	Intended     int `json:"intended_difference"`
	Fail         int `json:"fail"`
	ErrorsInBoth int `json:"matches_that_are_errors_on_both_sides"`
}

func report(w io.Writer, path string, results []result, missing int) error {
	totals := map[string]*total{"all": {}}
	for _, r := range results {
		if totals[r.Kind] == nil {
			totals[r.Kind] = &total{}
		}
		for _, t := range []*total{totals[r.Kind], totals["all"]} {
			t.Cases++
			switch {
			case r.Pass:
				t.Match++
				if r.ErrorsInBoth {
					t.ErrorsInBoth++
				}
			case r.Intended != "":
				t.Intended++
			default:
				t.Fail++
			}
		}
	}

	for _, r := range results {
		if r.Pass || r.Intended != "" {
			continue
		}
		want, got := difference(r.Want, r.Got)
		fmt.Fprintf(w, "FAIL %s/%s\n  huginn: %s\n  go:     %s\n", r.Kind, r.ID, want, got)
		if r.WantError != "" || r.GotError != "" {
			fmt.Fprintf(w, "  huginn error: %s\n  go error:     %s\n", short(r.WantError), short(r.GotError))
		}
	}
	fmt.Fprintln(w, "\nDifferences on purpose:")
	for _, r := range results {
		if !r.Pass && r.Intended != "" {
			fmt.Fprintf(w, "  %s/%s: %s\n", r.Kind, r.ID, r.Intended)
		}
	}
	fmt.Fprintln(w, "\nMatches because both sides failed (messages not compared):")
	for _, r := range results {
		if r.Pass && r.ErrorsInBoth {
			fmt.Fprintf(w, "  %s/%s\n", r.Kind, r.ID)
		}
	}
	fmt.Fprintf(w, "\n%-8s %6s %6s %9s %6s %15s\n", "kind", "cases", "match", "intended", "fail", "errors in both")
	for _, kind := range append(slices.Clone(kinds), "all") {
		if t := totals[kind]; t != nil {
			fmt.Fprintf(w, "%-8s %6d %6d %9d %6d %15d\n", kind, t.Cases, t.Match, t.Intended, t.Fail, t.ErrorsInBoth)
		}
	}
	if missing > 0 {
		fmt.Fprintf(w, "%d cases have no golden answer and were not compared\n", missing)
	}
	if path == "" {
		return nil
	}
	data, err := json.MarshalIndent(map[string]any{"totals": totals, "cases": results, "without_golden": missing}, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}
