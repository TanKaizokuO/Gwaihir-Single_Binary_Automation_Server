// Package scenario imports and exports Huginn scenario files, schema version 1.
//
// It works on its own plain structs. The caller supplies what is already
// stored and saves the result, so nothing here touches the database.
//
// The registry of agent types decides what is supported: the caller must have
// internal/agents linked in.
package scenario

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

// MaxSize is the largest scenario file read, as Huginn's import.
const MaxSize = 5 << 20

// Scenario is what is kept about a scenario itself.
type Scenario struct {
	GUID        string
	Name        string
	Description string
	SourceURL   string
	TagFgColor  string
	TagBgColor  string
	Icon        string
	// Source is the top level of the imported file with its lists emptied.
	// Save it as text: Export needs it to give back unknown fields. It is nil
	// for a scenario made in Gwaihir.
	Source json.RawMessage
}

// Agent is one agent, as a file holds it or as the caller has it stored.
type Agent struct {
	// ID is the caller's own number for a stored agent; 0 for one from a file.
	ID   int64
	GUID string
	// Type is the name as in the file, such as "Agents::WebsiteAgent".
	Type     string
	Name     string
	Disabled bool
	Options  *value.Map
	// Schedule is empty for types that have no schedule.
	Schedule             string
	KeepEventsFor        int64 // seconds; 0 keeps events for ever
	PropagateImmediately bool
	// Placeholder is set for a type that cannot run here.
	Placeholder bool
	// Source is the agent's object as imported. Save it as text.
	Source json.RawMessage
}

// Link passes events from one agent to another. Both are indexes into the
// agent list that goes with it.
type Link struct{ Source, Receiver int }

// ControlLink lets one agent start or configure another.
type ControlLink struct{ Controller, Target int }

// File is a parsed scenario file. Nothing in it has been rewritten.
type File struct {
	Scenario     Scenario
	Agents       []Agent
	Links        []Link
	ControlLinks []ControlLink
}

// Parse reads a scenario file. The error says what is wrong with it.
func Parse(data []byte) (*File, error) {
	if len(data) > MaxSize {
		return nil, fmt.Errorf("the file is larger than %d MB", MaxSize>>20)
	}
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, errors.New("the file is empty")
	}
	if !utf8.Valid(data) {
		return nil, errors.New("not a scenario file: it is not UTF-8 text")
	}
	if c := bytes.TrimSpace(data)[0]; c == '<' {
		return nil, errors.New("not a scenario file: it looks like a web page, not JSON (use the address of the raw file)")
	}
	doc, err := decodeKeep(data)
	if err != nil {
		return nil, fmt.Errorf("not a scenario file: invalid JSON: %w", err)
	}
	top, ok := doc.(*value.Map)
	if !ok {
		return nil, errors.New("not a scenario file: the JSON is not an object")
	}
	switch v := top.Get("schema_version"); {
	case v == nil:
		if _, ok := top.Lookup("agents"); !ok {
			return nil, errors.New("not a scenario file: it has no schema_version and no agents")
		}
		return nil, errors.New("this export has no schema_version: it is from a very old Huginn and is not supported (export it again from a current Huginn)")
	case value.Dump(v) != "1" && v != "1":
		return nil, fmt.Errorf("schema version %s is not supported, only 1", value.Dump(v))
	}
	for _, key := range []string{"name", "guid", "agents"} {
		if _, ok := top.Lookup(key); !ok {
			return nil, fmt.Errorf("not a scenario file: %q is missing", key)
		}
	}
	list, ok := top.Get("agents").([]any)
	if !ok {
		return nil, errors.New(`not a scenario file: "agents" is not a list`)
	}
	f := &File{}
	guids := map[string]int{}
	for i, v := range list {
		m, ok := v.(*value.Map)
		if !ok {
			return nil, fmt.Errorf("agent %d is not an object", i+1)
		}
		a, err := parseAgent(m)
		if err != nil {
			name, _ := m.Get("name").(string)
			return nil, fmt.Errorf("agent %d (%q): %w", i+1, name, err)
		}
		if j, twice := guids[a.GUID]; twice {
			return nil, fmt.Errorf("agents %d and %d have the same guid", j+1, i+1)
		}
		guids[a.GUID] = i
		f.Agents = append(f.Agents, a)
	}
	pairs, err := parsePairs(top, "links", "source", "receiver", len(f.Agents))
	if err != nil {
		return nil, err
	}
	for _, p := range pairs {
		f.Links = append(f.Links, Link{p[0], p[1]})
	}
	pairs, err = parsePairs(top, "control_links", "controller", "control_target", len(f.Agents))
	if err != nil {
		return nil, err
	}
	for _, p := range pairs {
		f.ControlLinks = append(f.ControlLinks, ControlLink{p[0], p[1]})
	}
	if _, ok := top.Get("guid").(string); !ok {
		return nil, errors.New(`not a scenario file: "guid" is not text`)
	}
	shell := top.Clone()
	for _, key := range []string{"agents", "links", "control_links"} {
		if _, ok := shell.Lookup(key); ok {
			shell.Set(key, []any{})
		}
	}
	f.Scenario = scenarioFields(shell)
	f.Scenario.Source = json.RawMessage(value.Dump(shell))
	return f, nil
}

