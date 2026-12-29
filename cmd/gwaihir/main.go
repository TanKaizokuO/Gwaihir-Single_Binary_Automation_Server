// Command gwaihir is an automation server: agents that run on schedules, make
// events and pass them on.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"

	gwaihir "github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server"
	_ "github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agents"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/app"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/scenario"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/web"
)

// Set by -ldflags.
var (
	version = "dev"
	commit  = "unknown"
	date    = "unknown"
)

// The exit codes of SPEC section 6.
const (
	exitOK      = 0
	exitFailed  = 1
	exitMissing = 2 // not found, or not a scenario
	exitNeeds   = 3 // import --check: some agents would not work
)

// exit is an error with its own exit code. An empty text prints nothing.
type exit struct {
	code int
	text string
}

func (e exit) Error() string { return e.text }

type command struct {
	name, args, about string
	run               func(ctx context.Context, c *call) error
}

var commands = []command{
	{"serve", "[flags]", "Runs the server.", serve},
	{"import", "FILE [--check] [--start]", "Imports a Huginn or Gwaihir scenario. Its agents stay off unless --start is given.", importFile},
	{"export", "SCENARIO [-o FILE]", "Writes a scenario as JSON. SCENARIO is its name, guid or number.", exportScenario},
	{"run", "AGENT --dry [--event FILE]", "Tries an agent without sending or saving anything. AGENT is its name, guid or number.", dryRun},
	{"backup", "FILE", "Copies the database, also while the server runs. The key file is not in the copy.", backup},
	{"reset-password", "", "Sets a new admin password and signs every browser out.", resetPassword},
	{"version", "[--licences]", "Shows the version, or the licences of what is built in.", showVersion},
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	// From the first signal on, a second one ends the program at once.
	context.AfterFunc(ctx, stop)
	err := run(ctx, os.Args[1:])
	stop()
	if err == nil {
		return
	}
	code := exitFailed
	var e exit
	switch {
	case errors.As(err, &e):
		code = e.code
	case errors.Is(err, web.ErrNotFound), errors.Is(err, app.ErrNotScenario):
		code = exitMissing
	}
	if text := err.Error(); text != "" {
		fmt.Fprintln(os.Stderr, "gwaihir:", text)
	}
	os.Exit(code)
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		usage(os.Stderr)
		return exit{code: exitFailed}
	}
	switch args[0] {
	case "help", "-h", "--help", "-help":
		if len(args) > 1 {
			return run(ctx, []string{args[1], "--help"})
		}
		usage(os.Stdout)
		return nil
	case "--version", "-version":
		args = []string{"version"}
	}
	i := slices.IndexFunc(commands, func(c command) bool { return c.name == args[0] })
	if i < 0 {
		usage(os.Stderr)
		return exit{exitFailed, fmt.Sprintf("there is no command %q", args[0])}
	}
	c := newCall(commands[i], args[1:])
	err := commands[i].run(ctx, c)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	return err
}

func usage(w io.Writer) {
	fmt.Fprint(w, "Gwaihir is an automation server. Agents run on schedules, make events and pass them on.\n\nCommands:\n\n")
	for _, c := range commands {
		fmt.Fprintf(w, "  gwaihir %s\n        %s\n", strings.TrimSpace(c.name+" "+c.args), c.about)
	}
	fmt.Fprint(w, "\n\"gwaihir COMMAND --help\" lists the flags. The data folder is ./data unless --data or\nGWAIHIR_DATA names another. import, export, run, backup and reset-password work\nwhether or not the server is running; only serve makes the data folder.\n")
}

// call is one command line.
type call struct {
	*flag.FlagSet
	command command
	args    []string
	data    string
}

func newCall(c command, args []string) *call {
	x := &call{FlagSet: flag.NewFlagSet(c.name, flag.ContinueOnError), command: c, args: args}
	x.SetOutput(io.Discard) // errors are printed once, by main
	return x
}

func (c *call) dataFlag() {
	dir := os.Getenv("GWAIHIR_DATA")
	if dir == "" {
		dir = "./data"
	}
	c.StringVar(&c.data, "data", dir, "the data `folder` (GWAIHIR_DATA)")
}

// parse reads the flags, which may stand before or after the other arguments,
// and returns those.
func (c *call) parse(want int) ([]string, error) {
	var rest []string
	args := c.args
	for {
		if err := c.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				c.help()
				return nil, err
			}
			return nil, c.wrong(err.Error())
		}
		used := len(args) - c.NArg()
		if c.NArg() == 0 {
			break
		}
		if used > 0 && args[used-1] == "--" {
			rest = append(rest, c.Args()...)
			break
		}
		rest, args = append(rest, c.Arg(0)), c.Args()[1:]
	}
	if len(rest) != want {
		return nil, c.wrong("wrong number of arguments")
	}
	return rest, nil
}

