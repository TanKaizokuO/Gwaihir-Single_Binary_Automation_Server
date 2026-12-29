package scenario

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

// Export writes a scenario file in Huginn's format: agents by guid, links by
// their place in that list. What came from a file keeps its key order, its
// unknown fields and its number spelling; only values that have changed since
// are written anew. links and controlLinks are indexes into agents.
//
// The warnings say what the reader of the file should know.
func Export(s Scenario, agents []Agent, links []Link, controlLinks []ControlLink) ([]byte, []string, error) {
	var warnings []string
	order := make([]int, len(agents))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return strings.Compare(agents[a].GUID, agents[b].GUID) })
	place := make([]int, len(agents))
	list := make([]any, len(agents))
	seen := map[string]bool{}
	var credentials []string
	for n, i := range order {
		a := agents[i]
		place[i] = n
		if a.GUID == "" || seen[a.GUID] {
			return nil, nil, fmt.Errorf("agent %q has no guid of its own", a.Name)
		}
		seen[a.GUID] = true
		m, err := exportAgent(a)
		if err != nil {
			return nil, nil, fmt.Errorf("agent %q: %w", a.Name, err)
		}
		list[n] = m
		kind := strings.TrimPrefix(a.Type, "Agents::")
		for _, key := range []string{"basic_auth", "secret", "secrets"} {
			if agent.Present(a.Options.Get(key)) {
				warnings = append(warnings, fmt.Sprintf("The file holds the %q option of %q as written. Treat it as a secret.", key, a.Name))
			}
		}
		for _, m := range credentialTag.FindAllStringSubmatch(value.Dump(a.Options), -1) {
			if !slices.Contains(credentials, m[1]) {
				credentials = append(credentials, m[1])
			}
		}
		if _, info, ok := agent.Lookup(a.Type); ok && info.Foreign {
			warnings = append(warnings, fmt.Sprintf("%q is a %s, which Huginn does not have. Huginn will not import this file while it is in it.", a.Name, kind))
		}
	}

	if len(credentials) > 0 {
		warnings = append(warnings, "Credential values are not in the file. Add these where it is imported: "+strings.Join(credentials, ", "))
	}

	pairs := func(what, from, to string, in [][2]int) []any {
		var mapped [][2]int
		for _, p := range in {
			if p[0] < 0 || p[0] >= len(agents) || p[1] < 0 || p[1] >= len(agents) {
				warnings = append(warnings, "A "+what+" to an agent outside the scenario was left out.")
				continue
			}
			mapped = append(mapped, [2]int{place[p[0]], place[p[1]]})
		}
		slices.SortStableFunc(mapped, func(a, b [2]int) int { return a[0] - b[0] })
		out := []any{}
		for _, p := range mapped {
			out = append(out, value.NewMap(from, p[0], to, p[1]))
		}
		return out
	}
	var pl, pc [][2]int
	for _, l := range links {
		pl = append(pl, [2]int{l.Source, l.Receiver})
	}
	for _, l := range controlLinks {
		pc = append(pc, [2]int{l.Controller, l.Target})
	}
	linkList := pairs("link", "source", "receiver", pl)
	controlList := pairs("control link", "controller", "control_target", pc)

	now := time.Now().UTC().Format("2006-01-02T15:04:05Z")
	top, err := sourceMap(s.Source)
	if err != nil {
		return nil, nil, err
	}
	if top == nil {
		text := func(v, or string) any {
			if v != "" {
				return v
			}
			if or != "" {
				return or
			}
			return nil
		}
		top = value.NewMap(
			"schema_version", 1,
			"name", text(s.Name, "No name provided"),
			"description", text(s.Description, "No description provided"),
			"source_url", text(s.SourceURL, ""),
			"guid", s.GUID,
			"tag_fg_color", text(s.TagFgColor, ""),
			"tag_bg_color", text(s.TagBgColor, ""),
			"icon", text(s.Icon, ""),
			"exported_at", now,
			"agents", list,
			"links", linkList,
			"control_links", controlList,
		)
	} else {
		base := scenarioFields(top)
		for _, f := range []struct{ key, was, is string }{
			{"guid", base.GUID, s.GUID},
			{"name", base.Name, s.Name},
			{"description", base.Description, s.Description},
			{"source_url", base.SourceURL, s.SourceURL},
			{"tag_fg_color", base.TagFgColor, s.TagFgColor},
			{"tag_bg_color", base.TagBgColor, s.TagBgColor},
			{"icon", base.Icon, s.Icon},
		} {
			if f.was != f.is {
				top.Set(f.key, f.is)
			}
		}
		if _, ok := top.Lookup("exported_at"); ok {
			top.Set("exported_at", now)
		}
		top.Set("agents", list)
		for key, l := range map[string][]any{"links": linkList, "control_links": controlList} {
			if _, ok := top.Lookup(key); ok || len(l) > 0 {
				top.Set(key, l)
			}
		}
	}
	var b bytes.Buffer
	if err := json.Indent(&b, []byte(value.Dump(top)), "", "  "); err != nil {
		return nil, nil, fmt.Errorf("writing the scenario: %w", err)
	}
	b.WriteByte('\n')
	return b.Bytes(), warnings, nil
}

