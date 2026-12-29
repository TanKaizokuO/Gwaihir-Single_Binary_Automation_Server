package web

// The agent editor: choosing a type, the form, its JSON view and the dry run
// beside it.
//
// The form and the JSON are two views of the same options. A page carries the
// form fields, the JSON text and "base", the JSON the fields were filled from.
// On submit only the fields that differ from base are put into the JSON text,
// so a field wins over the JSON for that one option, and an option the form
// does not know is never touched.

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	_ "github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agents" // registers the types
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

func (s *server) editRoutes(in func(string, handler)) {
	in("GET /agents/new", s.editNewPage)
	in("POST /agents/new", s.editNewPost)
	in("GET /agents/{id}/edit", s.editPage)
	in("POST /agents/{id}/edit", s.editPost)
}

// ---- The options of each type ----

type editKind int

const (
	editText editKind = iota
	editLong
	editNumber
	editBool
	editChoice
	editLines // a list, one item per line; one item may be plain text
	editArray // as editLines, but always a list
	editJSON
)

// editSpec is one option that has its own field in the form.
type editSpec struct {
	Key, Label, Help string
	Kind             editKind
	Required         bool
	More             bool     // shown under "More options"
	Choices          []string // for editChoice
}

var (
	editUserAgent = editSpec{Key: "user_agent", Label: "User agent", Help: "What the request calls itself.", More: true}
	editBasicAuth = editSpec{Key: "basic_auth", Label: "User and password", Help: "Written as user:password.", More: true}
	editHeaders   = editSpec{Key: "headers", Label: "Request headers", Help: `A JSON object, such as {"Accept": "text/html"}.`, Kind: editJSON, More: true}
	editEncoding  = editSpec{Key: "force_encoding", Label: "Character set", Help: "Overrides what the server says, such as ISO-8859-1.", More: true}
	editInsecure  = editSpec{Key: "disable_ssl_verification", Label: "Skip the certificate check", Help: "Only for a server you trust.", Kind: editBool, More: true}
	editReceiveIn = editSpec{Key: "expected_receive_period_in_days", Label: "Expect an event every (days)", Help: "If nothing arrives for this long, the agent is listed as needing a look.", Kind: editNumber}
	editUpdateIn  = editSpec{Key: "expected_update_period_in_days", Label: "Expect something new every (days)", Help: "If it finds nothing for this long, the agent is listed as needing a look.", Kind: editNumber, Required: true}
)

func editRequired(s editSpec) editSpec { s.Required = true; return s }

var editSpecs = map[string][]editSpec{
	"WebsiteAgent": {
		{Key: "url", Label: "Address", Help: "The page to read. One address per line. Not needed if the address comes from an event.", Kind: editLines},
		{Key: "type", Label: "Kind of page", Help: "Empty means: guessed from the address, else HTML.", Kind: editChoice, Choices: []string{"html", "xml", "json", "text"}},
		{Key: "mode", Label: "Which results become events", Help: "on_change: only new ones. all: every one. merge: added to the received event.", Kind: editChoice, Choices: []string{"on_change", "all", "merge"}},
		editUpdateIn,
		{Key: "url_from_event", Label: "Address from the event", Help: "A template, such as {{ url }}.", More: true},
		{Key: "data_from_event", Label: "Content from the event", Help: "A template that gives the text to read, instead of fetching a page.", More: true},
		{Key: "template", Label: "Shape of each event", Help: "A JSON object of templates.", Kind: editJSON, More: true},
		{Key: "uniqueness_look_back", Label: "Old events to compare with", Kind: editNumber, More: true},
		editUserAgent, editBasicAuth, editHeaders,
		{Key: "http_success_codes", Label: "Other status codes to accept", Help: "One per line, such as 404.", Kind: editArray, More: true},
		editEncoding,
		{Key: "unzip", Label: "Unpack the answer", Kind: editChoice, Choices: []string{"gzip"}, More: true},
		editInsecure,
	},
	"RssAgent": {
		{Key: "url", Label: "Feed address", Help: "One address per line.", Kind: editLines, Required: true},
		editUpdateIn,
		{Key: "clean", Label: "Clean the text of entries", Kind: editBool},
		{Key: "max_events_per_run", Label: "Most events in one run", Kind: editNumber, More: true},
		{Key: "remembered_id_count", Label: "Entries to remember", Help: "Empty means 500.", Kind: editNumber, More: true},
		{Key: "include_feed_info", Label: "Add the feed's details to events", Kind: editBool, More: true},
		{Key: "include_sort_info", Label: "Add the order to events", Kind: editBool, More: true},
		{Key: "events_order", Label: "Order of events", Help: "A JSON list of sort keys.", Kind: editJSON, More: true},
		editUserAgent, editBasicAuth, editHeaders, editEncoding, editInsecure,
	},
	"TriggerAgent": {
		{Key: "rules", Label: "Rules", Help: "A JSON list. Each rule has type, path and value.", Kind: editJSON, Required: true},
		{Key: "message", Label: "Message", Help: "A template for the event it makes.", Kind: editLong},
		{Key: "keep_event", Label: "Keep the received event", Help: "Pass on the whole event, not only the message.", Kind: editBool},
		editRequired(editReceiveIn),
		{Key: "must_match", Label: "Rules that must match", Help: "Empty means all of them.", Kind: editNumber, More: true},
	},
	"EventFormattingAgent": {
		{Key: "instructions", Label: "New event", Help: "A JSON object of templates.", Kind: editJSON, Required: true},
		{Key: "mode", Label: "Mode", Help: "clean: only the fields above. merge: added to the received event.", Kind: editChoice, Choices: []string{"clean", "merge"}, Required: true},
		{Key: "matchers", Label: "Matchers", Help: "A JSON list of regular expressions to take parts out of fields.", Kind: editJSON, More: true},
	},
	"DeDuplicationAgent": {
		{Key: "property", Label: "What makes an event the same", Help: "A template, such as {{ url }}."},
		{Key: "lookback", Label: "Events to remember", Kind: editNumber},
		editUpdateIn,
	},
	"PostAgent": {
		{Key: "post_url", Label: "Send to", Help: "The web address that receives the request.", Required: true},
		{Key: "method", Label: "Method", Kind: editChoice, Choices: []string{"post", "get", "put", "patch", "delete"}},
		{Key: "content_type", Label: "Body format", Help: "form, json, xml or a media type."},
		{Key: "payload", Label: "Fixed fields to send", Help: "A JSON object of templates.", Kind: editJSON},
		editHeaders,
		editReceiveIn,
		{Key: "no_merge", Label: "Send only the fixed fields", Help: "Leave the received event out.", Kind: editBool, More: true},
		{Key: "emit_events", Label: "Make an event from the answer", Kind: editBool, More: true},
		{Key: "output_mode", Label: "Answer events", Kind: editChoice, Choices: []string{"clean", "merge"}, More: true},
		{Key: "parse_body", Label: "Read the answer as data", Kind: editBool, More: true},
		editBasicAuth, editUserAgent, editInsecure,
	},
	"EmailAgent":       editMail(true),
	"EmailDigestAgent": editMail(false),
	"DataOutputAgent": {
		{Key: "secrets", Label: "Secrets", Help: "Part of the feed's address, one per line. Leave empty to get a random one when saved.", Kind: editArray},
		{Key: "template", Label: "Feed", Help: "A JSON object: title, description and item.", Kind: editJSON, Required: true},
		editRequired(editReceiveIn),
		{Key: "events_to_show", Label: "Entries in the feed", Kind: editNumber},
		{Key: "events_order", Label: "Order of entries", Help: "A JSON list of sort keys.", Kind: editJSON, More: true},
	},
	"WebhookAgent": {
		{Key: "secret", Label: "Secret", Help: "Part of the address. Leave empty to get a random one when saved."},
		{Key: "payload_path", Label: "Part of the request to keep", Help: "A JSONPath. $ keeps everything."},
		editReceiveIn,
		{Key: "verbs", Label: "Allowed methods", Help: "Such as post,get. Empty means post."},
		{Key: "response", Label: "Answer text", Kind: editLong, More: true},
		{Key: "code", Label: "Answer status code", More: true},
		{Key: "event_headers", Label: "Headers to keep", Help: "Names separated by commas.", More: true},
		{Key: "event_headers_key", Label: "Field for the headers", More: true},
	},
	"LlmAgent": {
		{Key: "base_url", Label: "Model server", Help: "The address of an OpenAI-compatible server, ending in /v1. There is no default.", Required: true},
		{Key: "model", Label: "Model", Required: true},
		{Key: "credential", Label: "Credential", Help: "The name of the stored key, if the server needs one."},
		{Key: "system", Label: "Instructions for the model", Kind: editLong},
		{Key: "prompt", Label: "Prompt", Help: "A template over the event, such as {{ title }}.", Kind: editLong, Required: true},
		{Key: "output_schema", Label: "Shape of the answer", Help: `A JSON object, such as {"score": "number"}. Empty means plain text.`, Kind: editJSON},
		{Key: "mode", Label: "Events per question", Kind: editChoice, Choices: []string{"each", "batch"}},
		{Key: "max_tokens", Label: "Longest answer (tokens)", Kind: editNumber, More: true},
		{Key: "reasoning_effort", Label: "Thinking before the answer", Help: "none, minimal, low, medium or high. none is much faster on a local model. Empty means the server decides.", More: true},
		{Key: "temperature", Label: "Temperature", Help: "0 to 2. Empty means the server decides.", Kind: editNumber, More: true},
		{Key: "merge", Label: "Keep the received event", Kind: editBool, More: true},
		{Key: "result_key", Label: "Field for the answer", More: true},
		{Key: "dry_run_calls_model", Label: "Dry runs call the model", Kind: editBool, More: true},
	},
}

