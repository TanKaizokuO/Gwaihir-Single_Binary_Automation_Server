package engine

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/fetch"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/secret"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/store"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

// DryRequest asks for a run that saves and sends nothing.
type DryRequest struct {
	// Agent is a stored agent, or 0 for one that is not saved yet.
	Agent int64
	// Type and Name are for an agent that is not saved.
	Type, Name string
	// Options replace the stored ones, unless empty.
	Options string
	// Event is a received event as a JSON object. EventID takes a stored event
	// instead. With neither, a type that only receives gets the newest event
	// that reached the agent.
	Event   string
	EventID int64
	// Request runs the agent as if this web request had come in.
	Request *agent.WebRequest
	// Reuse is DryResult.Reuse of an earlier dry run. Pages fetched then are
	// not fetched again. If it has expired, they are.
	Reuse string
	// CallModel lets an AI step really ask its model.
	CallModel bool
}

// DryCall is a request that was held back.
type DryCall struct {
	Method, URL string
	Header      http.Header
	Body        string
}

// DryPage is a page that the run read.
type DryPage struct {
	Method, URL string // the address asked for
	Status      int
	Header      http.Header
	Body        []byte
	Fetched     time.Time
	Reused      bool
}

// DryResult is what a dry run did. A run that failed is a result with Error.
type DryResult struct {
	Started  time.Time
	Took     time.Duration
	Problems []agent.Problem // the options are not valid; nothing ran
	Error    string
	Events   []*value.Map // it would make these
	Memory   string       // the new memory, "" if unchanged
	Response *agent.WebResponse
	Logs     []store.Log
	Matches  []store.Match
	Status   int
	Mails    []agent.Mail // it would send these
	Calls    []DryCall    // and these
	Pages    []DryPage    // it read these
	// Reuse names the pages for the next dry run, "" if there are none.
	Reuse string
}

// dry holds back what a dry run must not do.
type dry struct {
	mu    sync.Mutex
	set   *pageSet
	mails []agent.Mail
	calls []DryCall
	read  []DryPage
}

func (d *dry) mail(m agent.Mail) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.mails = append(d.mails, m)
}

