// Package liquid renders templates the way Huginn does: liquidgo, plus Huginn's
// own filters and tags, plus the places where liquidgo differs from Ruby.
//
// Phase 0 code: throwaway.
package liquid

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"reflect"
	"strings"
	"sync"
	"time"

	sl "github.com/Notifuse/liquidgo/v5/liquid"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/spike/value"
)

// Agent is what a template sees as the running agent.
type Agent struct {
	ID      int
	Name    string
	Type    string
	Options *value.Map
	Memory  *value.Map
}

// LiquidGet implements the keys of Huginn's agent drop that the spike has.
func (a *Agent) LiquidGet(_ *sl.Context, key string) (any, bool, error) {
	switch key {
	case "id":
		return a.ID, true, nil
	case "name":
		return a.Name, true, nil
	case "type":
		return a.Type, true, nil
	case "options":
		return a.Options, true, nil
	case "memory":
		return a.Memory, true, nil
	}
	return nil, false, nil
}

// Scope is everything a render can see besides the template.
type Scope struct {
	// Data holds the variables: an event's payload, or a row of extracted
	// values. It may be nil.
	Data *value.Map
	// Event is set when Data is the payload of an event.
	EventCreatedAt time.Time
	// Extra is looked up after Data: _response_, _url_.
	Extra map[string]any
	// Agent is the running agent, _agent_ in a template.
	Agent *Agent
	// Source is the agent that made the event.
	Source *Agent
	// Now is the clock of the date filter. Its location is the server's zone.
	Now func() time.Time
	// Credential returns a stored credential.
	Credential func(name string) string
	// Expand follows redirects for uri_expand.
	Expand func(ctx context.Context, url string) string
}

// With returns a copy of the scope with another payload.
func (s *Scope) With(data *value.Map, createdAt time.Time) *Scope {
	var c Scope
	if s != nil {
		c = *s
	}
	c.Data, c.EventCreatedAt = data, createdAt
	return &c
}

// renderState travels with one render in liquidgo's registers.
type renderState struct {
	scope  *Scope
	goCtx  context.Context
	object any
	thrown bool
}

const stateRegister = "gwaihir"

var errThrown = errors.New("as_object")

func stateOf(ctx *sl.Context) *renderState {
	if s, ok := ctx.Registers().Get(stateRegister).(*renderState); ok {
		return s
	}
	return &renderState{scope: &Scope{}, goCtx: context.Background()}
}

func (s *renderState) now() time.Time {
	if s.scope.Now != nil {
		return s.scope.Now()
	}
	return time.Now()
}

const maxOutput = 10 << 20

var environment = sync.OnceValues(newEnvironment)

var templates = struct {
	sync.Mutex
	m map[string]*sl.Template
}{m: map[string]*sl.Template{}}

func parse(src string) (*sl.Template, error) {
	templates.Lock()
	t := templates.m[src]
	templates.Unlock()
	if t != nil {
		return t, nil
	}
	env, err := environment()
	if err != nil {
		return nil, err
	}
	t, err = sl.ParseTemplate(quotedBraces(src), &sl.TemplateOptions{Environment: env})
	if err != nil {
		return nil, err
	}
	templates.Lock()
	if len(templates.m) >= 2000 {
		clear(templates.m)
	}
	templates.m[src] = t
	templates.Unlock()
	return t, nil
}