func editMail(body bool) []editSpec {
	out := []editSpec{
		{Key: "subject", Label: "Subject", Required: true},
		{Key: "headline", Label: "Headline"},
		{Key: "recipients", Label: "Recipients", Help: "One address per line. Empty means your own.", Kind: editLines},
		editRequired(editReceiveIn),
		{Key: "from", Label: "Sender", More: true},
		{Key: "content_type", Label: "Format", Help: "text/plain or text/html.", More: true},
	}
	if body {
		out = slices.Insert(out, 2, editSpec{Key: "body", Label: "Body", Help: "A template. Empty means the event's fields.", Kind: editLong})
	}
	return out
}

// ---- Choosing a type ----

type editTypeGroup struct {
	Name, Says string
	Types      []agent.TypeInfo
}

var editGroups = []struct {
	name, says string
	types      []string
}{
	{"Collect", "Where events come from.", []string{"WebsiteAgent", "RssAgent", "WebhookAgent"}},
	{"Filter and change", "What is worth keeping, and in what shape.", []string{"TriggerAgent", "EventFormattingAgent", "DeDuplicationAgent", "LlmAgent"}},
	{"Send and publish", "How it reaches you, or others.", []string{"EmailAgent", "EmailDigestAgent", "PostAgent", "DataOutputAgent"}},
}

func editTypeGroups() []editTypeGroup {
	var out []editTypeGroup
	listed := map[string]bool{}
	for _, g := range editGroups {
		group := editTypeGroup{Name: g.name, Says: g.says}
		for _, name := range g.types {
			if _, info, ok := agent.Lookup(name); ok {
				group.Types = append(group.Types, info)
				listed[info.Name] = true
			}
		}
		out = append(out, group)
	}
	other := editTypeGroup{Name: "Other", Says: "Everything else."}
	for _, info := range agent.Types() {
		if !listed[info.Name] {
			other.Types = append(other.Types, info)
		}
	}
	return slices.DeleteFunc(append(out, other), func(g editTypeGroup) bool { return len(g.Types) == 0 })
}

// ---- What the form holds ----

// editRow is one extractor of a WebsiteAgent.
type editRow struct {
	Old   string // its name in base, "" for a new row
	Name  string
	Kind  string // "css", "xpath", "path" or "regexp"
	Sel   string
	Value string
	Index string
}

func (r editRow) blank() bool { return r.Name+r.Sel+r.Value+r.Index == "" }

// editState is what was loaded or typed.
type editState struct {
	ID          int64
	Type        string
	Name        string
	Schedule    string
	Keep        string // seconds
	Disabled    bool
	Immediately bool
	Sources     []int64
	Receivers   []int64
	Scenarios   []int64

	JSON, Base string
	Values     map[string]string // of the fields shown as inputs, by option
	Rows       []editRow

	Event     string
	EventID   int64
	CallModel bool
	Reuse     string
}