func sourceMap(source json.RawMessage) (*value.Map, error) {
	if len(source) == 0 {
		return nil, nil
	}
	v, err := decodeKeep(source)
	if err != nil {
		return nil, fmt.Errorf("the stored original is damaged: %w", err)
	}
	m, _ := v.(*value.Map)
	return m, nil
}

func exportAgent(a Agent) (*value.Map, error) {
	src, err := sourceMap(a.Source)
	if err != nil {
		return nil, err
	}
	_, info, known := agent.Lookup(a.Type)
	kind := a.Type
	if !strings.Contains(kind, "::") {
		kind = "Agents::" + kind
	}
	options := a.Options
	if options == nil {
		options = value.NewMap()
	}
	if src == nil {
		m := value.NewMap("type", kind, "name", a.Name, "disabled", a.Disabled, "guid", a.GUID, "options", options)
		if a.Schedule != "" && (!known || info.Schedule) {
			m.Set("schedule", a.Schedule)
		}
		if !known || info.Creates {
			m.Set("keep_events_for", int(a.KeepEventsFor))
		}
		if !known || info.Receives {
			m.Set("propagate_immediately", a.PropagateImmediately)
		}
		return m, nil
	}
	// What the original says, read the same way as on import.
	base, err := parseAgent(src)
	if err != nil {
		return nil, fmt.Errorf("the stored original is damaged: %w", err)
	}
	set := func(key string, changed bool, v any) {
		if changed {
			src.Set(key, v)
		}
	}
	set("type", strings.TrimPrefix(a.Type, "Agents::") != strings.TrimPrefix(base.Type, "Agents::"), kind)
	set("name", a.Name != base.Name, a.Name)
	// A placeholder is off here whatever the file says: that is not a change.
	set("disabled", !a.Placeholder && a.Disabled != base.Disabled, a.Disabled)
	set("guid", a.GUID != base.GUID, a.GUID)
	_, hasSchedule := src.Lookup("schedule")
	scheduled := hasSchedule || known && info.Schedule || a.Schedule != "never"
	set("schedule", a.Schedule != "" && a.Schedule != base.Schedule && scheduled, a.Schedule)
	set("keep_events_for", a.KeepEventsFor != base.KeepEventsFor, int(a.KeepEventsFor))
	set("propagate_immediately", a.PropagateImmediately != base.PropagateImmediately, a.PropagateImmediately)
	original, had := src.Lookup("options")
	if had || options.Len() > 0 {
		src.Set("options", keepSpelling(original, options))
	}
	return src, nil
}

// keepSpelling is now, with every part that still means what was written taken
// from was. So numbers keep their spelling and objects the key order of the
// file, although the store sorts keys.
func keepSpelling(was, now any) any {
	if v, err := value.Decode([]byte(value.Dump(was))); err == nil && value.Dump(value.Stored(v)) == value.Dump(value.Stored(now)) {
		return was
	}
	switch x := now.(type) {
	case *value.Map:
		old, _ := was.(*value.Map)
		out := value.NewMap()
		for _, k := range old.Keys() {
			if v, ok := x.Lookup(k); ok {
				out.Set(k, keepSpelling(old.Get(k), v))
			}
		}
		for _, k := range x.Keys() {
			if _, ok := old.Lookup(k); !ok {
				out.Set(k, x.Get(k))
			}
		}
		return out
	case []any:
		old, _ := was.([]any)
		out := make([]any, len(x))
		for i, e := range x {
			if i < len(old) {
				out[i] = keepSpelling(old[i], e)
			} else {
				out[i] = e
			}
		}
		return out
	}
	return now
}