func (c *call) wrong(why string) error {
	return exit{exitFailed, fmt.Sprintf("%s\nUsage: gwaihir %s", why, strings.TrimSpace(c.command.name+" "+c.command.args))}
}

func (c *call) help() {
	fmt.Printf("Usage: gwaihir %s\n\n%s\n", strings.TrimSpace(c.command.name+" "+c.command.args), c.command.about)
	has := false
	c.VisitAll(func(*flag.Flag) { has = true })
	if has {
		fmt.Print("\nFlags:\n")
		c.SetOutput(os.Stdout)
		c.PrintDefaults()
		c.SetOutput(io.Discard)
	}
	if c.command.name == "serve" {
		fmt.Print(serveHelp)
	}
}

const serveHelp = `
Every setting comes from its flag, else from the environment variable in
brackets, else from the Settings screen. The mail password has no flag, since
other users of the machine could read it there: use GWAIHIR_MAIL_PASSWORD or the
Settings screen.

Behind a proxy that ends HTTPS, give --base-url the address people use, and
--trust-proxy if the proxy overwrites X-Forwarded-For and X-Forwarded-Proto.
Without such a proxy never set --trust-proxy: callers could fake their address.

The first start prints a link for creating the admin account.
`

// settingFlags are the settings that serve takes as flags too.
var settingFlags = []struct{ key, about string }{
	{"base_url", "the public `address`, such as https://gwaihir.example.com"},
	{"zone", "the time `zone` of schedules, such as Europe/Vienna"},
	{"allowed_addresses", "`addresses` inside the network that agents may reach, with commas between them"},
	{"keep_runs", "how `long` runs are kept, such as 30d; 0 is for ever"},
	{"keep_events", "how `long` new agents keep their events; 0 is for ever"},
	{"mail_host", "the mail `server`"},
	{"mail_port", "its `port`"},
	{"mail_security", "`one` of tls, starttls, none"},
	{"mail_user", "the `name` to sign in with"},
	{"mail_from", "the `address` mail comes from"},
}

func envName(key string) string { return "GWAIHIR_" + strings.ToUpper(key) }

func flagName(key string) string { return strings.ReplaceAll(key, "_", "-") }

// options collects the settings from the environment, and from the flags if the
// command has them.
func (c *call) options(log *slog.Logger) app.Options {
	o := app.Options{Log: log, Version: version, Overrides: map[string]app.Override{}}
	for _, key := range app.SettingKeys {
		if v := os.Getenv(envName(key)); v != "" {
			o.Overrides[key] = app.Override{Value: v, From: envName(key)}
		}
	}
	c.Visit(func(f *flag.Flag) {
		key := strings.ReplaceAll(f.Name, "-", "_")
		if slices.Contains(app.SettingKeys, key) {
			o.Overrides[key] = app.Override{Value: f.Value.String(), From: "--" + f.Name}
		}
	})
	return o
}

func logger(level slog.Level) *slog.Logger {
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(log)
	return log
}

func serve(ctx context.Context, c *call) error {
	c.dataFlag()
	listen := os.Getenv("GWAIHIR_LISTEN")
	if listen == "" {
		listen = "127.0.0.1:3000"
	}
	c.StringVar(&listen, "listen", listen, "the `address` to listen on (GWAIHIR_LISTEN)")
	trust, bad := false, error(nil)
	if v := os.Getenv("GWAIHIR_TRUST_PROXY"); v != "" {
		if trust, bad = strconv.ParseBool(v); bad != nil {
			return exit{exitFailed, "GWAIHIR_TRUST_PROXY must be true or false"}
		}
	}
	c.BoolVar(&trust, "trust-proxy", trust, "believe X-Forwarded-For and X-Forwarded-Proto (GWAIHIR_TRUST_PROXY)")
	debug := c.Bool("debug", false, "log more")
	for _, s := range settingFlags {
		c.String(flagName(s.key), "", s.about+" ("+envName(s.key)+")")
	}
	if _, err := c.parse(0); err != nil {
		return err
	}
	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	return app.Serve(ctx, c.data, app.ServeOptions{Options: c.options(logger(level)), Listen: listen, TrustProxy: trust, Notes: os.Stderr})
}

// connect finds the running server, or opens the data folder. With start an
// existing folder may get its first database.
func (c *call) connect(ctx context.Context, start bool) (app.Control, error) {
	return app.Connect(ctx, c.data, start, c.options(logger(slog.LevelWarn)))
}