var editKinds = []string{"css", "xpath", "path", "regexp"}

// lf undoes the line ends that browsers send.
func lf(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

func editObject(src string) (*value.Map, error) {
	v, err := value.Decode([]byte(src))
	if err != nil {
		return nil, fmt.Errorf("This is not valid JSON: %w", err)
	}
	m, ok := v.(*value.Map)
	if !ok {
		return nil, errors.New("The options must be a JSON object, written in { }.")
	}
	return m, nil
}

func editPretty(v any) string {
	text := value.Dump(v)
	var b bytes.Buffer
	if json.Indent(&b, []byte(text), "", "  ") != nil {
		return text
	}
	return b.String()
}

func editScalar(v any) (string, bool) {
	switch v.(type) {
	case nil:
		return "", true
	case *value.Map, []any:
		return "", false
	case string:
		return lf(value.ToS(v)), true
	}
	return value.Dump(v), true
}

// editShown is how an option stands in its field. It is false if the field
// cannot hold it: it is then edited in the JSON only.
func editShown(kind editKind, v any, present bool) (string, bool) {
	if !present || v == nil {
		return "", true
	}
	switch kind {
	case editJSON:
		return editPretty(v), true
	case editLines, editArray:
		list, ok := v.([]any)
		if !ok {
			return editScalar(v)
		}
		lines := make([]string, 0, len(list))
		for _, e := range list {
			s, ok := editScalar(e)
			if !ok || e == nil || s == "" || s != strings.TrimSpace(s) || strings.Contains(s, "\n") {
				return "", false
			}
			lines = append(lines, s)
		}
		return strings.Join(lines, "\n"), true
	}
	return editScalar(v)
}

func editNumberValue(s string) (any, bool) {
	v, err := value.Decode([]byte(strings.TrimSpace(s)))
	if err != nil {
		return nil, false
	}
	switch v.(type) {
	case nil, bool, string, []any, *value.Map:
		return nil, false
	}
	return v, true
}

// editRead turns a field's text back into an option. The old value decides the
// JSON type where the text alone does not.
func editRead(kind editKind, s string, old any) (any, error) {
	switch kind {
	case editJSON:
		v, err := value.Decode([]byte(s))
		if err != nil {
			return nil, fmt.Errorf("This is not valid JSON: %w", err)
		}
		return v, nil
	case editLines, editArray:
		oldList, wasList := old.([]any)
		numbers := len(oldList) == 0
		for _, e := range oldList {
			if _, isText := e.(string); !isText {
				numbers = true
			}
		}
		var out []any
		for line := range strings.SplitSeq(s, "\n") {
			if line = strings.TrimSpace(line); line == "" {
				continue
			}
			var item any = line
			// Status codes are numbers; secrets and addresses stay text.
			if n, ok := editNumberValue(line); ok && numbers && (wasList && len(oldList) > 0 || isDigits(line) && len(line) == 3) {
				item = n
			}
			out = append(out, item)
		}
		if kind == editLines && !wasList && len(out) == 1 {
			return out[0], nil
		}
		return out, nil
	case editBool:
		if _, isText := old.(string); !isText && (s == "true" || s == "false") {
			return s == "true", nil
		}
		return s, nil
	case editNumber:
		if _, isText := old.(string); isText || strings.Contains(s, "{") {
			return s, nil
		}
		if n, ok := editNumberValue(s); ok {
			return n, nil
		}
		return nil, errors.New("Enter a number.")
	}
	switch old.(type) {
	case nil, string:
	case bool:
		if s == "true" || s == "false" {
			return s == "true", nil
		}
	default:
		if n, ok := editNumberValue(s); ok {
			return n, nil
		}
	}
	return s, nil
}

func isDigits(s string) bool { return s != "" && strings.Trim(s, "0123456789") == "" }

// editRowsOf lists the extractors that rows can show. It is false if "extract"
// is something else than an object. Entries that rows cannot hold are left out
// and so never touched.
func editRowsOf(opts *value.Map) ([]editRow, bool) {
	raw, present := opts.Lookup("extract")
	if !present || raw == nil {
		return nil, true
	}
	m, ok := raw.(*value.Map)
	if !ok {
		return nil, false
	}
	var rows []editRow
entries:
	for _, name := range m.Keys() {
		d := agent.Map(m.Get(name))
		if d == nil {
			continue
		}
		r := editRow{Old: name, Name: name, Kind: "css"}
		for _, k := range editKinds {
			if v, ok := d.Lookup(k); ok {
				s, plain := v.(string)
				if !plain || strings.ContainsAny(s, "\r\n") {
					continue entries
				}
				r.Kind, r.Sel = k, s
				break
			}
		}
		for key, to := range map[string]*string{"value": &r.Value, "index": &r.Index} {
			s, ok := editScalar(d.Get(key))
			if !ok || strings.Contains(s, "\n") {
				continue entries
			}
			*to = s
		}
		rows = append(rows, r)
	}
	return rows, true
}

// editPutRow writes the attributes of a row that differ from was.
func editPutRow(d *value.Map, r, was editRow, all bool) {
	if all || r.Kind != was.Kind || r.Sel != was.Sel {
		for _, k := range editKinds {
			if k != r.Kind {
				d.Delete(k)
			}
		}
		d.Set(r.Kind, r.Sel)
	}
	if all || r.Value != was.Value {
		if r.Value == "" {
			d.Delete("value")
		} else {
			d.Set("value", r.Value)
		}
	}
	if all || r.Index != was.Index {
		if r.Index == "" {
			d.Delete("index")
		} else if n, ok := editNumberValue(r.Index); ok {
			d.Set("index", n)
		} else {
			d.Set("index", r.Index)
		}
	}
}

// editMergeRows puts changed rows into the options.
func editMergeRows(cur *value.Map, was, rows []editRow) error {
	old := map[string]editRow{}
	for _, r := range was {
		old[r.Old] = r
	}
	entries := agent.Map(cur.Get("extract"))
	if entries == nil {
		if cur.Get("extract") != nil {
			return errors.New("“extract” in the JSON is not an object, so the rows cannot be put into it.")
		}
		entries = value.NewMap()
	}
	kept, changed := map[string]editRow{}, false
	var added []editRow
	for _, r := range rows {
		if _, known := old[r.Old]; known {
			kept[r.Old] = r
			changed = changed || r != old[r.Old]
		} else if !r.blank() {
			added = append(added, r)
		}
	}
	if !changed && len(added) == 0 && len(kept) == len(old) {
		return nil
	}

	out := value.NewMap()
	put := func(name string, v any) error {
		if strings.TrimSpace(name) == "" {
			return errors.New("Give every extractor a name.")
		}
		if _, taken := out.Lookup(name); taken {
			return fmt.Errorf("Two extractors are called “%s”.", name)
		}
		out.Set(name, v)
		return nil
	}
	edit := func(r, was editRow, entry any) error {
		d := agent.Map(entry)
		all := d == nil
		if all {
			d = value.NewMap()
		} else {
			d = d.Clone()
		}
		editPutRow(d, r, was, all)
		return put(r.Name, d)
	}
	done := map[string]bool{}
	for _, name := range entries.Keys() {
		before, known := old[name]
		r, still := kept[name]
		var err error
		switch {
		case !known || still && r == before:
			err = put(name, entries.Get(name))
		case still:
			err = edit(r, before, entries.Get(name))
		}
		if err != nil {
			return err
		}
		done[name] = true
	}
	// Rows that were changed here but removed from the JSON, then new ones.
	for _, r := range rows {
		if before, known := old[r.Old]; known && !done[r.Old] && r != before {
			if err := edit(r, before, nil); err != nil {
				return err
			}
		}
	}
	for _, r := range added {
		if err := edit(r, editRow{}, nil); err != nil {
			return err
		}
	}
	if out.Len() == 0 {
		cur.Delete("extract")
	} else {
		cur.Set("extract", out)
	}
	return nil
}

// merge puts the changed fields into the JSON text. On success JSON and Base
// are the same and the fields are filled from them again. Otherwise everything
// stays as typed and the errors say why.
func (f *editState) merge(specs []editSpec) fieldErrors {
	errs := fieldErrors{}
	base, err := editObject(f.Base)
	if err != nil {
		base = value.NewMap()
	}
	var changed []editSpec
	for _, spec := range specs {
		typed, sent := f.Values[spec.Key]
		v, present := base.Lookup(spec.Key)
		shown, fits := editShown(spec.Kind, v, present)
		if sent && fits && typed != shown {
			changed = append(changed, spec)
		}
	}
	var was []editRow
	rowsChanged := false
	if f.Type == "WebsiteAgent" {
		var usable bool
		was, usable = editRowsOf(base)
		rows := slices.DeleteFunc(slices.Clone(f.Rows), editRow.blank)
		rowsChanged = usable && !slices.Equal(rows, was)
	}

	cur, err := editObject(f.JSON)
	if err != nil {
		errs["options"] = err.Error()
		return errs
	}
	if len(changed) == 0 && !rowsChanged {
		f.Base = f.JSON
		f.fill(specs, cur)
		return errs
	}
	for _, spec := range changed {
		typed := f.Values[spec.Key]
		if typed == "" {
			cur.Delete(spec.Key)
			continue
		}
		v, err := editRead(spec.Kind, typed, cur.Get(spec.Key))
		if err != nil {
			errs[spec.Key] = err.Error()
			continue
		}
		cur.Set(spec.Key, v)
	}
	if rowsChanged {
		if err := editMergeRows(cur, was, f.Rows); err != nil {
			errs["extract"] = err.Error()
		}
	}
	if len(errs) > 0 {
		return errs
	}
	f.JSON = editPretty(cur)
	f.Base = f.JSON
	f.fill(specs, cur)
	return errs
}

// fill sets the fields and rows from the options.
func (f *editState) fill(specs []editSpec, opts *value.Map) {
	f.Values = map[string]string{}
	for _, spec := range specs {
		v, present := opts.Lookup(spec.Key)
		if shown, fits := editShown(spec.Kind, v, present); fits {
			f.Values[spec.Key] = shown
		}
	}
	f.Rows = nil
	if f.Type == "WebsiteAgent" {
		f.Rows, _ = editRowsOf(opts)
	}
}

func editIDs(list []string) []int64 {
	var out []int64
	for _, s := range list {
		if id, err := parseID(s); err == nil {
			out = append(out, id)
		}
	}
	return out
}

// editPosted reads the submitted form.
func editPosted(p url.Values, kind string, id int64) editState {
	f := editState{
		ID: id, Type: kind,
		Name: p.Get("name"), Schedule: p.Get("schedule"), Keep: p.Get("keep"),
		Disabled: p.Get("disabled") != "", Immediately: p.Get("immediately") != "",
		Sources: editIDs(p["sources"]), Receivers: editIDs(p["receivers"]), Scenarios: editIDs(p["scenarios"]),
		JSON: lf(p.Get("options")), Base: lf(p.Get("base")),
		Values: map[string]string{},
		Event:  lf(p.Get("event")), CallModel: p.Get("call_model") != "", Reuse: p.Get("reuse"),
	}
	f.EventID, _ = parseID(p.Get("event_id"))
	for _, spec := range editSpecs[kind] {
		if v, sent := p["o_"+spec.Key]; sent {
			f.Values[spec.Key] = lf(v[0])
		}
	}
	n, _ := strconv.Atoi(p.Get("rows"))
	for i := range min(max(n, 0), 200) {
		k := "ex" + strconv.Itoa(i) + "_"
		f.Rows = append(f.Rows, editRow{
			Old: p.Get(k + "old"), Name: p.Get(k + "name"), Kind: p.Get(k + "kind"),
			Sel: p.Get(k + "sel"), Value: p.Get(k + "value"), Index: p.Get(k + "index"),
		})
		if !slices.Contains(editKinds, f.Rows[i].Kind) {
			f.Rows[i].Kind = "css"
		}
	}
	return f
}

func (f *editState) agentForm() (AgentForm, error) {
	out := AgentForm{
		ID: f.ID, Type: f.Type, Name: strings.TrimSpace(f.Name), Schedule: f.Schedule,
		Disabled: f.Disabled, PropagateImmediately: f.Immediately, Options: f.JSON,
		Sources: f.Sources, Receivers: f.Receivers, Scenarios: f.Scenarios,
	}
	seconds, err := strconv.ParseInt(f.Keep, 10, 64)
	if err != nil || seconds < 0 || seconds > 1<<32 {
		return out, errors.New("Choose how long events are kept.")
	}
	out.KeepEvents = time.Duration(seconds) * time.Second
	return out, nil
}

// ---- Secrets ----

var (
	editSecretName  = regexp.MustCompile(`(?i)password|passwd|secret|token|api[-_]?key|authorization|basic_auth|cookie|private[-_]?key|access[-_]?key`)
	editSecretStart = regexp.MustCompile(`^(Bearer |Basic |Token |token )(\S{8,})$`)
	editSecretKey   = regexp.MustCompile(`^()((?:sk-|ghp_|gho_|github_pat_|xoxb-|xoxp-|AKIA)[A-Za-z0-9_-]{8,})$`)
	editSecretQuery = regexp.MustCompile(`(?i)^(https?://[^{]*[?&](?:api_?key|access_token|token|secret|password|key)=)([^&{#]{6,})(.*)$`)
	editSecretUser  = regexp.MustCompile(`^(https?://[^/@:{]+:)([^/@{]+)(@.*)$`)
	editPlainWord   = regexp.MustCompile(`[^a-z0-9]+`)
	editCredName    = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}$`)
)

// editSecret is an option that looks like a secret.
type editSecret struct {
	Path   string // a JSON list of keys
	Label  string // such as "headers.Authorization"
	Name   string // a suggested credential name
	prefix string // stays in the option, before the credential
	secret string
	suffix string
}

func editFindSecrets(kind, src string) []editSecret {
	opts, err := editObject(src)
	if err != nil {
		return nil
	}
	var out []editSecret
	var walk func(v any, path []string, named bool)
	walk = func(v any, path []string, named bool) {
		switch x := v.(type) {
		case *value.Map:
			for _, k := range x.Keys() {
				// These are meant to be in the options.
				if len(path) == 0 && (k == "credential" || (k == "secret" && kind == "WebhookAgent") || (k == "secrets" && kind == "DataOutputAgent") || strings.HasPrefix(k, "expected_")) {
					continue
				}
				walk(x.Get(k), append(slices.Clip(path), k), named || editSecretName.MatchString(k))
			}
		case []any:
			for i, e := range x {
				walk(e, append(slices.Clip(path), strconv.Itoa(i)), named && !(i == 0 && len(x) == 2))
			}
		case string:
			if len(out) >= 10 || strings.Contains(x, "{%") || strings.Contains(x, "{{") {
				return
			}
			found := editSecret{secret: x}
			var m []string
			for _, re := range []*regexp.Regexp{editSecretStart, editSecretKey, editSecretQuery, editSecretUser} {
				if m = re.FindStringSubmatch(x); m != nil {
					break
				}
			}
			switch {
			case m != nil:
				found.prefix, found.secret = m[1], m[2]
				if len(m) > 3 {
					found.suffix = m[3]
				}
			case !named || len(x) < 4 || isDigits(x):
				return
			case len(path) == 1 && path[0] == "basic_auth":
				user, pass, ok := strings.Cut(x, ":")
				if !ok || pass == "" {
					return
				}
				found.prefix, found.secret = user+":", pass
			}
			encoded, _ := json.Marshal(path)
			found.Path, found.Label = string(encoded), strings.Join(path, ".")
			found.Name = strings.Trim(editPlainWord.ReplaceAllString(strings.ToLower(found.Label), "_"), "_")
			out = append(out, found)
		}
	}
	walk(opts, nil, false)
	return out
}

func editReplace(v any, path []string, s string) {
	switch x := v.(type) {
	case *value.Map:
		if len(path) == 1 {
			x.Set(path[0], s)
		} else {
			editReplace(x.Get(path[0]), path[1:], s)
		}
	case []any:
		if i, err := strconv.Atoi(path[0]); err == nil && i >= 0 && i < len(x) {
			if len(path) == 1 {
				x[i] = s
			} else {
				editReplace(x[i], path[1:], s)
			}
		}
	}
}

// editStore makes a credential of one secret and puts its name into the options.
func (s *server) editStore(ctx context.Context, f *editState, p url.Values, n string) (notice, problem string, err error) {
	path, name := p.Get("cred_path_"+n), strings.TrimSpace(p.Get("cred_name_"+n))
	found := editFindSecrets(f.Type, f.JSON)
	i := slices.IndexFunc(found, func(x editSecret) bool { return x.Path == path })
	if i < 0 {
		return "", "That option has changed. Nothing was stored.", nil
	}
	if !editCredName.MatchString(name) {
		return "", "A credential name may hold letters, digits, dot, dash and underscore.", nil
	}
	have, err := s.backend.Credentials(ctx)
	if err != nil {
		return "", "", err
	}
	if slices.ContainsFunc(have, func(c CredentialRow) bool { return c.Name == name && !c.Missing }) {
		return "", "A credential called “" + name + "” exists already. Choose another name.", nil
	}
	var invalid *FormError
	if err := s.backend.SetCredential(ctx, name, found[i].secret); errors.As(err, &invalid) {
		return "", invalid.Error(), nil
	} else if err != nil {
		return "", "", err
	}
	opts, err := editObject(f.JSON)
	if err != nil {
		return "", "", err
	}
	var keys []string
	if err := json.Unmarshal([]byte(path), &keys); err != nil || len(keys) == 0 {
		return "", "", errBadInput
	}
	editReplace(opts, keys, found[i].prefix+"{% credential "+name+" %}"+found[i].suffix)
	f.JSON = editPretty(opts)
	f.Base = f.JSON
	f.fill(editSpecs[f.Type], opts)
	return "Stored the credential “" + name + "”. The options now name it: save the agent to keep that.", "", nil
}

// editHost names who gets the data of an AI step.
func editHost(opts string) string {
	m, err := editObject(opts)
	if err != nil {
		return ""
	}
	base := strings.TrimSpace(value.ToS(m.Get("base_url")))
	if strings.Contains(base, "{") {
		return "a host that a template decides"
	}
	u, err := url.Parse(base)
	if err != nil {
		return ""
	}
	return u.Host
}

// ---- The page ----

type editChoiceItem struct {
	Value, Words string
	On           bool
}

// editField is one option as the page shows it.
type editField struct {
	editSpec
	Name, Value, Error string
	Locked             bool // edited in the JSON only
	Rows               int  // lines of a text area, 0 for one line
	Options            []editChoiceItem
}

// Numeric asks phones for the number keyboard.
func (f editField) Numeric() bool { return f.Kind == editNumber }

type editPick struct {
	Name, Label, Help string
	Items             []editChoiceItem
}

// editDry is what the dry run shows, with the warnings about the options.
type editDry struct {
	Action  string
	Ran     bool
	Result  DryRunResult
	Fix     string
	Errors  []string // why it did not run
	Reuse   string
	Secrets []editSecret
	Failed  string // why a credential was not stored
	Notice  string
}

type editView struct {
	State    editState
	Info     agent.TypeInfo
	Known    bool
	New      bool
	Action   string
	Back     string
	Unsaved  bool // the page holds edits that are not saved
	Errors   fieldErrors
	Problems []string
	Fields   []editField
	More     []editField
	OpenMore bool
	Website  bool
	Rows     []editRow
	Locked   bool // "extract" cannot be shown as rows
	Kinds    []string
	Schedule []editChoiceItem
	Keeps    []editChoiceItem
	Picks    []editPick
	Hidden   []editChoiceItem // links that have no field, kept as they are
	LLM      bool
	Host     string
	CanDry   bool
	Events   []editChoiceItem
	Dry      editDry
}

func editLinesOf(s string, least int) int {
	return min(max(strings.Count(s, "\n")+1, least), 16)
}

func editFieldOf(spec editSpec, f *editState, base *value.Map, errs fieldErrors) editField {
	out := editField{editSpec: spec, Name: "o_" + spec.Key, Error: errs[spec.Key]}
	typed, sent := f.Values[spec.Key]
	if !sent {
		v, present := base.Lookup(spec.Key)
		shown, fits := editShown(spec.Kind, v, present)
		if !fits {
			out.Locked = true
			return out
		}
		typed = shown
	}
	out.Value = typed
	switch spec.Kind {
	case editLong:
		out.Rows = editLinesOf(typed, 3)
	case editLines, editArray:
		out.Rows = editLinesOf(typed, 2)
	case editJSON:
		out.Rows = editLinesOf(typed, 3)
	case editBool, editChoice:
		words := map[string]string{"true": "Yes", "false": "No"}
		choices := spec.Choices
		if spec.Kind == editBool {
			choices = []string{"true", "false"}
		}
		if typed != "" && !slices.Contains(choices, typed) {
			choices = append(slices.Clone(choices), typed)
		}
		out.Options = []editChoiceItem{{Value: "", Words: "Not set", On: typed == ""}}
		for _, c := range choices {
			w := c
			if spec.Kind == editBool && words[c] != "" {
				w = words[c]
			}
			out.Options = append(out.Options, editChoiceItem{c, w, c == typed})
		}
	default:
		// A one-line box would drop the line breaks.
		if strings.Contains(typed, "\n") {
			out.Rows = editLinesOf(typed, 3)
		}
	}
	return out
}

var editKeeps = []struct {
	seconds int
	words   string
}{
	{0, "Forever"}, {3600, "1 hour"}, {6 * 3600, "6 hours"}, {86400, "1 day"}, {5 * 86400, "5 days"},
	{14 * 86400, "14 days"}, {30 * 86400, "30 days"}, {90 * 86400, "90 days"}, {365 * 86400, "365 days"},
}

// editAgentPicks makes the lists of sources, receivers and scenarios.
func (s *server) editAgentPicks(ctx context.Context, v *editView) error {
	f := &v.State
	all, err := s.backend.Agents(ctx, AgentFilter{})
	if err != nil {
		return err
	}
	pick := func(name, label, help string, show bool, chosen []int64, fits func(agent.TypeInfo) bool) {
		p := editPick{Name: name, Label: label, Help: help}
		seen := map[int64]bool{}
		for _, a := range all {
			on := slices.Contains(chosen, a.ID)
			_, info, known := agent.Lookup(a.Type)
			if a.ID == f.ID || !on && !(known && fits(info)) {
				continue
			}
			seen[a.ID] = true
			p.Items = append(p.Items, editChoiceItem{strconv.FormatInt(a.ID, 10), a.Name, on})
		}
		// Chosen agents that are not listed, such as the agent itself.
		for _, id := range chosen {
			if !seen[id] {
				v.Hidden = append(v.Hidden, editChoiceItem{Value: strconv.FormatInt(id, 10), Words: name})
			}
		}
		if show || len(chosen) > 0 {
			v.Picks = append(v.Picks, p)
		}
	}
	pick("sources", "Receives events from", "", !v.Known || v.Info.Receives, f.Sources,
		func(i agent.TypeInfo) bool { return i.Creates })
	pick("receivers", "Sends its events to", "", !v.Known || v.Info.Creates, f.Receivers,
		func(i agent.TypeInfo) bool { return i.Receives })

	scenarios, err := s.backend.Scenarios(ctx)
	if err != nil {
		return err
	}
	p := editPick{Name: "scenarios", Label: "Scenarios"}
	for _, sc := range scenarios {
		p.Items = append(p.Items, editChoiceItem{strconv.FormatInt(sc.ID, 10), sc.Name, slices.Contains(f.Scenarios, sc.ID)})
	}
	if len(p.Items) > 0 {
		v.Picks = append(v.Picks, p)
	}
	return nil
}

// editRecent lists events that a dry run can receive: the newest of the chosen
// sources, or of all agents if there are none.
func (s *server) editRecent(ctx context.Context, f *editState) ([]editChoiceItem, error) {
	agents := f.Sources
	if len(agents) == 0 {
		agents = []int64{0}
	}
	var rows []EventRow
	for _, id := range agents[:min(len(agents), 5)] {
		l, err := s.backend.Events(ctx, EventFilter{Agent: id, Page: Page{Limit: 10}})
		if err != nil {
			return nil, err
		}
		rows = append(rows, l.Items...)
	}
	slices.SortStableFunc(rows, func(a, b EventRow) int { return b.At.Compare(a.At) })
	rows = rows[:min(len(rows), 10)]
	now := time.Now()
	var out []editChoiceItem
	chosen := f.EventID == 0
	// A new agent has received nothing yet, so offer the newest event of its
	// sources. A scheduled type runs without one unless the user picks it.
	_, info, _ := agent.Lookup(f.Type)
	if f.ID == 0 && chosen && !info.Schedule && f.Event == "" && len(f.Sources) > 0 && len(rows) > 0 {
		f.EventID = rows[0].ID
	}
	for _, e := range rows {
		on := e.ID == f.EventID
		chosen = chosen || on
		words := e.Agent.Name + ", " + relativeWords(now, e.At) + ": " + cut(e.Summary, 60)
		out = append(out, editChoiceItem{strconv.FormatInt(e.ID, 10), words, on})
	}
	if !chosen {
		out = append(out, editChoiceItem{strconv.FormatInt(f.EventID, 10), "Event " + strconv.FormatInt(f.EventID, 10), true})
	}
	return out, nil
}

// editViewOf completes the view from the state.
func (s *server) editViewOf(ctx context.Context, v *editView) error {
	f := &v.State
	_, v.Info, v.Known = agent.Lookup(f.Type)
	if v.Errors == nil {
		v.Errors = fieldErrors{}
	}
	v.New = f.ID == 0
	v.Action, v.Back = "/agents/new", "/agents/new"
	if !v.New {
		v.Action, v.Back = agentURL(f.ID)+"/edit", agentURL(f.ID)
	}
	base, err := editObject(f.Base)
	if err != nil {
		base = value.NewMap()
	}
	for _, spec := range editSpecs[f.Type] {
		field := editFieldOf(spec, f, base, v.Errors)
		if spec.More {
			v.More = append(v.More, field)
			v.OpenMore = v.OpenMore || field.Error != "" || field.Value != ""
		} else {
			v.Fields = append(v.Fields, field)
		}
	}
	if f.Type == "WebsiteAgent" {
		v.Website, v.Rows, v.Kinds = true, f.Rows, editKinds
		if _, usable := editRowsOf(base); !usable {
			v.Locked = true
		}
	}

	if v.Info.Schedule || !v.Known && f.Schedule != "" {
		if f.Schedule == "" {
			v.Schedule = append(v.Schedule, editChoiceItem{"", "No schedule", true})
		}
		found := f.Schedule == ""
		for _, sc := range Schedules {
			found = found || sc.Name == f.Schedule
			v.Schedule = append(v.Schedule, editChoiceItem{sc.Name, sc.Words, sc.Name == f.Schedule})
		}
		if !found {
			v.Schedule = append(v.Schedule, editChoiceItem{f.Schedule, f.Schedule, true})
		}
	}
	if v.Info.Creates || !v.Known {
		seconds, _ := strconv.Atoi(f.Keep)
		found := false
		for _, k := range editKeeps {
			found = found || k.seconds == seconds
			v.Keeps = append(v.Keeps, editChoiceItem{strconv.Itoa(k.seconds), k.words, k.seconds == seconds})
		}
		if !found {
			v.Keeps = append(v.Keeps, editChoiceItem{f.Keep, span(time.Duration(seconds) * time.Second), true})
		}
	}
	if err := s.editAgentPicks(ctx, v); err != nil {
		return err
	}
	if f.Type == "LlmAgent" {
		v.LLM, v.Host = true, editHost(f.JSON)
	}
	v.CanDry = v.Info.Schedule || v.Info.Receives
	if v.CanDry && v.Info.Receives {
		if v.Events, err = s.editRecent(ctx, f); err != nil {
			return err
		}
	}
	v.Dry.Action = v.Action
	v.Dry.Secrets = editFindSecrets(f.Type, f.JSON)
	if !v.Dry.Ran {
		v.Dry.Reuse = f.Reuse
	}
	for _, field := range []string{"", "name", "schedule", "keep", "sources", "receivers", "scenarios", "options", "extract"} {
		if m := v.Errors[field]; m != "" {
			v.Problems = append(v.Problems, m)
		}
	}
	// Problems of options that have no field of their own.
	known := map[string]bool{"": true, "name": true, "schedule": true, "keep": true, "sources": true, "receivers": true, "scenarios": true, "options": true, "extract": true}
	for _, spec := range editSpecs[f.Type] {
		known[spec.Key] = true
	}
	var other []string
	for field, m := range v.Errors {
		if !known[field] {
			other = append(other, field+": "+m)
		}
	}
	slices.Sort(other)
	v.Problems = append(v.Problems, other...)
	return nil
}

func (s *server) editShow(w http.ResponseWriter, r *http.Request, status int, v *editView) error {
	if err := s.editViewOf(r.Context(), v); err != nil {
		return err
	}
	title := "New " + kindWords(v.State.Type)
	if !v.New {
		title = "Edit " + cmp.Or(v.State.Name, "this agent")
	}
	return s.render(w, r, "edit", &page{Title: title, Section: "agents", Status: status, Scripts: []string{"dryrun.js"}, Data: v})
}

// editFragment answers the script: only the parts that a dry run changes.
func (s *server) editFragment(w http.ResponseWriter, r *http.Request, v *editView) error {
	if err := s.editViewOf(r.Context(), v); err != nil {
		return err
	}
	var buf bytes.Buffer
	if err := s.pages["edit"].t.ExecuteTemplate(&buf, "editFragment", v); err != nil {
		return fmt.Errorf("template editFragment: %w", err)
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Add("Vary", "Accept-Encoding")
	if start, ok := r.Context().Value(startKey{}).(time.Time); ok {
		h.Set("Server-Timing", fmt.Sprintf("html;dur=%.2f", float64(time.Since(start).Microseconds())/1000))
	}
	if buf.Len() > 1000 && acceptsGzip(r) {
		h.Set("Content-Encoding", "gzip")
		z := zippers.Get().(*gzip.Writer)
		defer zippers.Put(z)
		z.Reset(w)
		z.Write(buf.Bytes())
		return z.Close()
	}
	w.Write(buf.Bytes())
	return nil
}

// ---- Handlers ----

func (s *server) editNewPage(w http.ResponseWriter, r *http.Request) error {
	kind := r.URL.Query().Get("type")
	if kind == "" {
		return s.render(w, r, "new", &page{Title: "New agent", Section: "agents", Data: editTypeGroups()})
	}
	_, info, ok := agent.Lookup(kind)
	if !ok {
		return ErrNotFound
	}
	opts, err := editObject(info.DefaultOptions)
	if err != nil {
		opts = value.NewMap()
	}
	// A new agent starts with the retention set in Settings.
	settings, err := s.backend.Settings(r.Context())
	if err != nil {
		return err
	}
	keep := strconv.FormatInt(int64(settings.KeepEvents/time.Second), 10)
	f := editState{Type: info.Name, Schedule: info.DefaultSchedule, Keep: keep, JSON: editPretty(opts)}
	if !info.Schedule {
		f.Schedule = ""
	}
	f.Base = f.JSON
	f.fill(editSpecs[info.Name], opts)
	return s.editShow(w, r, http.StatusOK, &editView{State: f})
}

func (s *server) editNewPost(w http.ResponseWriter, r *http.Request) error {
	if err := r.ParseForm(); err != nil {
		return formError(err)
	}
	_, info, ok := agent.Lookup(r.PostForm.Get("type"))
	if !ok {
		return errBadInput
	}
	return s.editSubmit(w, r, editPosted(r.PostForm, info.Name, 0))
}

func (s *server) editPage(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	a, err := s.backend.AgentForm(r.Context(), id)
	if err != nil {
		return err
	}
	f := editState{
		ID: id, Type: strings.TrimPrefix(a.Type, "Agents::"), Name: a.Name, Schedule: a.Schedule,
		Keep: strconv.FormatInt(int64(a.KeepEvents/time.Second), 10), Disabled: a.Disabled,
		Immediately: a.PropagateImmediately, Sources: a.Sources, Receivers: a.Receivers, Scenarios: a.Scenarios,
		JSON: lf(a.Options),
	}
	f.Base = f.JSON
	opts, err := editObject(f.JSON)
	if err != nil {
		opts = value.NewMap()
	}
	f.fill(editSpecs[f.Type], opts)
	return s.editShow(w, r, http.StatusOK, &editView{State: f})
}

func (s *server) editPost(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	a, err := s.backend.AgentForm(r.Context(), id)
	if err != nil {
		return err
	}
	if err := r.ParseForm(); err != nil {
		return formError(err)
	}
	// The type cannot change.
	return s.editSubmit(w, r, editPosted(r.PostForm, strings.TrimPrefix(a.Type, "Agents::"), id))
}

// editSubmit does what the pressed button says.
func (s *server) editSubmit(w http.ResponseWriter, r *http.Request, f editState) error {
	action, n, _ := strings.Cut(r.PostForm.Get("do"), ":")
	specs := editSpecs[f.Type]
	v := &editView{Unsaved: true}

	if i, err := strconv.Atoi(n); action == "remove" && err == nil && i >= 0 && i < len(f.Rows) {
		f.Rows = slices.Delete(f.Rows, i, i+1)
	}
	errs := f.merge(specs)

	switch action {
	case "add", "remove":
		if action == "add" {
			kind := "css"
			if opts, err := editObject(f.JSON); err == nil {
				switch value.ToS(opts.Get("type")) {
				case "json":
					kind = "path"
				case "text":
					kind = "regexp"
				}
			}
			f.Rows = append(f.Rows, editRow{Kind: kind})
		}
		v.State, v.Errors = f, errs
		return s.editShow(w, r, http.StatusOK, v)

	case "store":
		var notice, problem string
		if len(errs) == 0 {
			var err error
			if notice, problem, err = s.editStore(r.Context(), &f, r.PostForm, n); err != nil {
				return err
			}
		}
		v.State, v.Errors = f, errs
		v.Dry.Notice, v.Dry.Failed = notice, problem
		return s.editShow(w, r, http.StatusOK, v)

	case "dry", "fetch":
		v.State, v.Errors = f, errs
		if err := s.editDryRun(r.Context(), v, action == "fetch"); err != nil {
			return err
		}
		if r.Header.Get("X-Fragment") != "" {
			return s.editFragment(w, r, v)
		}
		status := http.StatusOK
		if len(errs) > 0 {
			status = http.StatusUnprocessableEntity
		}
		return s.editShow(w, r, status, v)
	}

	form, err := f.agentForm()
	if err != nil {
		errs["keep"] = err.Error()
	}
	if len(errs) == 0 {
		id, err := s.backend.SaveAgent(r.Context(), form)
		var invalid *FormError
		var refused *UserError
		switch {
		case errors.As(err, &invalid):
			errs = errorsOf(invalid.Problems)
		case errors.As(err, &refused):
			errs[""] = refused.Message
		case err != nil:
			return err
		default:
			text := "Saved."
			if f.ID == 0 {
				text = "Agent created."
			}
			if found := editFindSecrets(f.Type, f.JSON); len(found) > 0 {
				text += " “" + found[0].Label + "” looks like a secret: open Edit to store it as a credential."
			}
			return s.done(w, r, agentURL(id), text)
		}
	}
	v.State, v.Errors = f, errs
	return s.editShow(w, r, http.StatusUnprocessableEntity, v)
}

// editDryRun runs the options as they stand on the page. errs of the view hold
// what stopped the merge.
func (s *server) editDryRun(ctx context.Context, v *editView, fetchAgain bool) error {
	f := &v.State
	d := &v.Dry
	d.Ran = true
	d.Reuse = f.Reuse
	refuse := func(messages ...string) {
		d.Errors = append(d.Errors, messages...)
	}
	for _, m := range v.Errors {
		refuse(m)
	}
	f.Event = strings.TrimSpace(f.Event)
	if f.Event != "" {
		if _, err := editObject(f.Event); err != nil {
			refuse("The pasted event must be a JSON object.")
		}
	}
	form, err := f.agentForm()
	if err != nil {
		form.KeepEvents = 0 // it does not matter to a dry run
	}
	if len(d.Errors) > 0 {
		slices.Sort(d.Errors)
		return nil
	}
	q := DryRunRequest{Form: form, Event: f.Event, CallModel: f.CallModel}
	if f.Event == "" {
		q.EventID = f.EventID
	}
	if !fetchAgain {
		q.Reuse = f.Reuse
	}
	res, err := s.backend.DryRun(ctx, q)
	var invalid *FormError
	var refused *UserError
	switch {
	case errors.As(err, &invalid):
		v.Errors = errorsOf(invalid.Problems)
		for _, p := range invalid.Problems {
			refuse(p.Message)
		}
		return nil
	case errors.As(err, &refused):
		refuse(refused.Message)
		return nil
	case errors.Is(err, ErrNotFound) && q.EventID != 0:
		refuse("That event no longer exists. Choose another.")
		return nil
	case err != nil:
		return err
	}
	d.Result, d.Reuse, d.Fix = res, res.Reuse, suggest(res.Error)
	return nil
}
