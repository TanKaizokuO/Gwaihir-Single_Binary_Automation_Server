// Package agent holds the contract between the engine and the agent types, and
// the option helpers that all types share. The types live in internal/agents.
package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/fetch"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/liquid"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

// Trigger says why a run happens.
type Trigger int

// The reasons for a run.
const (
	Check Trigger = iota
	Receive
	Web
)

func (t Trigger) String() string { return [...]string{"check", "receive", "web"}[t] }

// Event is a stored event.
type Event struct {
	ID        int64
	Source    *liquid.Agent // the agent that made it
	Payload   *value.Map
	CreatedAt time.Time
}

// NewEvent is an event that a run wants to make.
type NewEvent struct {
	Payload *value.Map
	// Parent is the id of the received event that led to this one. 0 lets the
	// engine take the last event of the run, which is exact for a single one.
	Parent int64
}

// WebRequest is a request to an agent's own address (webhooks, feeds).
type WebRequest struct {
	Method string
	Secret string // the last part of the address
	Format string // the extension: "json", "xml" or ""
	Header http.Header
	Query  url.Values
	Form   url.Values // parsed form fields, if the body was a form
	Body   []byte
	Remote string
}

// WebResponse is the answer to a WebRequest.
type WebResponse struct {
	Status      int
	ContentType string
	Header      http.Header
	Body        []byte
}

// Mail is one message to send. The sender fills in what is empty from Settings.
type Mail struct {
	From, ReplyTo string
	To, Cc, Bcc   []string
	Subject       string
	Text, HTML    string
}

// Level is the severity of a log line.
type Level string

// The levels.
const (
	Info  Level = "info"
	Warn  Level = "warn"
	Error Level = "error"
)

// Env is everything an agent may do to the world outside. The engine makes one
// for each run. In a dry run, Send and every Fetch other than GET and HEAD are
// recorded instead of carried out.
type Env struct {
	// Scope is the base of every template: clock, credentials, running agent.
	Scope *liquid.Scope
	// DryRun lets an agent skip costly steps. Safety does not depend on it.
	DryRun bool
	// BaseURL is the public address of the server, without a slash at the end.
	BaseURL string

	Fetch func(context.Context, fetch.Request) (*fetch.Response, error)
	Send  func(context.Context, Mail) error
	Log   func(Level, string)
	// Matched records how much one extractor found, for the run's page. It also
	// counts when the run fails afterwards. Use Env.Match, which allows nil.
	Matched func(name string, count int)
	// Made returns the agent's own newest events, newest first.
	Made func(ctx context.Context, limit int) ([]Event, error)
	// Received returns the newest events that reached the agent, newest first.
	Received func(ctx context.Context, limit int) ([]Event, error)
	// Events returns the events with these ids that still exist, in id order.
	Events func(ctx context.Context, ids []int64) ([]Event, error)
}

// Logf writes one log line of the run.
func (e Env) Logf(l Level, format string, args ...any) {
	if e.Log != nil {
		e.Log(l, fmt.Sprintf(format, args...))
	}
}

// Match records how much one extractor found.
func (e Env) Match(name string, count int) {
	if e.Matched != nil {
		e.Matched(name, count)
	}
}

// Now is the run's clock, in the server's time zone.
func (e Env) Now() time.Time {
	if e.Scope != nil && e.Scope.Now != nil {
		return e.Scope.Now()
	}
	return time.Now()
}

// Input is what a run gets.
type Input struct {
	Trigger Trigger
	Events  []Event     // for Receive
	Request *WebRequest // for Web
	Options *value.Map  // raw: agents render them for each event
	Memory  json.RawMessage
	Env     Env
}

// Output is what a run leaves behind. All of it is saved in one transaction, or
// nothing if the run failed.
type Output struct {
	Events   []NewEvent
	Memory   json.RawMessage // nil means unchanged
	Touch    []int64         // events whose content was found again: extend their expiry
	Response *WebResponse    // for Web
}

// Problem is one thing wrong with an agent's options.
type Problem struct{ Field, Message string }

func (p Problem) String() string { return p.Message }

// Agent is one agent type. Implementations hold no state.
type Agent interface {
	// Validate runs on save and on import.
	Validate(opts *value.Map) []Problem
	// Run must return soon after ctx ends.
	Run(ctx context.Context, in Input) (Output, error)
}

// TypeInfo describes a type to the engine, the import and the screens.
type TypeInfo struct {
	// Name is Huginn's type name without "Agents::".
	Name string
	// Summary is one plain sentence for the screens.
	Summary string
	// Schedule, Receives, Creates and Web say what the type can do.
	Schedule, Receives, Creates, Web bool
	// OneByOne types get a single event per run, because they send something.
	OneByOne bool
	// DefaultSchedule is Huginn's default schedule, such as "every_12h".
	DefaultSchedule string
	// DefaultOptions fills the form of a new agent. It is JSON.
	DefaultOptions string
	// Foreign types are Gwaihir's own: Huginn cannot run them.
	Foreign bool
}

// Splitter is for types whose options decide whether a run gets one event.
type Splitter interface {
	OneByOne(opts *value.Map) bool
}

// OneByOne reports whether an agent of this type with these options gets a
// single event per run.
func OneByOne(kind string, opts *value.Map) bool {
	a, info, ok := Lookup(kind)
	if !ok {
		return false
	}
	if s, splits := a.(Splitter); splits {
		return s.OneByOne(opts)
	}
	return info.OneByOne
}

type registered struct {
	Agent
	info TypeInfo
}

var registry = map[string]registered{}

// Register adds a type. Call it from init in internal/agents.
func Register(info TypeInfo, a Agent) {
	if _, taken := registry[info.Name]; taken {
		panic("agent type registered twice: " + info.Name)
	}
	registry[info.Name] = registered{a, info}
}

// Lookup returns the agent of a type, with or without Huginn's "Agents::".
func Lookup(kind string) (Agent, TypeInfo, bool) {
	r, ok := registry[strings.TrimPrefix(kind, "Agents::")]
	return r.Agent, r.info, ok
}

// Types lists every type by name.
func Types() []TypeInfo {
	all := make([]TypeInfo, 0, len(registry))
	for _, r := range registry {
		all = append(all, r.info)
	}
	slices.SortFunc(all, func(a, b TypeInfo) int { return strings.Compare(a.Name, b.Name) })
	return all
}

// Present is Rails' present?.
func Present(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return strings.TrimSpace(x) != ""
	case []any:
		return len(x) > 0
	case *value.Map:
		return x.Len() > 0
	}
	return true
}

// Boolify is Huginn's: true, false or nil.
func Boolify(v any) any {
	switch v {
	case true, "true":
		return true
	case false, "false":
		return false
	}
	return nil
}

// IsTrue reports whether an option is true or "true".
func IsTrue(v any) bool { return Boolify(v) == true }

// Str is Ruby's to_s of an option.
func Str(v any) string { return value.ToS(v) }

// Map returns v as an object, or nil.
func Map(v any) *value.Map {
	m, _ := v.(*value.Map)
	return m
}

// Interpolate renders every option.
func Interpolate(ctx context.Context, opts any, scope *liquid.Scope) (*value.Map, error) {
	v, err := liquid.Interpolate(ctx, opts, scope)
	if err != nil {
		return nil, err
	}
	m, _ := v.(*value.Map)
	if m == nil {
		m = value.NewMap()
	}
	return m, nil
}

// EventScope is the scope of a template that runs for a received event.
func EventScope(env Env, e Event) *liquid.Scope {
	s := env.Scope.With(e.Payload, e.CreatedAt)
	s.Source = e.Source
	return s
}