// readFile reads a file, or stdin for "-", up to a size.
func readFile(name string, most int64) ([]byte, error) {
	in := os.Stdin
	if name != "-" {
		f, err := os.Open(name)
		if err != nil {
			return nil, err
		}
		defer func() { _ = f.Close() }()
		in = f
	}
	data, err := io.ReadAll(io.LimitReader(in, most+1))
	if err == nil && int64(len(data)) > most {
		err = fmt.Errorf("%s is larger than %d MB", name, most>>20)
	}
	return data, err
}

func importFile(ctx context.Context, c *call) (err error) {
	c.dataFlag()
	check := c.Bool("check", false, "print the report and change nothing")
	start := c.Bool("start", false, "turn on the agents that need nothing from you")
	args, err := c.parse(1)
	if err != nil {
		return err
	}
	if *check && *start {
		return c.wrong("--check changes nothing, so it does not go with --start")
	}
	data, err := readFile(args[0], scenario.MaxSize)
	if err != nil {
		return err
	}
	server, err := c.connect(ctx, !*check)
	if errors.Is(err, app.ErrNoFolder) && *check {
		// Before the first start, check against an empty server.
		if c.data, err = os.MkdirTemp("", "gwaihir-check-"); err != nil {
			return err
		}
		defer func() { _ = os.RemoveAll(c.data) }()
		server, err = c.connect(ctx, true)
	}
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, server.Close()) }()
	if *check {
		r, err := server.CheckFile(ctx, data)
		if err != nil {
			return err
		}
		fmt.Println(strings.TrimRight(r.Text, "\n"))
		if !r.OK {
			return exit{code: exitNeeds}
		}
		return nil
	}
	r, err := server.ImportFile(ctx, data, *start)
	if err != nil {
		return err
	}
	fmt.Println(strings.TrimRight(r.Text, "\n"))
	fmt.Fprintf(os.Stderr, "Imported %q as scenario %d: %d new, %d updated, %d left as they were.\n", r.Scenario.Name, r.Scenario.ID, r.Created, r.Updated, r.Kept)
	if len(r.Addresses) > 0 {
		fmt.Fprintln(os.Stderr, "New addresses, to put after the server's own:")
		for _, x := range r.Addresses {
			fmt.Fprintf(os.Stderr, "  %s: %s\n", x.Agent.Name, x.Path)
		}
	}
	if !*start {
		fmt.Fprintln(os.Stderr, "New and updated agents are off. Turn them on in the scenario's page, or import with --start.")
	}
	return nil
}

func exportScenario(ctx context.Context, c *call) (err error) {
	c.dataFlag()
	out := c.String("o", "", "write to this `file` instead of stdout; it is replaced if it exists")
	args, err := c.parse(1)
	if err != nil {
		return err
	}
	server, err := c.connect(ctx, false)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, server.Close()) }()
	x, err := server.ExportNamed(ctx, args[0])
	if errors.Is(err, web.ErrNotFound) {
		return exit{exitMissing, fmt.Sprintf("there is no scenario %q", args[0])}
	}
	if err != nil {
		return err
	}
	for _, w := range x.Warnings {
		fmt.Fprintln(os.Stderr, "Note:", w)
	}
	if *out != "" && *out != "-" {
		// The file may hold secrets, so it is for the user alone.
		return os.WriteFile(*out, x.JSON, 0o600)
	}
	_, err = os.Stdout.Write(x.JSON)
	return err
}

func dryRun(ctx context.Context, c *call) (err error) {
	c.dataFlag()
	dry := c.Bool("dry", false, "send and save nothing; needed, as there is no other way to run from here")
	file := c.String("event", "", "a JSON `file` with the event it receives; - is stdin. Without it, the newest event that reached it")
	asJSON := c.Bool("json", false, "print the whole result as JSON")
	args, err := c.parse(1)
	if err != nil {
		return err
	}
	if !*dry {
		return c.wrong("only dry runs can be started from here; add --dry")
	}
	event := ""
	if *file != "" {
		data, err := readFile(*file, scenario.MaxSize)
		if err != nil {
			return err
		}
		event = string(data)
	}
	server, err := c.connect(ctx, false)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, server.Close()) }()
	r, err := server.DryRunNamed(ctx, args[0], event)
	if errors.Is(err, web.ErrNotFound) {
		// Exit code 2 is for scenarios.
		return exit{exitFailed, fmt.Sprintf("there is no agent %q", args[0])}
	}
	if err != nil {
		return err
	}
	if *asJSON {
		fmt.Println(value.Dump(resultMap(r)))
	} else {
		printResult(r)
	}
	if r.Error != "" {
		return exit{exitFailed, "the run failed: " + r.Error}
	}
	return nil
}