// fetch lets GET, HEAD and requests that are marked as safe through, and
// records all others.
func (d *dry) fetch(do func(context.Context, fetch.Request) (*fetch.Response, error)) func(context.Context, fetch.Request) (*fetch.Response, error) {
	return func(ctx context.Context, q fetch.Request) (*fetch.Response, error) {
		method := strings.ToUpper(q.Method)
		if method == "" {
			method = http.MethodGet
		}
		reads := method == http.MethodGet || method == http.MethodHead
		if !reads && !q.SafeInDryRun {
			d.mu.Lock()
			defer d.mu.Unlock()
			d.calls = append(d.calls, DryCall{method, q.URL, q.Header.Clone(), string(q.Body)})
			return &fetch.Response{Status: http.StatusOK, Header: http.Header{}, URL: q.URL}, nil
		}
		key := ""
		if reads {
			head, _ := json.Marshal(q.Header) // sorts the names
			key = fmt.Sprintf("%s %s %t %t\n%s\n%s", method, q.URL, q.NoRedirect, q.Insecure, head, q.Body)
		}
		p, reused := d.set.get(key)
		if !reused {
			res, err := do(ctx, q)
			if err != nil {
				return nil, err
			}
			p = page{res, time.Now()}
			if key != "" {
				d.set.put(key, p)
			}
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		d.read = append(d.read, DryPage{method, q.URL, p.res.Status, p.res.Header, p.res.Body, p.at, reused})
		copied := *p.res
		copied.Header, copied.Body = p.res.Header.Clone(), slices.Clone(p.res.Body)
		return &copied, nil
	}
}

// DryRun runs an agent without saving or sending anything. The error is only
// for a request that makes no sense or a database that cannot be read.
func (e *Engine) DryRun(ctx context.Context, q DryRequest) (DryResult, error) {
	result := DryResult{Started: e.now()}
	began := time.Now()
	a := store.Agent{Type: q.Type, Name: q.Name}
	if q.Agent != 0 {
		var err error
		if a, err = e.store.Agent(ctx, q.Agent); err != nil {
			return result, err
		}
		if q.Name != "" {
			a.Name = q.Name
		}
	}
	if q.Options != "" {
		a.Options = q.Options
	}
	code, info, ok := e.opt.Lookup(a.Type)
	if !ok {
		return result, fmt.Errorf("%w: %s", ErrUnsupported, shortType(a.Type))
	}
	options := value.NewMap()
	if a.Options != "" {
		if err := options.UnmarshalJSON([]byte(a.Options)); err != nil {
			result.Problems = []agent.Problem{{Field: "options", Message: "The options are not a JSON object: " + err.Error()}}
			return result, nil
		}
	}
	if q.CallModel {
		options.Set("dry_run_calls_model", true)
		a.Options = value.Dump(options)
	}
	if result.Problems = validate(code, options); len(result.Problems) > 0 {
		return result, nil
	}

	set, token := e.pages.open(q.Reuse)
	t := task{agent: a, dry: &dry{set: set}}
	switch {
	case q.Request != nil:
		t.trigger, t.request = agent.Web, q.Request
	case q.EventID != 0:
		ev, err := e.store.Event(ctx, q.EventID)
		if err != nil {
			return result, fmt.Errorf("event %d: %w", q.EventID, err)
		}
		t.trigger, t.events = agent.Receive, []store.Event{ev}
	case q.Event != "":
		payload, err := object(q.Event)
		if err != nil {
			result.Problems = []agent.Problem{{Field: "event", Message: "The event is not a JSON object: " + err.Error()}}
			return result, nil
		}
		t.trigger = agent.Receive
		t.events = []store.Event{{AgentName: "Dry run", Payload: value.Dump(payload), Hops: 1, CreatedAt: result.Started}}
	case info.Receives && !info.Schedule:
		t.trigger = agent.Receive
		if a.ID != 0 {
			var err error
			if t.events, err = e.store.Received(ctx, a.ID, 1); err != nil {
				return result, err
			}
		}
		if len(t.events) == 0 {
			result.Problems = []agent.Problem{{Field: "event", Message: "This type of agent works on events, and none has reached it yet. Give an event to try."}}
			return result, nil
		}
	case !info.Schedule && info.Web:
		t.trigger = agent.Web
	}
	if t.trigger == agent.Receive && !info.Receives && info.Web {
		t.trigger = agent.Web // the event stands for the body of a request
	}
	if t.trigger == agent.Web && t.request == nil {
		t.request = sample(options, t.events)
		t.events = nil
	}

	limited, cancel := context.WithTimeout(ctx, e.opt.RunLimit)
	defer cancel()
	r := e.newRecord()
	out, err := e.perform(limited, t, r)
	run := store.Run{Trigger: t.trigger.String()}
	res := e.conclude(ctx, limited, run, t, r, out, err)
	result.Took = time.Since(began)
	result.Error, result.Logs, result.Matches, result.Status = res.Error, res.Logs, res.Matches, res.Status
	if res.Interrupted {
		result.Error = "The dry run was cancelled."
	}
	if !res.Failed {
		for _, ev := range out.Events {
			payload := ev.Payload
			if payload == nil {
				payload = value.NewMap()
			}
			result.Events = append(result.Events, value.StoredMap(payload))
		}
		if res.Memory != nil && *res.Memory != a.Memory {
			result.Memory = *res.Memory
		}
		result.Response = out.Response
	}

	hide := r.close()
	t.dry.mu.Lock()
	defer t.dry.mu.Unlock()
	for _, m := range t.dry.mails {
		m.Subject, m.Text, m.HTML = hide(m.Subject), hide(m.Text), hide(m.HTML)
		result.Mails = append(result.Mails, m)
	}
	for _, c := range t.dry.calls {
		c.URL, c.Header, c.Body = hide(c.URL), hideHeader(c.Header, hide), hide(c.Body)
		result.Calls = append(result.Calls, c)
	}
	for _, p := range t.dry.read {
		p.URL = hide(p.URL)
		result.Pages = append(result.Pages, p)
	}
	if set.len() > 0 {
		result.Reuse = token
		e.pages.keep(token, set)
	}
	return result, nil
}

// validate asks the agent type, which is code that may crash on odd options.
func validate(code agent.Agent, options *value.Map) (problems []agent.Problem) {
	defer func() {
		if p := recover(); p != nil {
			problems = []agent.Problem{{Message: fmt.Sprintf("checking the options crashed: %v\n%s", p, debug.Stack())}}
		}
	}()
	return code.Validate(options)
}

// Validate checks the options of an agent type, as text. It is what saving an
// agent must ask first.
func (e *Engine) Validate(kind, options string) ([]agent.Problem, error) {
	code, _, ok := e.opt.Lookup(kind)
	if !ok {
		return nil, ErrUnsupported
	}
	m := value.NewMap()
	if err := m.UnmarshalJSON([]byte(options)); err != nil {
		return []agent.Problem{{Field: "options", Message: "The options are not a JSON object: " + err.Error()}}, nil
	}
	return validate(code, m), nil
}

// sample makes a web request to an agent with its own secret.
func sample(options *value.Map, events []store.Event) *agent.WebRequest {
	key := value.ToS(options.Get("secret"))
	if list, ok := options.Get("secrets").([]any); ok && len(list) > 0 {
		key = value.ToS(list[0])
	}
	q := &agent.WebRequest{Method: http.MethodPost, Secret: key, Format: "json", Remote: "127.0.0.1",
		Header: http.Header{"Content-Type": {"application/json"}}, Body: []byte("{}")}
	if len(events) > 0 {
		q.Body = []byte(events[0].Payload)
	}
	return q
}

func hideHeader(h http.Header, hide func(string) string) http.Header {
	out := http.Header{}
	for k, list := range h {
		for _, v := range list {
			if code, ok := strings.CutPrefix(v, "Basic "); ok {
				if plain, err := base64.StdEncoding.DecodeString(code); err == nil && hide(string(plain)) != string(plain) {
					v = "Basic [hidden]"
				}
			}
			out[k] = append(out[k], hide(v))
		}
	}
	return out
}

// The limits of the pages that wait for another dry run.
const (
	pagesFor   = time.Hour
	pagesSets  = 20
	pagesBytes = 64 << 20
)

type page struct {
	res *fetch.Response
	at  time.Time
}

// pageSet is what the dry runs of one editor have fetched.
type pageSet struct {
	mu    sync.Mutex
	pages map[string]page
}

func (s *pageSet) get(key string) (page, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.pages[key]
	return p, ok && key != ""
}

func (s *pageSet) put(key string, p page) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pages[key] = p
}

func (s *pageSet) len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.pages)
}

func (s *pageSet) size() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, p := range s.pages {
		n += len(p.res.Body)
	}
	return n
}

// pages holds the page sets by token, the least recently used first.
type pages struct {
	mu   sync.Mutex
	list []kept
}

type kept struct {
	token string
	set   *pageSet
	used  time.Time
	size  int
}

func (p *pages) open(token string) (*pageSet, string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, k := range p.list {
		if token != "" && k.token == token && time.Since(k.used) < pagesFor {
			return k.set, token
		}
	}
	return &pageSet{pages: map[string]page{}}, secret.NewToken()
}

func (p *pages) keep(token string, set *pageSet) {
	size := set.size()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.list = slices.DeleteFunc(p.list, func(k kept) bool { return k.token == token || time.Since(k.used) >= pagesFor })
	p.list = append(p.list, kept{token, set, time.Now(), size})
	total := 0
	for _, k := range p.list {
		total += k.size
	}
	for len(p.list) > 1 && (len(p.list) > pagesSets || total > pagesBytes) {
		total -= p.list[0].size
		p.list = slices.Delete(p.list, 0, 1)
	}
}
