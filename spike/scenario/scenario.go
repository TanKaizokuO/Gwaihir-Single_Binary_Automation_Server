// Package scenario reads Huginn scenario files, schema version 1.
//
// Phase 0 code: throwaway.
package scenario

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/spike/agent"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/spike/engine"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/spike/store"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/spike/value"
)

type file struct {
	SchemaVersion int               `json:"schema_version"`
	Name          string            `json:"name"`
	Agents        []json.RawMessage `json:"agents"`
	Links         []struct {
		Source   int `json:"source"`
		Receiver int `json:"receiver"`
	} `json:"links"`
}

type entry struct {
	Type     string          `json:"type"`
	Name     string          `json:"name"`
	GUID     string          `json:"guid"`
	Disabled bool            `json:"disabled"`
	Options  json.RawMessage `json:"options"`
	Schedule string          `json:"schedule"`
	KeepFor  int64           `json:"keep_events_for"`
}

// Outcome says what an imported agent will do.
type Outcome string

// The outcomes.
const (
	Works        Outcome = "works"
	NeedsYou     Outcome = "needs you"
	NotSupported Outcome = "not supported (placeholder)"
)

// Line is one agent of the import report.
type Line struct {
	Name, Type string
	Outcome    Outcome
	Problems   []string
}

// Plan is a scenario made ready to import.
type Plan struct {
	Name   string
	Agents []store.Agent
	Links  []store.Link
	Report []Line
}

// Read parses a scenario file. With start, agents are on as the file says;
// without it all are disabled. Placeholders and agents with problems are
// always disabled.
func Read(data []byte, start bool, now time.Time) (*Plan, error) {
	var f file
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("not a scenario file: %w", err)
	}
	if f.SchemaVersion != 1 || len(f.Agents) == 0 {
		return nil, errors.New("not a scenario file of schema version 1")
	}
	p := &Plan{Name: f.Name}
	guids := map[string]bool{}
	for i, raw := range f.Agents {
		var e entry
		if err := json.Unmarshal(raw, &e); err != nil {
			return nil, fmt.Errorf("agent %d: %w", i, err)
		}
		if e.GUID == "" || guids[e.GUID] {
			return nil, fmt.Errorf("agent %d has no guid of its own", i)
		}
		guids[e.GUID] = true
		options := string(e.Options)
		if options == "" || options == "null" {
			options = "{}"
		}
		kind := strings.TrimPrefix(e.Type, "Agents::")
		a := store.Agent{
			GUID: e.GUID, Type: e.Type, Name: e.Name, Options: options, Source: string(raw),
			Schedule: "never", KeepFor: time.Duration(e.KeepFor) * time.Second,
			Disabled: !start || e.Disabled,
		}
		line := Line{Name: e.Name, Type: kind, Outcome: Works}
		code, ok := agent.Lookup(e.Type)
		if !ok {
			line.Outcome, a.Disabled = NotSupported, true
		} else {
			m := value.NewMap()
			if err := m.UnmarshalJSON([]byte(options)); err != nil {
				return nil, fmt.Errorf("agent %q: options: %w", e.Name, err)
			}
			for _, problem := range code.Validate(m) {
				line.Problems = append(line.Problems, problem.Message)
			}
			if agent.CanSchedule(e.Type) && e.Schedule != "" {
				a.Schedule = e.Schedule
				if e.Schedule != "never" && engine.Next(e.Schedule, now).IsZero() {
					line.Problems = append(line.Problems, "unknown schedule "+e.Schedule)
				}
			}
			if strings.Contains(options, "{% credential") || strings.Contains(options, "{%- credential") {
				line.Problems = append(line.Problems, "uses a credential, which the spike cannot store")
			}
			if len(line.Problems) > 0 {
				line.Outcome, a.Disabled = NeedsYou, true
			}
		}
		a.NextRun = engine.Next(a.Schedule, now)
		p.Agents = append(p.Agents, a)
		p.Report = append(p.Report, line)
	}
	for _, l := range f.Links {
		if l.Source < 0 || l.Source >= len(p.Agents) || l.Receiver < 0 || l.Receiver >= len(p.Agents) {
			return nil, errors.New("a link points at an agent that is not there")
		}
		p.Links = append(p.Links, store.Link{Source: l.Source, Receiver: l.Receiver})
	}
	return p, nil
}

// Save writes a plan to the store.
func Save(ctx context.Context, s *store.Store, p *Plan) error {
	return s.Import(ctx, p.Agents, p.Links)
}
