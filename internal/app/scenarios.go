package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/scenario"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/store"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/web"
)

// colours reads the tag's colours from the fields kept from the file.
func colours(s store.Scenario) web.Colours {
	top := decoded(s.Extra)
	bg, _ := top.Get("tag_bg_color").(string)
	fg, _ := top.Get("tag_fg_color").(string)
	return web.Colours{Bg: bg, Fg: fg}
}

func scenarioRow(s store.Scenario) web.ScenarioRow {
	return web.ScenarioRow{Colours: colours(s), ID: s.ID, Name: s.Name, Description: s.Description, Agents: s.Agents, Enabled: s.Enabled,
		Failing: s.Failing, Unsupported: s.Unsupported, Created: s.CreatedAt, Updated: s.UpdatedAt}
}

// Scenarios implements web.Scenarios.
func (a *App) Scenarios(ctx context.Context) ([]web.ScenarioRow, error) {
	list, err := a.store.Scenarios(ctx)
	var out []web.ScenarioRow
	for _, s := range list {
		out = append(out, scenarioRow(s))
	}
	return out, err
}

// Scenario implements web.Scenarios.
func (a *App) Scenario(ctx context.Context, id int64) (web.ScenarioView, error) {
	s, err := a.store.Scenario(ctx, id)
	if err != nil {
		return web.ScenarioView{}, known(err)
	}
	v := web.ScenarioView{ScenarioRow: scenarioRow(s), GUID: s.GUID, SourceURL: s.SourceURL}
	if v.Members, err = a.Agents(ctx, web.AgentFilter{Scenario: id}); err != nil {
		return v, err
	}
	members := make([]int64, len(v.Members))
	for i, m := range v.Members {
		members[i] = m.ID
	}
	backlog, err := a.store.Backlog(ctx, members)
	if err != nil {
		return v, err
	}
	for _, n := range backlog {
		v.Backlog += n
	}
	links, controls, err := a.store.Links(ctx, id)
	if err != nil {
		return v, err
	}
	for _, l := range links {
		v.Links = append(v.Links, web.Link{From: l.Source, To: l.Receiver})
	}
	for _, l := range controls {
		v.Links = append(v.Links, web.Link{From: l.Source, To: l.Receiver, Control: true})
	}
	return v, nil
}

// SaveScenario implements web.Scenarios.
func (a *App) SaveScenario(ctx context.Context, f web.ScenarioForm) (int64, error) {
	if f.Name = strings.TrimSpace(f.Name); f.Name == "" {
		return 0, invalid("name", "Enter a name.")
	}
	if ok, err := a.exist(ctx, f.Agents); err != nil {
		return 0, err
	} else if !ok {
		return 0, invalid("agents", "One of these agents has been deleted. Reload the page.")
	}
	list := append([]int64{}, f.Agents...) // never nil: that would change nothing
	if f.ID == 0 {
		return a.store.CreateScenario(ctx, store.Scenario{Name: f.Name, Description: f.Description}, list)
	}
	s, err := a.store.Scenario(ctx, f.ID)
	if err != nil {
		return 0, known(err)
	}
	s.Name, s.Description = f.Name, f.Description
	return f.ID, known(a.store.UpdateScenario(ctx, s, list))
}

// DeleteScenario implements web.Scenarios.
func (a *App) DeleteScenario(ctx context.Context, id int64, withAgents bool) error {
	defer a.engine.Wake()
	return known(a.store.DeleteScenario(ctx, id, withAgents))
}

// SetScenarioDisabled implements web.Scenarios.
func (a *App) SetScenarioDisabled(ctx context.Context, id int64, disabled bool) (int, error) {
	if _, err := a.store.Scenario(ctx, id); err != nil {
		return 0, known(err)
	}
	defer a.engine.Wake()
	return a.store.SetScenarioDisabled(ctx, id, disabled, false)
}

// EnableScenarioSkipping implements web.Scenarios.
func (a *App) EnableScenarioSkipping(ctx context.Context, id int64) (int, error) {
	if _, err := a.store.Scenario(ctx, id); err != nil {
		return 0, known(err)
	}
	defer a.engine.Wake()
	return a.store.SetScenarioDisabled(ctx, id, false, true)
}

// fromStore turns a stored agent into the form that the scenario package uses.
func fromStore(x store.Agent) scenario.Agent {
	out := scenario.Agent{
		ID: x.ID, GUID: x.GUID, Type: x.Type, Name: x.Name, Disabled: x.Disabled, Options: decoded(x.Options),
		Schedule: scheduleOf(x), KeepEventsFor: int64(x.KeepFor / time.Second), PropagateImmediately: x.Propagate,
		Placeholder: x.Placeholder,
	}
	if x.Extra != "" && x.Extra != "{}" {
		out.Source = json.RawMessage(x.Extra)
	}
	return out
}

