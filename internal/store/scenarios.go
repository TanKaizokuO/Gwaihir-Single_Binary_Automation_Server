package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Scenario is a named group of agents.
type Scenario struct {
	ID          int64
	GUID        string // made when empty
	Name        string
	Description string
	SourceURL   string
	Extra       string // unknown fields of the file, a JSON object
	CreatedAt   time.Time
	UpdatedAt   time.Time
	Agents      int // how many; filled in when read
	Enabled     int // how many of them are on
	Failing     int
	Unsupported int
}

const scenarioColumns = `s.id, s.guid, s.name, s.description, s.source_url, s.extra, s.created_at, s.updated_at,
	(SELECT COUNT(*) FROM scenario_agents m WHERE m.scenario_id = s.id),
	(SELECT COUNT(*) FROM scenario_agents m JOIN agents a ON a.id = m.agent_id WHERE m.scenario_id = s.id AND NOT a.disabled),
	(SELECT COUNT(*) FROM scenario_agents m JOIN agents a ON a.id = m.agent_id WHERE m.scenario_id = s.id AND NOT a.disabled AND a.failing_since IS NOT NULL),
	(SELECT COUNT(*) FROM scenario_agents m JOIN agents a ON a.id = m.agent_id WHERE m.scenario_id = s.id AND a.placeholder)`

func scanScenario(r row) (Scenario, error) {
	var s Scenario
	var created, updated sql.NullInt64
	err := r.Scan(&s.ID, &s.GUID, &s.Name, &s.Description, &s.SourceURL, &s.Extra, &created, &updated, &s.Agents, &s.Enabled, &s.Failing, &s.Unsupported)
	s.CreatedAt, s.UpdatedAt = when(created), when(updated)
	return s, err
}

// Scenarios lists the scenarios by name.
func (s *Store) Scenarios(ctx context.Context) ([]Scenario, error) {
	return query(ctx, s.read, scanScenario, `SELECT `+scenarioColumns+` FROM scenarios s ORDER BY s.name COLLATE NOCASE, s.id`)
}

// Scenario returns one scenario.
func (s *Store) Scenario(ctx context.Context, id int64) (Scenario, error) {
	return one(ctx, s.read, scanScenario, `SELECT `+scenarioColumns+` FROM scenarios s WHERE s.id = ?`, id)
}

// ScenarioByGUID returns the scenario with a guid.
func (s *Store) ScenarioByGUID(ctx context.Context, guid string) (Scenario, error) {
	return one(ctx, s.read, scanScenario, `SELECT `+scenarioColumns+` FROM scenarios s WHERE s.guid = ?`, guid)
}

// ScenarioAgents returns the agents of a scenario in full, in the order of its
// file. Export uses it together with Links.
func (s *Store) ScenarioAgents(ctx context.Context, id int64) ([]Agent, error) {
	return query(ctx, s.read, scanAgent, `SELECT `+agentColumns+` FROM scenario_agents m JOIN agents a ON a.id = m.agent_id
		WHERE m.scenario_id = ? ORDER BY m.place, a.id`, id)
}

// Memberships returns the scenarios of every agent that is in one, by name.
func (s *Store) Memberships(ctx context.Context) (map[int64][]Ref, error) {
	type member struct {
		agent int64
		in    Ref
	}
	list, err := query(ctx, s.read, func(r row) (m member, err error) {
		err = r.Scan(&m.agent, &m.in.ID, &m.in.Name)
		return m, err
	}, `SELECT m.agent_id, s.id, s.name FROM scenarios s JOIN scenario_agents m ON m.scenario_id = s.id ORDER BY s.name COLLATE NOCASE, s.id`)
	out := map[int64][]Ref{}
	for _, m := range list {
		out[m.agent] = append(out[m.agent], m.in)
	}
	return out, err
}

// saveScenario adds a scenario or updates the one with its guid.
func saveScenario(ctx context.Context, tx *sql.Tx, x Scenario, now time.Time) (int64, error) {
	if x.Name = strings.TrimSpace(x.Name); x.Name == "" {
		return 0, errors.New("the scenario needs a name")
	}
	extra, err := object("extra", x.Extra)
	if err != nil {
		return 0, err
	}
	if x.GUID == "" {
		x.GUID = newGUID()
	}
	return one(ctx, tx, scanInt, `
		INSERT INTO scenarios (guid, name, description, source_url, extra, created_at, updated_at) VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?6)
		ON CONFLICT (guid) DO UPDATE SET name = excluded.name, description = excluded.description,
			source_url = excluded.source_url, extra = excluded.extra, updated_at = excluded.updated_at
		RETURNING id`, x.GUID, x.Name, x.Description, x.SourceURL, extra, now.UnixNano())
}