func scenarioFields(m *value.Map) Scenario {
	text := func(key string) string { s, _ := m.Get(key).(string); return s }
	return Scenario{
		GUID: text("guid"), Name: text("name"), Description: text("description"),
		SourceURL: text("source_url"), TagFgColor: text("tag_fg_color"),
		TagBgColor: text("tag_bg_color"), Icon: text("icon"),
	}
}

func parsePairs(top *value.Map, key, from, to string, n int) ([][2]int, error) {
	v := top.Get(key)
	if v == nil {
		return nil, nil
	}
	list, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("%q is not a list", key)
	}
	var out [][2]int
	for i, e := range list {
		m, ok := e.(*value.Map)
		if !ok {
			return nil, fmt.Errorf("%s: entry %d is not an object", key, i+1)
		}
		var pair [2]int
		for k, name := range []string{from, to} {
			x, ok := integer(m.Get(name))
			if !ok || x < 0 || x >= int64(n) {
				return nil, fmt.Errorf("%s: entry %d: %q does not point at an agent in the file", key, i+1, name)
			}
			pair[k] = int(x)
		}
		out = append(out, pair)
	}
	return out, nil
}

func integer(v any) (int64, bool) {
	var s string
	switch x := v.(type) {
	case json.Number:
		s = x.String()
	case string:
		s = x
	default:
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil
}

// parseAgent reads an agent object decoded by decodeKeep, with the defaults
// Huginn gives what is left out.
func parseAgent(m *value.Map) (Agent, error) {
	var a Agent
	var err error
	text := func(key string, needed bool) string {
		v := m.Get(key)
		s, ok := v.(string)
		switch {
		case err != nil:
		case v != nil && !ok:
			err = fmt.Errorf("%q is not text", key)
		case needed && strings.TrimSpace(s) == "":
			err = fmt.Errorf("%q is missing", key)
		}
		return s
	}
	flag := func(key string) bool {
		v := m.Get(key)
		if v != nil && agent.Boolify(v) == nil && err == nil {
			err = fmt.Errorf("%q is not true or false", key)
		}
		return agent.IsTrue(v)
	}
	a.Type, a.Name, a.GUID = text("type", true), text("name", true), text("guid", true)
	a.Schedule = text("schedule", false)
	a.Disabled, a.PropagateImmediately = flag("disabled"), flag("propagate_immediately")
	if v := m.Get("keep_events_for"); v != nil && err == nil {
		n, ok := integer(v)
		if !ok || n < 0 {
			err = errors.New(`"keep_events_for" is not a number of seconds`)
		}
		a.KeepEventsFor = n
	}
	if err != nil {
		return a, err
	}
	a.Options = value.NewMap()
	if v := m.Get("options"); v != nil {
		o, ok := v.(*value.Map)
		if !ok {
			return a, errors.New(`"options" is not an object`)
		}
		if a.Options, err = plainNumbers(o); err != nil {
			return a, fmt.Errorf("options: %w", err)
		}
	}
	_, info, known := agent.Lookup(a.Type)
	switch {
	case !known:
		a.Placeholder = true
	case !info.Schedule:
		a.Schedule = ""
	case a.Schedule == "":
		a.Schedule = info.DefaultSchedule
	}
	a.Source = json.RawMessage(value.Dump(m))
	return a, nil
}

// plainNumbers turns options that keep their number spelling into the values
// agents work with.
func plainNumbers(m *value.Map) (*value.Map, error) {
	v, err := value.Decode([]byte(value.Dump(m)))
	if err != nil {
		return nil, err
	}
	out, _ := v.(*value.Map)
	return out, nil
}

// decodeKeep reads JSON keeping the order of keys, as value.Decode, and the
// spelling of numbers: they stay json.Number, which value.Dump writes back.
func decodeKeep(data []byte) (any, error) {
	if !json.Valid(data) {
		var v any
		err := json.Unmarshal(data, &v)
		var syntax *json.SyntaxError
		if errors.As(err, &syntax) {
			line := 1 + bytes.Count(data[:min(int(syntax.Offset), len(data))], []byte("\n"))
			return nil, fmt.Errorf("%w (line %d)", err, line)
		}
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	return keepValue(dec, 0)
}

func keepValue(dec *json.Decoder, depth int) (any, error) {
	if depth > 150 {
		return nil, errors.New("JSON nested too deep")
	}
	tok, err := dec.Token()
	if err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return nil, err
	}
	switch tok {
	case json.Delim('{'):
		m := value.NewMap()
		for dec.More() {
			k, err := dec.Token()
			if err != nil {
				return nil, err
			}
			v, err := keepValue(dec, depth+1)
			if err != nil {
				return nil, err
			}
			key, _ := k.(string)
			m.Set(key, v)
		}
		_, err := dec.Token()
		return m, err
	case json.Delim('['):
		a := []any{}
		for dec.More() {
			v, err := keepValue(dec, depth+1)
			if err != nil {
				return nil, err
			}
			a = append(a, v)
		}
		_, err := dec.Token()
		return a, err
	}
	return tok, nil
}