// ExportScenario implements web.Scenarios.
func (a *App) ExportScenario(ctx context.Context, id int64) (web.Export, error) {
	s, err := a.store.Scenario(ctx, id)
	if err != nil {
		return web.Export{}, known(err)
	}
	members, err := a.store.ScenarioAgents(ctx, id)
	if err != nil {
		return web.Export{}, err
	}
	events, controls, err := a.store.Links(ctx, id)
	if err != nil {
		return web.Export{}, err
	}
	place := map[int64]int{}
	var agents []scenario.Agent
	var secrets []string
	for i, m := range members {
		place[m.ID] = i
		agents = append(agents, fromStore(m))
		for _, path := range likelySecrets(m.Type, decoded(m.Options)) {
			secrets = append(secrets, m.Name+": "+path)
		}
	}
	// An agent that joined between the two reads has no place: leave it out.
	both := func(l store.Link) bool {
		_, from := place[l.Source]
		_, to := place[l.Receiver]
		return from && to
	}
	var links []scenario.Link
	for _, l := range events {
		if both(l) {
			links = append(links, scenario.Link{Source: place[l.Source], Receiver: place[l.Receiver]})
		}
	}
	var controlLinks []scenario.ControlLink
	for _, l := range controls {
		if both(l) {
			controlLinks = append(controlLinks, scenario.ControlLink{Controller: place[l.Source], Target: place[l.Receiver]})
		}
	}
	out := scenario.Scenario{GUID: s.GUID, Name: s.Name, Description: s.Description, SourceURL: s.SourceURL}
	if s.Extra != "" && s.Extra != "{}" {
		out.Source = json.RawMessage(s.Extra)
		// Nothing here changes these, so they are still those of the file.
		top := decoded(s.Extra)
		text := func(key string) string { v, _ := top.Get(key).(string); return v }
		out.TagFgColor, out.TagBgColor, out.Icon = text("tag_fg_color"), text("tag_bg_color"), text("icon")
	}
	data, warnings, err := scenario.Export(out, agents, links, controlLinks)
	if err != nil {
		return web.Export{}, err
	}
	if len(secrets) > 0 {
		warnings = append(warnings, "These options look like secrets and are in the file as written: "+
			strings.Join(secrets, ", ")+". Credentials are the safer place for them.")
	}
	return web.Export{Filename: fileName(s.Name), JSON: data, Warnings: warnings}, nil
}

func fileName(name string) string {
	parts := strings.FieldsFunc(strings.ToLower(name), func(r rune) bool { return (r < 'a' || r > 'z') && (r < '0' || r > '9') })
	out := strings.Join(parts, "-")
	if out = strings.Trim(out[:min(len(out), 60)], "-"); out == "" {
		out = "scenario"
	}
	return out + ".json"
}

// findScenario looks a scenario up by name, guid or number.
func (a *App) findScenario(ctx context.Context, name string) (store.Scenario, error) {
	list, err := a.store.Scenarios(ctx)
	if err != nil {
		return store.Scenario{}, err
	}
	found := slices.Clone(list)
	found = slices.DeleteFunc(found, func(s store.Scenario) bool { return s.Name != name && s.GUID != name })
	if len(found) == 0 {
		found = slices.DeleteFunc(list, func(s store.Scenario) bool { return strconv.FormatInt(s.ID, 10) != name })
	}
	switch len(found) {
	case 0:
		return store.Scenario{}, web.ErrNotFound
	case 1:
		return found[0], nil
	}
	return store.Scenario{}, tooMany("scenarios", name, found, func(s store.Scenario) int64 { return s.ID })
}

// findAgent looks an agent up by name, guid or number.
func (a *App) findAgent(ctx context.Context, name string) (store.Agent, error) {
	found, err := a.store.AgentsByName(ctx, name)
	if err != nil {
		return store.Agent{}, err
	}
	switch len(found) {
	case 0:
	case 1:
		return found[0], nil
	default:
		return store.Agent{}, tooMany("agents", name, found, func(x store.Agent) int64 { return x.ID })
	}
	if x, err := a.store.AgentByGUID(ctx, name); !errors.Is(err, store.ErrNotFound) {
		return x, err
	}
	id, err := strconv.ParseInt(name, 10, 64)
	if err != nil {
		return store.Agent{}, web.ErrNotFound
	}
	x, err := a.store.Agent(ctx, id)
	return x, known(err)
}

func tooMany[T any](what, name string, list []T, id func(T) int64) error {
	var ids []string
	for _, x := range list {
		ids = append(ids, strconv.FormatInt(id(x), 10))
	}
	return refuse("%d %s are called %q. Give the number in the page's address instead: %s.", len(list), what, name, fmt.Sprint(strings.Join(ids, ", ")))
}