// Render renders one template. The result is a string, or a JSON value when
// the template used as_object.
func Render(ctx context.Context, src string, scope *Scope) (out any, err error) {
	if !strings.Contains(src, "{{") && !strings.Contains(src, "{%") {
		return src, nil
	}
	defer func() {
		if r := recover(); r != nil {
			out, err = nil, fmt.Errorf("liquid: %v", r)
		}
	}()
	t, err := parse(src)
	if err != nil {
		return nil, err
	}
	if scope == nil {
		scope = &Scope{}
	}
	state := &renderState{scope: scope, goCtx: ctx}

	// Huginn's lookup order: assigns, then _agent_, then the event.
	data := map[string]any{}
	if scope.Source != nil {
		data["agent"] = scope.Source
	}
	if !scope.EventCreatedAt.IsZero() {
		data["created_at"] = scope.EventCreatedAt
	}
	for _, k := range scope.Data.Keys() {
		data[k] = scope.Data.Get(k)
	}
	for k, v := range scope.Extra {
		data[k] = v
	}
	if scope.Agent != nil {
		data["_agent_"] = scope.Agent
	}

	limit := maxOutput
	res, err := t.Render(ctx, data,
		sl.RaiseErrors(),
		sl.WithRegisters(map[string]any{stateRegister: state}),
		sl.WithLimits(sl.ResourceLimitsConfig{RenderLengthLimit: &limit}),
	)
	if state.thrown {
		return state.object, nil
	}
	if err != nil {
		return nil, err
	}
	return res.Output, nil
}

// RenderString is Render for a place that needs text.
func RenderString(ctx context.Context, src string, scope *Scope) (string, error) {
	v, err := Render(ctx, src, scope)
	if err != nil {
		return "", err
	}
	return value.ToS(v), nil
}

// Interpolate renders every string inside v, as Huginn's interpolate_options.
// Keys are left alone.
func Interpolate(ctx context.Context, v any, scope *Scope) (any, error) {
	switch x := v.(type) {
	case string:
		return Render(ctx, x, scope)
	case *value.Map:
		out := value.NewMap()
		for _, k := range x.Keys() {
			r, err := Interpolate(ctx, x.Get(k), scope)
			if err != nil {
				return nil, err
			}
			out.Set(k, r)
		}
		return out, nil
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			r, err := Interpolate(ctx, e, scope)
			if err != nil {
				return nil, err
			}
			out[i] = r
		}
		return out, nil
	}
	return v, nil
}

// toValue turns what a filter or a lookup returned into the spike's JSON model.
func toValue(v any) any {
	switch x := v.(type) {
	case nil, bool, string, int, *big.Int, value.Float, *value.Map:
		return x
	case float64:
		return value.Number(x)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = toValue(e)
		}
		return out
	case map[string]any:
		return value.FromPlain(x)
	case time.Time:
		return x.Format("2006-01-02T15:04:05.000Z07:00")
	}
	r := reflect.ValueOf(v)
	switch r.Kind() {
	case reflect.Slice, reflect.Array:
		out := make([]any, r.Len())
		for i := range out {
			out[i] = toValue(r.Index(i).Interface())
		}
		return out
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return int(r.Int())
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return int(r.Uint())
	}
	return sl.ToS(v, nil)
}

// quotedBraces does what Huginn's patch of Liquid's tokenizer does: a brace in
// a quoted string does not end {{ }}. Such an output is written as the echo
// tag, which means the same and ends only at the tag's end.
func quotedBraces(src string) string {
	var b strings.Builder
	done := 0
	for i := 0; i+1 < len(src); i++ {
		if src[i] != '{' || src[i+1] != '{' {
			continue
		}
		var quote byte
		braces := false
		for j := i + 2; j+1 < len(src); j++ {
			c := src[j]
			if quote != 0 {
				if c == quote {
					quote = 0
				} else if c == '{' || c == '}' {
					braces = true
				}
				continue
			}
			if c == '\'' || c == '"' {
				quote = c
				continue
			}
			if c == '}' && src[j+1] == '}' {
				inner := src[i+2 : j]
				if braces && !strings.Contains(inner, "%}") {
					open, end := "{% echo ", " %}"
					if rest, ok := strings.CutPrefix(inner, "-"); ok {
						open, inner = "{%- echo ", rest
					}
					if rest, ok := strings.CutSuffix(inner, "-"); ok {
						end, inner = " -%}", rest
					}
					b.WriteString(src[done:i] + open + inner + end)
					done = j + 2
				}
				i = j + 1
				break
			}
		}
	}
	b.WriteString(src[done:])
	return b.String()
}
