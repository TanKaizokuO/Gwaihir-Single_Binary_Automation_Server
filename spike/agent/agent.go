// Package agent holds the agent interface of SPEC.md section 7 and the three
// agent types of the spike.
//
// Phase 0 code: throwaway.
package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/spike/fetch"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/spike/liquid"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/spike/value"
)

// Trigger says why a run happens.
type Trigger int

// The triggers of the spike.
const (
	Check Trigger = iota
	Receive
)

// Event is an event an agent receives.
type Event struct {
	ID        int64
	Source    *liquid.Agent
	Payload   *value.Map
	CreatedAt time.Time
}

// NewEvent is an event a run makes.
type NewEvent struct{ Payload *value.Map }

// Previous is an event this agent made earlier.
type Previous struct {
	ID      int64
	Payload *value.Map
}

// Level is how serious a log line is.
type Level string

// The levels.
const (
	Info  Level = "info"
	Warn  Level = "warn"
	Error Level = "error"
)

// Env is all an agent can reach outside itself.
type Env struct {
	// Scope holds the running agent, the clock and the credentials for Liquid.
	Scope *liquid.Scope
	Fetch func(context.Context, fetch.Request) (*fetch.Response, error)
	// Previous returns this agent's latest events, newest first.
	Previous func(ctx context.Context, limit int) ([]Previous, error)
	Log      func(Level, string)
}

func (e Env) logf(l Level, format string, args ...any) {
	if e.Log != nil {
		e.Log(l, fmt.Sprintf(format, args...))
	}
}

// Input is what a run gets.
type Input struct {
	Trigger Trigger
	Events  []Event
	Options *value.Map
	Memory  json.RawMessage
	Env     Env
}

// Output is what a run gives back. Agents do not touch the database.
type Output struct {
	Events []NewEvent
	Memory json.RawMessage // nil means unchanged
	Touch  []int64         // events whose content was found again
}

// Problem is one thing wrong with an agent's options.
type Problem struct{ Field, Message string }

func (p Problem) String() string { return p.Message }

// Agent is one agent type.
type Agent interface {
	Validate(opts *value.Map) []Problem
	Run(ctx context.Context, in Input) (Output, error)
}

var registry = map[string]Agent{
	"WebsiteAgent": Website{},
	"TriggerAgent": TriggerAgent{},
	"PostAgent":    Post{},
}

// Lookup returns the agent of a type, with or without Huginn's "Agents::".
func Lookup(kind string) (Agent, bool) {
	a, ok := registry[strings.TrimPrefix(kind, "Agents::")]
	return a, ok
}

// CanSchedule reports whether a type runs on a schedule.
func CanSchedule(kind string) bool {
	switch strings.TrimPrefix(kind, "Agents::") {
	case "WebsiteAgent", "PostAgent":
		return true
	}
	return false
}

// present is Rails' present?.
func present(v any) bool {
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

// boolify is Huginn's: true, false or nil.
func boolify(v any) any {
	switch v {
	case true, "true":
		return true
	case false, "false":
		return false
	}
	return nil
}

func isTrue(v any) bool { return boolify(v) == true }

// str is Ruby's to_s of an option.
func str(v any) string { return value.ToS(v) }

func isMap(v any) *value.Map {
	m, _ := v.(*value.Map)
	return m
}

// interpolate renders every option.
func interpolate(ctx context.Context, opts any, scope *liquid.Scope) (*value.Map, error) {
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

// eventScope is the scope of a template that runs for a received event.
func eventScope(env Env, e Event) *liquid.Scope {
	s := env.Scope.With(e.Payload, e.CreatedAt)
	s.Source = e.Source
	return s
}
