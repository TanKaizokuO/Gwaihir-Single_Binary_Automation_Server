package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/fetch"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/scenario"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/secret"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/store"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/web"
)

const (
	uploadLife = time.Hour
	maxUploads = 20
	importWait = 10 * time.Second
)

// upload is a scenario file that has been read and checked.
type upload struct {
	file *scenario.File
	// made says which address secret was put in, by the agent's guid.
	made    map[string]string
	expires time.Time
}

// uploads keeps checked files until the user confirms them.
type uploads struct {
	mu   sync.Mutex
	list map[string]upload
}

func (u *uploads) put(token string, x upload) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.list == nil {
		u.list = map[string]upload{}
	}
	now := time.Now()
	oldest := ""
	for t, old := range u.list {
		if now.After(old.expires) {
			delete(u.list, t)
		} else if oldest == "" || old.expires.Before(u.list[oldest].expires) {
			oldest = t
		}
	}
	if len(u.list) >= maxUploads {
		delete(u.list, oldest)
	}
	u.list[token] = x
}

// take returns a file once.
func (u *uploads) take(token string) (upload, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	x, ok := u.list[token]
	delete(u.list, token)
	return x, ok && time.Now().Before(x.expires)
}

// errNotScenario marks a file that cannot be read as a scenario.
var errNotScenario = errors.New("this is not a scenario file")

// parse reads a file and fills in what it leaves to the server.
func (a *App) parse(ctx context.Context, data []byte) (upload, error) {
	if len(data) > scenario.MaxSize {
		return upload{}, fmt.Errorf("%w: it is larger than 5 MB", errNotScenario)
	}
	f, err := scenario.Parse(data)
	if err != nil {
		return upload{}, fmt.Errorf("%w: %s", errNotScenario, strings.TrimPrefix(err.Error(), "not a scenario file: "))
	}
	up := upload{file: f, made: map[string]string{}, expires: time.Now().Add(uploadLife)}
	keep := int64(a.live.Load().keepEvents / time.Second)
	for i := range f.Agents {
		x := &f.Agents[i]
		if x.Options == nil {
			x.Options = value.NewMap()
		}
		old, err := a.store.AgentByGUID(ctx, x.GUID)
		found := err == nil
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return upload{}, err
		}
		if !found && decoded(string(x.Source)).Get("keep_events_for") == nil {
			x.KeepEventsFor = keep
		}
		key, filled := fillSecret(x.Type, x.Options)
		if !filled {
			continue
		}
		if found {
			// Its address stays as it is.
			if v := decoded(old.Options).Get(key); agent.Present(v) {
				x.Options.Set(key, v)
				continue
			}
		}
		up.made[x.GUID] = key
	}
	return up, nil
}

// existing is what the server has, for comparing a file with it.
func (a *App) existing(ctx context.Context, f *scenario.File) (scenario.Existing, error) {
	out := scenario.Existing{TimeZone: zoneName(a.Zone())}
	for _, x := range f.Agents {
		old, err := a.store.AgentByGUID(ctx, x.GUID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return out, err
		}
		out.Agents = append(out.Agents, fromStore(old))
	}
	events, controls, err := a.store.Links(ctx, 0)
	if err != nil {
		return out, err
	}
	place := map[int64]int{} // of a stored agent in out.Agents
	for i, x := range out.Agents {
		place[x.ID] = i
	}
	between := func(l store.Link) (from, to int, ok bool) {
		from, okFrom := place[l.Source]
		to, okTo := place[l.Receiver]
		return from, to, okFrom && okTo
	}
	for _, l := range events {
		if from, to, ok := between(l); ok {
			out.Links = append(out.Links, scenario.Link{Source: from, Receiver: to})
		}
	}
	for _, l := range controls {
		if from, to, ok := between(l); ok {
			out.ControlLinks = append(out.ControlLinks, scenario.ControlLink{Controller: from, Target: to})
		}
	}
	credentials, err := a.store.Credentials(ctx)
	for _, c := range credentials {
		out.Credentials = append(out.Credentials, c.Name)
	}
	return out, err
}

func zoneName(l *time.Location) string {
	if l == time.Local {
		name, _ := time.Now().Zone()
		return name + ", the server's own"
	}
	return l.String()
}