func resultMap(r web.DryRunResult) *value.Map {
	events, would, log := []any{}, []any{}, []any{}
	for _, e := range r.Events {
		events = append(events, e)
	}
	for _, w := range r.Would {
		would = append(would, value.NewMap("kind", w.Kind, "summary", w.Summary, "detail", w.Detail))
	}
	for _, l := range r.Log {
		log = append(log, value.NewMap("level", fmt.Sprint(l.Level), "text", l.Text))
	}
	return value.NewMap("events", events, "would_send", would, "log", log, "error", r.Error)
}

func printResult(r web.DryRunResult) {
	fmt.Printf("Events it would make: %d\n", len(r.Events))
	for _, e := range r.Events {
		fmt.Println(value.Dump(e))
	}
	if len(r.Matches) > 0 {
		fmt.Println("\nMatches:")
		for _, m := range r.Matches {
			fmt.Printf("  %s: %d\n", m.Name, m.Count)
		}
	}
	if len(r.Would) > 0 {
		fmt.Println("\nWould be sent, but was not:")
		for _, w := range r.Would {
			fmt.Printf("  %s\n    %s\n", w.Summary, strings.ReplaceAll(strings.TrimSpace(w.Detail), "\n", "\n    "))
		}
	}
	if len(r.Log) > 0 {
		fmt.Println("\nLog:")
		for _, l := range r.Log {
			fmt.Printf("  %v: %s\n", l.Level, l.Text)
		}
	}
}

func backup(ctx context.Context, c *call) (err error) {
	c.dataFlag()
	args, err := c.parse(1)
	if err != nil {
		return err
	}
	server, err := c.connect(ctx, false)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, server.Close()) }()
	f, err := os.OpenFile(args[0], os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return exit{exitFailed, args[0] + " exists already; a backup never replaces a file"}
	}
	if err != nil {
		return err
	}
	if err = server.Backup(ctx, f); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		_ = os.Remove(args[0]) // half a backup is worse than none
		return err
	}
	fmt.Fprintf(os.Stderr, "Saved to %s.\nThe key file, secret.key in the data folder, is not in it. Without that file the credentials\nin the backup cannot be read. Keep a copy of it in another place.\n", args[0])
	return nil
}

func resetPassword(ctx context.Context, c *call) (err error) {
	c.dataFlag()
	if _, err := c.parse(0); err != nil {
		return err
	}
	server, err := c.connect(ctx, false)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, server.Close()) }()
	password, err := askPassword(ctx)
	if err != nil {
		return err
	}
	if err := server.ResetPassword(ctx, password); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "The password is changed. Every browser is signed out.")
	return nil
}

// askPassword reads a new password twice from the terminal, or one line from
// anything else.
func askPassword(ctx context.Context) (string, error) {
	restore, terminal := hideTyping(os.Stdin.Fd())
	defer restore()
	type answer struct {
		text string
		err  error
	}
	in := bufio.NewReader(os.Stdin)
	read := func(prompt string) (string, error) {
		if terminal {
			fmt.Fprint(os.Stderr, prompt)
			defer fmt.Fprintln(os.Stderr)
		}
		got := make(chan answer, 1)
		go func() {
			text, err := in.ReadString('\n')
			if errors.Is(err, io.EOF) && text != "" {
				err = nil
			}
			got <- answer{strings.TrimRight(text, "\r\n"), err}
		}()
		select {
		case a := <-got:
			return a.text, a.err
		case <-ctx.Done(): // so that the terminal is put right again
			return "", errors.New("stopped; nothing was changed")
		}
	}
	first, err := read("New password (at least 10 characters): ")
	if err != nil {
		return "", fmt.Errorf("no password was given: %w", err)
	}
	if !terminal {
		return first, nil
	}
	second, err := read("Again: ")
	if err != nil {
		return "", err
	}
	if first != second {
		return "", errors.New("the two passwords are not the same; nothing was changed")
	}
	return first, nil
}

func showVersion(_ context.Context, c *call) error {
	licences := c.Bool("licences", false, "print the licences of Gwaihir and of what is built in")
	if _, err := c.parse(0); err != nil {
		return err
	}
	if *licences {
		_, err := fmt.Printf("%s\n\n%s", strings.TrimSpace(gwaihir.License), gwaihir.Notices)
		return err
	}
	fmt.Printf("gwaihir %s\ncommit  %s\ndate    %s\ngo      %s %s/%s\n", version, commit, date, strings.TrimPrefix(runtime.Version(), "go"), runtime.GOOS, runtime.GOARCH)
	return nil
}
