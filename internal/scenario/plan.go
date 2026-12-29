package scenario

import (
	"slices"
	"strconv"
	"strings"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

// Difference is one field in which a stored agent and the file disagree.
type Difference struct {
	// Field is "type", "name", "disabled", "schedule", "keep_events_for",
	// "propagate_immediately" or "options.<key>".
	Field string
	// Mine is the stored value and Theirs the one in the file, both as JSON.
	// An option that one side does not have is "".
	Mine, Theirs string
}

// Side says which value of a Difference to keep.
type Side int

// The sides. The file's is the default, as in Huginn.
const (
	Theirs Side = iota
	Mine
)

// Choice is what the user picked for one existing agent.
type Choice struct {
	// All is the side of every field not named in Fields.
	All Side
	// Fields is keyed by Difference.Field. "options" stands for every option.
	Fields map[string]Side
}

func (c Choice) side(field string) Side {
	if s, ok := c.Fields[field]; ok {
		return s
	}
	if strings.HasPrefix(field, "options.") {
		if s, ok := c.Fields["options"]; ok {
			return s
		}
	}
	return c.All
}

// Options are the choices of one import.
type Options struct {
	// Start leaves imported agents on, as the file says. Without it they are
	// all disabled. Placeholders and agents that need the user stay disabled.
	Start bool
	// Choices is keyed by guid.
	Choices map[string]Choice
}

// Item is one agent to save.
type Item struct {
	Agent
	// Unchanged is set for a stored agent that stays exactly as it is: do not
	// write it. It is listed so that links can point at it. A stored agent has
	// a non-zero ID; the others are new.
	Unchanged bool
}

// Result is everything a caller needs to save an import. Links that are
// already stored are listed too: add what is missing and remove nothing.
type Result struct {
	// Scenario is matched with a stored one by its guid.
	Scenario     Scenario
	Agents       []Item
	Links        []Link
	ControlLinks []ControlLink
	// Placeholders are indexes into Agents.
	Placeholders []int
	Report       *Report
}

// Plan makes a file ready to be saved.
func Plan(f *File, existing Existing, opt Options) *Result {
	res := &Result{Scenario: f.Scenario, Report: Check(f, existing)}
	stored := byGUID(existing.Agents)
	for i, a := range f.Agents {
		incoming, line := checkAgent(a, existing.Credentials, map[string]bool{})
		item := Item{Agent: incoming}
		item.ID = 0
		item.Disabled = !opt.Start || a.Disabled || line.Status >= NeedsYou
		if old, ok := stored[a.GUID]; ok {
			item = merge(old, fillAbsent(old, incoming), opt.Choices[a.GUID], item.Disabled, existing.Credentials)
			if item.Disabled && !old.Disabled {
				res.Report.Agents[i].Warnings = append(res.Report.Agents[i].Warnings, "It is on now; this import turns it off.")
			}
		}
		if item.Placeholder {
			res.Placeholders = append(res.Placeholders, i)
		}
		res.Agents = append(res.Agents, item)
	}
	for _, l := range f.Links {
		if !slices.Contains(res.Links, l) {
			res.Links = append(res.Links, l)
		}
	}
	for _, l := range f.ControlLinks {
		if !slices.Contains(res.ControlLinks, l) {
			res.ControlLinks = append(res.ControlLinks, l)
		}
	}
	return res
}

// fillAbsent gives an agent from a file the stored values of the fields the
// file leaves out, so that they do not count as differences.
func fillAbsent(old, incoming Agent) Agent {
	src, err := sourceMap(incoming.Source)
	if err != nil || src == nil {
		return incoming
	}
	absent := func(key string) bool { return src.Get(key) == nil }
	if absent("disabled") {
		incoming.Disabled = old.Disabled
	}
	if absent("schedule") && old.Schedule != "" && incoming.Schedule != "" {
		incoming.Schedule = old.Schedule
	}
	if absent("keep_events_for") {
		incoming.KeepEventsFor = old.KeepEventsFor
	}
	if absent("propagate_immediately") {
		incoming.PropagateImmediately = old.PropagateImmediately
	}
	return incoming
}

// merge applies the choices to a stored agent. disabled is the state the
// imported agent would have.
func merge(old, incoming Agent, choice Choice, disabled bool, credentials []string) Item {
	out := old
	out.Options = copyMap(old.Options)
	taken := false
	for _, d := range Diff(old, incoming) {
		if choice.side(d.Field) == Mine {
			continue
		}
		taken = true
		switch d.Field {
		case "type":
			out.Type, out.Placeholder = incoming.Type, incoming.Placeholder
		case "name":
			out.Name = incoming.Name
		case "disabled":
		case "schedule":
			out.Schedule = incoming.Schedule
		case "keep_events_for":
			out.KeepEventsFor = incoming.KeepEventsFor
		case "propagate_immediately":
			out.PropagateImmediately = incoming.PropagateImmediately
		default:
			key := strings.TrimPrefix(d.Field, "options.")
			if v, ok := incoming.Options.Lookup(key); ok {
				out.Options.Set(key, deepCopy(v))
			} else {
				out.Options.Delete(key)
			}
		}
	}
	// A placeholder whose type can run now stops being one.
	revived := old.Placeholder && !incoming.Placeholder && choice.All != Mine
	if !taken && !revived {
		return Item{Agent: old, Unchanged: true}
	}
	if revived {
		out.Placeholder = false
	}
	// Unknown fields follow the file.
	out.Source = incoming.Source
	// An agent that takes anything from the file is imported, so the rule for
	// imported agents applies, unless the user kept the stored state.
	if s, named := choice.Fields["disabled"]; (named && s == Mine) || choice.All == Mine {
		out.Disabled = old.Disabled
	} else {
		out.Disabled = disabled
	}
	// What was put together must still work.
	if _, line := checkAgent(out, credentials, map[string]bool{}); line.Status >= NeedsYou {
		out.Disabled = true
	}
	return Item{Agent: out}
}

// Diff compares a stored agent with one from a file.
func Diff(mine, theirs Agent) []Difference {
	var out []Difference
	add := func(field, a, b string) {
		if a != b {
			out = append(out, Difference{field, a, b})
		}
	}
	short := func(t string) string { return value.Dump(strings.TrimPrefix(t, "Agents::")) }
	add("type", short(mine.Type), short(theirs.Type))
	add("name", value.Dump(mine.Name), value.Dump(theirs.Name))
	if !theirs.Placeholder { // a placeholder is off here whatever the file says
		add("disabled", strconv.FormatBool(mine.Disabled), strconv.FormatBool(theirs.Disabled))
	}
	// "never" and no schedule are the same thing.
	none := func(s string) string {
		if s == "never" {
			return ""
		}
		return s
	}
	if none(mine.Schedule) != none(theirs.Schedule) {
		add("schedule", value.Dump(mine.Schedule), value.Dump(theirs.Schedule))
	}
	add("keep_events_for", strconv.FormatInt(mine.KeepEventsFor, 10), strconv.FormatInt(theirs.KeepEventsFor, 10))
	add("propagate_immediately", strconv.FormatBool(mine.PropagateImmediately), strconv.FormatBool(theirs.PropagateImmediately))
	keys := slices.Clone(mine.Options.Keys())
	for _, k := range theirs.Options.Keys() {
		if _, ok := mine.Options.Lookup(k); !ok {
			keys = append(keys, k)
		}
	}
	for _, k := range keys {
		a, inA := mine.Options.Lookup(k)
		b, inB := theirs.Options.Lookup(k)
		// The order of keys does not make two values differ; 1 and "1" do.
		if inA && inB && value.Equal(value.Stored(a), value.Stored(b)) {
			continue
		}
		d := Difference{Field: "options." + k}
		if inA {
			d.Mine = value.Dump(a)
		}
		if inB {
			d.Theirs = value.Dump(b)
		}
		out = append(out, d)
	}
	return out
}