// fileHosts lists every outside host that the agents of a file contact.
func fileHosts(f *scenario.File) []string {
	var out []string
	for _, x := range f.Agents {
		for _, h := range hosts(x.Type, x.Options) {
			if !slices.Contains(out, h) {
				out = append(out, h)
			}
		}
	}
	slices.Sort(out)
	return out
}

var verdicts = map[scenario.Status]web.Verdict{
	scenario.Works: web.ImportWorks, scenario.Changed: web.ImportChanged,
	scenario.NeedsYou: web.ImportNeedsYou, scenario.NotSupported: web.ImportUnsupported,
}

// CheckImport implements web.Scenarios.
func (a *App) CheckImport(ctx context.Context, src web.ImportSource) (web.ImportReport, error) {
	field, data := "file", src.JSON
	if src.URL != "" {
		field = "url"
		var err error
		if data, err = a.download(ctx, src.URL); err != nil {
			return web.ImportReport{}, invalid(field, "%s", sentence(err))
		}
	}
	up, err := a.parse(ctx, data)
	if errors.Is(err, errNotScenario) {
		return web.ImportReport{}, invalid(field, "%s", sentence(err))
	}
	if err != nil {
		return web.ImportReport{}, err
	}
	have, err := a.existing(ctx, up.file)
	if err != nil {
		return web.ImportReport{}, err
	}
	f, r := up.file, scenario.Check(up.file, have)
	out := web.ImportReport{Token: secret.NewToken(), Name: f.Scenario.Name, Description: f.Scenario.Description, Hosts: fileHosts(f)}
	if old, err := a.store.ScenarioByGUID(ctx, f.Scenario.GUID); err == nil {
		out.Existing = web.Ref{ID: old.ID, Name: old.Name}
	} else if !errors.Is(err, store.ErrNotFound) {
		return out, err
	}
	for i, x := range r.Agents {
		out.Agents = append(out.Agents, reportLine(x, have, up.made[x.GUID]))
		options := f.Agents[i].Options
		for _, path := range likelySecrets(x.Type, options) {
			out.Secrets = append(out.Secrets, x.Name+": "+path)
		}
		for _, name := range store.CredentialNames(f.Agents[i].Type, value.Dump(options)) {
			if !slices.ContainsFunc(out.Credentials, func(c web.NeededCredential) bool { return c.Name == name }) {
				out.Credentials = append(out.Credentials, web.NeededCredential{Name: name, Exists: slices.Contains(have.Credentials, name)})
			}
		}
	}
	a.uploads.put(out.Token, up)
	return out, nil
}

// reportLine is the report of one agent for the screen. made is the option that
// got a random secret, or "".
func reportLine(x scenario.AgentReport, have scenario.Existing, made string) web.ImportAgent {
	line := web.ImportAgent{GUID: x.GUID, Name: x.Name, Type: x.Type, Verdict: verdicts[x.Status], Problems: slices.Clone(x.Problems)}
	for _, c := range x.Changes {
		before, after := forPage(c.Old, c.New)
		line.Changes = append(line.Changes, web.Change{Field: c.Field, Old: before, New: after})
	}
	if made != "" {
		line.Changes = append(line.Changes, web.Change{Field: "options." + made, New: "a random one",
			Why: "The file has no secret, so the address gets a new one."})
		if line.Verdict == web.ImportWorks {
			line.Verdict = web.ImportChanged
		}
	}
	// The page says by itself what a placeholder is.
	if x.Status != scenario.NotSupported {
		line.Warnings = slices.Clone(x.Warnings)
	}
	line.Warnings = append(line.Warnings, x.Links...)
	if len(x.Unchecked) > 0 {
		line.Warnings = append(line.Warnings, "Not checked, because they are filled in at run time: "+strings.Join(x.Unchecked, ", ")+".")
	}
	if i := slices.IndexFunc(have.Agents, func(o scenario.Agent) bool { return o.GUID == x.GUID }); i >= 0 {
		line.Existing = web.Ref{ID: have.Agents[i].ID, Name: have.Agents[i].Name}
	}
	for _, d := range x.Differences {
		here, file := forPage(d.Mine, d.Theirs)
		line.Differences = append(line.Differences, web.Change{Field: d.Field, Old: here, New: file})
	}
	return line
}

// forPage makes sure that the report page, which cuts a value after 600 bytes,
// does not show two differing values alike.
func forPage(a, b string) (string, string) {
	if max(len(a), len(b)) <= 600 {
		return a, b
	}
	return scenario.Apart(a, b, 140) // at most 560 bytes
}