func setScenarioAgents(ctx context.Context, tx *sql.Tx, id int64, agents []int64) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM scenario_agents WHERE scenario_id = ?`, id); err != nil {
		return err
	}
	for _, a := range agents {
		if err := addToScenario(ctx, tx, id, a); err != nil {
			return fmt.Errorf("adding agent %d: %w", a, err)
		}
	}
	return nil
}

// CreateScenario adds a scenario with these agents and returns its id.
func (s *Store) CreateScenario(ctx context.Context, x Scenario, agents []int64) (id int64, err error) {
	err = s.tx(ctx, func(tx *sql.Tx) error {
		if x.GUID != "" {
			if _, err := one(ctx, tx, scanInt, `SELECT id FROM scenarios WHERE guid = ?`, x.GUID); err == nil {
				return ErrExists
			}
		}
		if id, err = saveScenario(ctx, tx, x, time.Now()); err != nil {
			return err
		}
		return setScenarioAgents(ctx, tx, id, agents)
	})
	return id, err
}

// UpdateScenario saves a scenario's own fields; its guid does not change. A
// nil agent list leaves its agents as they are.
func (s *Store) UpdateScenario(ctx context.Context, x Scenario, agents []int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		old, err := one(ctx, tx, scanScenario, `SELECT `+scenarioColumns+` FROM scenarios s WHERE s.id = ?`, x.ID)
		if err != nil {
			return err
		}
		x.GUID = old.GUID
		if _, err := saveScenario(ctx, tx, x, time.Now()); err != nil {
			return err
		}
		if agents == nil {
			return nil
		}
		return setScenarioAgents(ctx, tx, x.ID, agents)
	})
}

// DeleteScenario removes a scenario. With its agents, those that are in no
// other scenario go too.
func (s *Store) DeleteScenario(ctx context.Context, id int64, withAgents bool) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if withAgents {
			if _, err := tx.ExecContext(ctx, `DELETE FROM agents WHERE id IN (SELECT agent_id FROM scenario_agents WHERE scenario_id = ?1)
				AND id NOT IN (SELECT agent_id FROM scenario_agents WHERE scenario_id != ?1)`, id); err != nil {
				return err
			}
		}
		return must(tx.ExecContext(ctx, `DELETE FROM scenarios WHERE id = ?`, id))
	})
}

// SetScenarioDisabled turns all agents of a scenario off or on, and returns how
// many changed.
func (s *Store) SetScenarioDisabled(ctx context.Context, id int64, disabled, dropPending bool) (int, error) {
	agents, err := query(ctx, s.read, scanInt, `SELECT a.id FROM scenario_agents m JOIN agents a ON a.id = m.agent_id
		WHERE m.scenario_id = ? AND NOT a.placeholder AND a.disabled != ? ORDER BY m.place`, id, disabled)
	if err != nil {
		return 0, err
	}
	return len(agents), s.SetDisabled(ctx, agents, disabled, dropPending)
}

// ImportLink joins two agents by their places in Import.Agents.
type ImportLink struct{ Source, Receiver int }

// ImportAgent is one agent of an import.
type ImportAgent struct {
	Agent
	// Keep leaves an agent that is already there as it is.
	Keep bool
}

// Import is a scenario that is ready to save.
type Import struct {
	Scenario     Scenario
	Agents       []ImportAgent
	Links        []ImportLink
	ControlLinks []ImportLink // Source is the controller
}

// Imported says what an import did.
type Imported struct {
	Scenario int64
	Agents   []int64 // the ids, in the order of the import
	Created  []bool  // false: the agent was there before
}

// SaveImport saves a whole scenario in one transaction. Scenario and agents
// are matched by guid; an agent that is known keeps its id, events, memory,
// position and other links.
func (s *Store) SaveImport(ctx context.Context, in Import) (out Imported, err error) {
	err = s.tx(ctx, func(tx *sql.Tx) error {
		now := time.Now()
		out = Imported{}
		if out.Scenario, err = saveScenario(ctx, tx, in.Scenario, now); err != nil {
			return err
		}
		for _, a := range in.Agents {
			id, err := one(ctx, tx, scanInt, `SELECT id FROM agents WHERE guid = ?`, a.GUID)
			created := errors.Is(err, ErrNotFound)
			switch {
			case created:
				id, err = insertAgent(ctx, tx, a.Agent, now)
			case err == nil && !a.Keep:
				a.ID = id
				err = updateAgent(ctx, tx, a.Agent, now)
			}
			if err != nil {
				return fmt.Errorf("agent %q: %w", a.Name, err)
			}
			out.Agents, out.Created = append(out.Agents, id), append(out.Created, created)
			if err := addToScenario(ctx, tx, out.Scenario, id); err != nil {
				return err
			}
		}
		for _, x := range []struct {
			links []ImportLink
			add   func(context.Context, *sql.Tx, int64, int64) error
		}{{in.Links, addLink}, {in.ControlLinks, addControl}} {
			for _, l := range x.links {
				if min(l.Source, l.Receiver) < 0 || max(l.Source, l.Receiver) >= len(out.Agents) {
					return errors.New("a link points at an agent that is not in the scenario")
				}
				if err := x.add(ctx, tx, out.Agents[l.Source], out.Agents[l.Receiver]); err != nil {
					return err
				}
			}
		}
		return wakeAll(ctx, tx, now)
	})
	return out, err
}