// download reads a scenario file from an address, under the rules of every
// other request.
func (a *App) download(ctx context.Context, address string) ([]byte, error) {
	res, err := a.client.Do(ctx, fetch.Request{Method: "GET", URL: address, Timeout: importWait})
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return nil, errors.New("the address did not answer within 10 seconds")
	case err != nil:
		return nil, fmt.Errorf("the address could not be read: %w", err)
	case res.Status != 200:
		return nil, fmt.Errorf("the address answered with status %d", res.Status)
	}
	return res.Body, nil
}

// ApplyImport implements web.Scenarios.
func (a *App) ApplyImport(ctx context.Context, c web.ImportChoice) (web.ImportResult, error) {
	up, ok := a.uploads.take(c.Token)
	if !ok {
		return web.ImportResult{}, web.ErrNotFound
	}
	res, _, err := a.save(ctx, up, c)
	if err != nil {
		a.uploads.put(c.Token, up) // nothing has changed, so it may be tried again
	}
	return res, err
}

// sides are the user's choices as the scenario package takes them.
func sides(c web.ImportChoice) map[string]scenario.Choice {
	out := map[string]scenario.Choice{}
	for guid, names := range c.KeepFields {
		fields := map[string]scenario.Side{}
		for _, name := range names {
			fields[name] = scenario.Mine
		}
		out[guid] = scenario.Choice{Fields: fields}
	}
	for _, guid := range c.Keep {
		out[guid] = scenario.Choice{All: scenario.Mine}
	}
	return out
}

// save writes a checked file to the database.
func (a *App) save(ctx context.Context, up upload, c web.ImportChoice) (web.ImportResult, *scenario.Report, error) {
	a.importing.Lock()
	defer a.importing.Unlock()
	fail := func(err error) (web.ImportResult, *scenario.Report, error) { return web.ImportResult{}, nil, err }
	have, err := a.existing(ctx, up.file)
	if err != nil {
		return fail(err)
	}
	plan := scenario.Plan(up.file, have, scenario.Options{Start: c.Start, Choices: sides(c)})

	s := plan.Scenario
	in := store.Import{Scenario: store.Scenario{GUID: s.GUID, Name: s.Name, Description: s.Description,
		SourceURL: s.SourceURL, Extra: string(s.Source)}}
	before := map[string]string{}
	for _, item := range plan.Agents {
		x := store.Agent{
			GUID: item.GUID, Type: item.Type, Name: item.Name, Options: pretty(item.Options), Schedule: item.Schedule,
			KeepFor: time.Duration(item.KeepEventsFor) * time.Second, Propagate: item.PropagateImmediately,
			Disabled: item.Disabled, Placeholder: item.Placeholder, Extra: string(item.Source),
		}
		if !strings.Contains(x.Type, "::") {
			x.Type = "Agents::" + x.Type
		}
		if x.Schedule == "" {
			x.Schedule = "never"
		}
		if item.ID != 0 {
			old, err := a.store.Agent(ctx, item.ID)
			if err != nil {
				return fail(known(err))
			}
			before[item.GUID] = a.address(ctx, old)
		}
		in.Agents = append(in.Agents, store.ImportAgent{Agent: x, Keep: item.Unchanged})
	}
	for _, l := range plan.Links {
		in.Links = append(in.Links, store.ImportLink{Source: l.Source, Receiver: l.Receiver})
	}
	for _, l := range plan.ControlLinks {
		in.ControlLinks = append(in.ControlLinks, store.ImportLink{Source: l.Controller, Receiver: l.Target})
	}
	done, err := a.store.SaveImport(ctx, in)
	if err != nil {
		return fail(err)
	}
	a.engine.Wake()

	out := web.ImportResult{Scenario: web.Ref{ID: done.Scenario, Name: s.Name}}
	for i, x := range in.Agents {
		switch {
		case done.Created[i]:
			out.Created++
		case x.Keep:
			out.Kept++
		default:
			out.Updated++
		}
		x.ID = done.Agents[i]
		if path := a.address(ctx, x.Agent); path != "" && path != before[x.GUID] {
			out.Addresses = append(out.Addresses, web.NewAddress{Agent: web.Ref{ID: x.ID, Name: x.Name}, Path: path})
		}
	}
	a.log.Info("scenario imported", "created", out.Created, "updated", out.Updated, "kept", out.Kept)
	return out, plan.Report, nil
}
