package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/secret"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

// Agent is one configured agent.
type Agent struct {
	ID          int64
	GUID        string // made when empty
	Type        string // as in scenario files: "Agents::WebsiteAgent"
	Name        string
	Options     string // the original JSON text
	Memory      string // JSON
	Schedule    string // Huginn's name, or "never"
	KeepFor     time.Duration
	Propagate   bool // propagate_immediately, kept for export only
	Disabled    bool
	Placeholder bool   // the type is not supported; it never runs
	Extra       string // unknown scenario fields, a JSON object
	Position    int64
	NextRun     time.Time // zero when not scheduled or not worked out yet
	CreatedAt   time.Time
	UpdatedAt   time.Time

	LastRunID    int64
	LastRun      time.Time
	LastError    string
	FailingSince time.Time
	LastEvent    time.Time // last event made or found again
	LastReceive  time.Time
	EmptyRuns    int // runs in a row whose selectors matched nothing
}

// State is what the screens say about an agent.
type State string

// The states of an agent.
const (
	Working     State = "working"
	Failing     State = "failing"
	Disabled    State = "disabled"
	Unsupported State = "unsupported"
	New         State = "new" // enabled, but has not run yet
)

// State returns the agent's state.
func (a Agent) State() State {
	switch {
	case a.Placeholder:
		return Unsupported
	case a.Disabled:
		return Disabled
	case !a.FailingSince.IsZero():
		return Failing
	case a.LastRun.IsZero():
		return New
	}
	return Working
}

const stateSQL = `CASE WHEN a.placeholder THEN 'unsupported' WHEN a.disabled THEN 'disabled'
	WHEN a.failing_since IS NOT NULL THEN 'failing' WHEN a.last_run_at IS NULL THEN 'new' ELSE 'working' END`

const agentColumns = `a.id, a.guid, a.type, a.name, a.options, a.memory, a.schedule, a.keep_events_for, a.propagate_immediately,
	a.disabled, a.placeholder, a.extra, a.position, a.next_run_at, a.created_at, a.updated_at,
	a.last_run_id, a.last_run_at, a.last_error, a.failing_since, a.last_event_at, a.last_receive_at, a.empty_runs`

func agentFields(a *Agent) (dest []any, finish func()) {
	var keep int64
	var next, created, updated, lastID, last, failing, event, receive sql.NullInt64
	dest = []any{&a.ID, &a.GUID, &a.Type, &a.Name, &a.Options, &a.Memory, &a.Schedule, &keep, &a.Propagate,
		&a.Disabled, &a.Placeholder, &a.Extra, &a.Position, &next, &created, &updated,
		&lastID, &last, &a.LastError, &failing, &event, &receive, &a.EmptyRuns}
	return dest, func() {
		a.KeepFor = time.Duration(keep) * time.Second
		a.NextRun, a.CreatedAt, a.UpdatedAt = when(next), when(created), when(updated)
		a.LastRunID, a.LastRun, a.FailingSince = lastID.Int64, when(last), when(failing)
		a.LastEvent, a.LastReceive = when(event), when(receive)
	}
}

func scanAgent(r row) (Agent, error) {
	var a Agent
	dest, finish := agentFields(&a)
	err := r.Scan(dest...)
	finish()
	return a, err
}

func agentByID(ctx context.Context, db querier, id int64) (Agent, error) {
	return one(ctx, db, scanAgent, `SELECT `+agentColumns+` FROM agents a WHERE a.id = ?`, id)
}

// Agent returns one agent.
func (s *Store) Agent(ctx context.Context, id int64) (Agent, error) {
	return agentByID(ctx, s.read, id)
}

// AgentByGUID returns the agent with a guid.
func (s *Store) AgentByGUID(ctx context.Context, guid string) (Agent, error) {
	return one(ctx, s.read, scanAgent, `SELECT `+agentColumns+` FROM agents a WHERE a.guid = ?`, guid)
}

// AgentsByName returns the agents with exactly this name.
func (s *Store) AgentsByName(ctx context.Context, name string) ([]Agent, error) {
	return query(ctx, s.read, scanAgent, `SELECT `+agentColumns+` FROM agents a WHERE a.name = ? COLLATE NOCASE ORDER BY a.id`, name)
}

// Ref names an agent or a scenario.
type Ref struct {
	ID   int64
	Name string
	Type string // of an agent
}

func scanRef(r row) (Ref, error) {
	var x Ref
	err := r.Scan(&x.ID, &x.Name, &x.Type)
	return x, err
}

// AgentRow is one line of the agent list. Options, Memory and Extra are empty.
type AgentRow struct {
	Agent
	EventsToday int // events of the last 24 hours
	Running     bool
	Waiting     bool
}

// AgentFilter narrows the agent list. Zero fields do not filter.
type AgentFilter struct {
	Scenario int64
	State    State
	Name     string  // part of the name
	IDs      []int64 // nil does not filter
	Limit    int     // 0 is all
	Offset   int
}

// Agents lists agents by name, with what the list screen shows.
func (s *Store) Agents(ctx context.Context, f AgentFilter) ([]AgentRow, error) {
	columns := strings.NewReplacer("a.options", "''", "a.memory", "''", "a.extra", "''").Replace(agentColumns)
	where, args := "1 = 1", []any{time.Now().Add(-24 * time.Hour).UnixNano()}
	if f.Scenario != 0 {
		where += ` AND a.id IN (SELECT agent_id FROM scenario_agents WHERE scenario_id = ?)`
		args = append(args, f.Scenario)
	}
	if f.State != "" {
		where += ` AND ` + stateSQL + ` = ?`
		args = append(args, string(f.State))
	}
	if f.Name != "" {
		where += ` AND instr(lower(a.name), lower(?)) > 0`
		args = append(args, f.Name)
	}
	if f.IDs != nil {
		where += ` AND a.id IN (SELECT value FROM json_each(?))`
		args = append(args, ids(f.IDs))
	}
	limit := f.Limit
	if limit <= 0 {
		limit = -1
	}
	return query(ctx, s.read, func(r row) (AgentRow, error) {
		var a AgentRow
		dest, finish := agentFields(&a.Agent)
		err := r.Scan(append(dest, &a.EventsToday, &a.Running, &a.Waiting)...)
		finish()
		return a, err
	}, `
		WITH today AS MATERIALIZED (SELECT agent_id, COUNT(*) AS n FROM events INDEXED BY events_created WHERE created_at > ? GROUP BY agent_id)
		SELECT `+columns+`, COALESCE(today.n, 0),
			EXISTS (SELECT 1 FROM runs r WHERE r.agent_id = a.id AND r.state = 'running'),
			EXISTS (SELECT 1 FROM runs r WHERE r.agent_id = a.id AND r.state = 'waiting' AND r.manual = 0)
		FROM agents a LEFT JOIN today ON today.agent_id = a.id
		WHERE `+where+` ORDER BY a.name COLLATE NOCASE, a.id LIMIT ? OFFSET ?`, append(args, limit, f.Offset)...)
}

// CountAgents returns how many agents are in each state.
func (s *Store) CountAgents(ctx context.Context) (map[State]int, error) {
	return counts[State](ctx, s.read, `SELECT `+stateSQL+` AS state, COUNT(*) FROM agents a GROUP BY state`)
}

func counts[K ~string](ctx context.Context, db querier, q string, args ...any) (map[K]int, error) {
	type pair struct {
		k K
		n int
	}
	list, err := query(ctx, db, func(r row) (p pair, err error) {
		err = r.Scan(&p.k, &p.n)
		return p, err
	}, q, args...)
	out := map[K]int{}
	for _, p := range list {
		out[p.k] = p.n
	}
	return out, err
}

// AgentDetail is one agent with everything it is connected to.
type AgentDetail struct {
	Agent
	Sources      []Ref // agents whose events it receives
	Receivers    []Ref // agents that receive its events
	Controls     []Ref // agents it controls
	ControlledBy []Ref
	Scenarios    []Ref
	Running      bool
}

// AgentDetail returns one agent with its links both ways.
func (s *Store) AgentDetail(ctx context.Context, id int64) (AgentDetail, error) {
	var d AgentDetail
	var err error
	if d.Agent, err = s.Agent(ctx, id); err != nil {
		return d, err
	}
	for _, q := range []struct {
		dest *[]Ref
		sql  string
	}{
		{&d.Sources, `SELECT a.id, a.name, a.type FROM links l JOIN agents a ON a.id = l.source_id WHERE l.receiver_id = ? ORDER BY a.name COLLATE NOCASE`},
		{&d.Receivers, `SELECT a.id, a.name, a.type FROM links l JOIN agents a ON a.id = l.receiver_id WHERE l.source_id = ? ORDER BY a.name COLLATE NOCASE`},
		{&d.Controls, `SELECT a.id, a.name, a.type FROM control_links l JOIN agents a ON a.id = l.target_id WHERE l.controller_id = ? ORDER BY a.name COLLATE NOCASE`},
		{&d.ControlledBy, `SELECT a.id, a.name, a.type FROM control_links l JOIN agents a ON a.id = l.controller_id WHERE l.target_id = ? ORDER BY a.name COLLATE NOCASE`},
		{&d.Scenarios, `SELECT s.id, s.name, '' FROM scenario_agents l JOIN scenarios s ON s.id = l.scenario_id WHERE l.agent_id = ? ORDER BY s.name COLLATE NOCASE`},
	} {
		if *q.dest, err = query(ctx, s.read, scanRef, q.sql, id); err != nil {
			return d, err
		}
	}
	n, err := one(ctx, s.read, scanInt, `SELECT EXISTS (SELECT 1 FROM runs WHERE agent_id = ? AND state = 'running')`, id)
	d.Running = n != 0
	return d, err
}

// Relations are the connections of an agent to save. A nil list leaves what is
// there; an empty one removes all.
type Relations struct {
	Sources, Receivers, Controls, ControlledBy, Scenarios []int64
}

func check(a *Agent) (err error) {
	if a.Name = strings.TrimSpace(a.Name); a.Name == "" {
		return errors.New("the agent needs a name")
	}
	if a.Type == "" {
		return errors.New("the agent needs a type")
	}
	if a.Schedule == "" {
		a.Schedule = "never"
	}
	if a.KeepFor < 0 {
		a.KeepFor = 0
	}
	if a.Options, err = object("options", a.Options); err != nil {
		return err
	}
	if a.Memory, err = object("memory", a.Memory); err != nil {
		return err
	}
	a.Extra, err = object("extra", a.Extra)
	return err
}

func insertAgent(ctx context.Context, tx *sql.Tx, a Agent, now time.Time) (int64, error) {
	if err := check(&a); err != nil {
		return 0, err
	}
	if a.GUID == "" {
		a.GUID = newGUID()
	}
	return one(ctx, tx, scanInt, `
		INSERT INTO agents (guid, type, name, options, memory, schedule, keep_events_for, propagate_immediately,
			disabled, placeholder, extra, created_at, updated_at, enabled_at)
		VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10, ?11, ?12, ?12, ?12) RETURNING id`,
		a.GUID, a.Type, a.Name, a.Options, a.Memory, a.Schedule, int64(a.KeepFor/time.Second), a.Propagate,
		a.Disabled || a.Placeholder, a.Placeholder, a.Extra, now.UnixNano())
}

// updateAgent saves the fields a person may change. Memory, position and guid
// stay as they are.
func updateAgent(ctx context.Context, tx *sql.Tx, a Agent, now time.Time) error {
	if err := check(&a); err != nil {
		return err
	}
	old, err := agentByID(ctx, tx, a.ID)
	if err != nil {
		return err
	}
	off := a.Disabled || a.Placeholder
	if _, err := tx.ExecContext(ctx, `
		UPDATE agents SET type = ?2, name = ?3, options = ?4, schedule = ?5, keep_events_for = ?6, propagate_immediately = ?7,
			disabled = ?8, placeholder = ?9, extra = ?10, updated_at = ?11,
			next_run_at = CASE WHEN schedule = ?5 AND disabled = ?8 THEN next_run_at END,
			enabled_at = CASE WHEN disabled AND NOT ?8 THEN ?11 ELSE enabled_at END,
			empty_runs = 0
		WHERE id = ?1`,
		a.ID, a.Type, a.Name, a.Options, a.Schedule, int64(a.KeepFor/time.Second), a.Propagate,
		off, a.Placeholder, a.Extra, now.UnixNano()); err != nil {
		return err
	}
	if off && !old.Disabled {
		if err := dropChecks(ctx, tx, a.ID); err != nil {
			return err
		}
	}
	if a.KeepFor == old.KeepFor {
		return nil
	}
	// As upstream, a new retention also applies to the events already there.
	var keep any
	if a.KeepFor > 0 {
		keep = int64(a.KeepFor)
	}
	_, err = tx.ExecContext(ctx, `UPDATE events SET expires_at = created_at + ? WHERE agent_id = ?`, keep, a.ID)
	return err
}

func dropChecks(ctx context.Context, tx *sql.Tx, agent int64) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM runs WHERE agent_id = ? AND trigger = 'check' AND state = 'waiting'`, agent)
	return err
}

// addLink joins two agents. Only events made from now on pass.
func addLink(ctx context.Context, tx *sql.Tx, source, receiver int64) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO links (source_id, receiver_id, after_event) VALUES (?, ?, (SELECT COALESCE(MAX(id), 0) FROM events))
		ON CONFLICT DO NOTHING`, source, receiver)
	return err
}

func addControl(ctx context.Context, tx *sql.Tx, controller, target int64) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO control_links (controller_id, target_id) VALUES (?, ?) ON CONFLICT DO NOTHING`, controller, target)
	return err
}

func addToScenario(ctx context.Context, tx *sql.Tx, scenario, agent int64) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO scenario_agents (scenario_id, agent_id, place)
		VALUES (?1, ?2, (SELECT COALESCE(MAX(place), 0) + 1 FROM scenario_agents WHERE scenario_id = ?1))
		ON CONFLICT DO NOTHING`, scenario, agent)
	return err
}

func setRelations(ctx context.Context, tx *sql.Tx, id int64, r Relations) error {
	for _, x := range []struct {
		list   []int64
		remove string
		add    func(other int64) error
	}{
		{r.Sources, `DELETE FROM links WHERE receiver_id = ? AND source_id NOT IN (SELECT value FROM json_each(?))`,
			func(o int64) error { return addLink(ctx, tx, o, id) }},
		{r.Receivers, `DELETE FROM links WHERE source_id = ? AND receiver_id NOT IN (SELECT value FROM json_each(?))`,
			func(o int64) error { return addLink(ctx, tx, id, o) }},
		{r.Controls, `DELETE FROM control_links WHERE controller_id = ? AND target_id NOT IN (SELECT value FROM json_each(?))`,
			func(o int64) error { return addControl(ctx, tx, id, o) }},
		{r.ControlledBy, `DELETE FROM control_links WHERE target_id = ? AND controller_id NOT IN (SELECT value FROM json_each(?))`,
			func(o int64) error { return addControl(ctx, tx, o, id) }},
		{r.Scenarios, `DELETE FROM scenario_agents WHERE agent_id = ? AND scenario_id NOT IN (SELECT value FROM json_each(?))`,
			func(o int64) error { return addToScenario(ctx, tx, o, id) }},
	} {
		if x.list == nil {
			continue
		}
		if _, err := tx.ExecContext(ctx, x.remove, id, ids(x.list)); err != nil {
			return err
		}
		for _, other := range x.list {
			if err := x.add(other); err != nil {
				return fmt.Errorf("connecting to %d: %w", other, err)
			}
		}
	}
	return nil
}

// setSecret gives an agent with an address of its own a random secret if it
// has none, or with renew always. A secret that is a template stays.
func setSecret(a *Agent, renew bool) error {
	key := map[string]string{"WebhookAgent": "secret", "DataOutputAgent": "secrets"}[strings.TrimPrefix(a.Type, "Agents::")]
	if key == "" || a.Placeholder {
		return nil
	}
	text, err := object("options", a.Options)
	if err != nil {
		return err
	}
	options := value.NewMap()
	if err := options.UnmarshalJSON([]byte(text)); err != nil {
		return err
	}
	list, isList := options.Get(key).([]any)
	if !isList {
		list = []any{options.Get(key)}
	}
	for _, v := range list {
		if s := strings.TrimSpace(value.ToS(v)); s != "" && (!renew || strings.Contains(s, "{")) {
			return nil
		}
	}
	var fresh any = secret.NewToken()
	if key == "secrets" {
		fresh = []any{fresh}
	}
	options.Set(key, fresh)
	var b bytes.Buffer
	if err := json.Indent(&b, []byte(value.Dump(options)), "", "  "); err != nil {
		return err
	}
	a.Options = b.String()
	return nil
}

// CreateAgent adds an agent and returns its id. A webhook or feed without a
// secret gets a random one.
func (s *Store) CreateAgent(ctx context.Context, a Agent, r Relations) (id int64, err error) {
	if err := setSecret(&a, false); err != nil {
		return 0, err
	}
	err = s.tx(ctx, func(tx *sql.Tx) error {
		if id, err = insertAgent(ctx, tx, a, time.Now()); err != nil {
			return err
		}
		return setRelations(ctx, tx, id, r)
	})
	return id, err
}

// UpdateAgent saves an edited agent. Memory, position and guid do not change.
func (s *Store) UpdateAgent(ctx context.Context, a Agent, r Relations) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := updateAgent(ctx, tx, a, time.Now()); err != nil {
			return err
		}
		if err := setRelations(ctx, tx, a.ID, r); err != nil {
			return err
		}
		return wakeAll(ctx, tx, time.Now())
	})
}

// DeleteAgent removes an agent with its events, runs and links.
func (s *Store) DeleteAgent(ctx context.Context, id int64) error {
	return must(s.write.ExecContext(ctx, `DELETE FROM agents WHERE id = ?`, id))
}

// DuplicateAgent copies an agent with its links and scenarios. The copy is
// disabled, with empty memory and new secrets for its address.
func (s *Store) DuplicateAgent(ctx context.Context, id int64) (copied int64, err error) {
	err = s.tx(ctx, func(tx *sql.Tx) error {
		a, err := agentByID(ctx, tx, id)
		if err != nil {
			return err
		}
		a.GUID, a.Name, a.Memory, a.Disabled = "", "Copy of "+a.Name, "", true
		if err := setSecret(&a, true); err != nil {
			return err
		}
		if copied, err = insertAgent(ctx, tx, a, time.Now()); err != nil {
			return err
		}
		for _, q := range []string{
			`INSERT INTO links SELECT source_id, ?2, (SELECT COALESCE(MAX(id), 0) FROM events) FROM links WHERE receiver_id = ?1`,
			`INSERT INTO links SELECT ?2, receiver_id, (SELECT COALESCE(MAX(id), 0) FROM events) FROM links WHERE source_id = ?1 AND receiver_id != ?2`,
			`INSERT INTO control_links SELECT controller_id, ?2 FROM control_links WHERE target_id = ?1`,
			`INSERT INTO control_links SELECT ?2, target_id FROM control_links WHERE controller_id = ?1 AND target_id != ?2`,
			`INSERT INTO scenario_agents SELECT scenario_id, ?2, place FROM scenario_agents WHERE agent_id = ?1`,
		} {
			if _, err := tx.ExecContext(ctx, q, id, copied); err != nil {
				return err
			}
		}
		return nil
	})
	return copied, err
}

// SetDisabled turns agents off or on. Placeholders stay off. When turning on,
// dropPending skips the events that arrived while the agent was off.
func (s *Store) SetDisabled(ctx context.Context, agents []int64, disabled, dropPending bool) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		now := time.Now()
		for _, id := range agents {
			if disabled {
				if _, err := tx.ExecContext(ctx, `UPDATE agents SET disabled = 1, next_run_at = NULL WHERE id = ?`, id); err != nil {
					return err
				}
				if err := dropChecks(ctx, tx, id); err != nil {
					return err
				}
				continue
			}
			if dropPending {
				if _, err := tx.ExecContext(ctx, `UPDATE agents SET position = (SELECT COALESCE(MAX(id), 0) FROM events) WHERE id = ? AND disabled`, id); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `DELETE FROM runs WHERE agent_id = ? AND trigger = 'receive' AND state = 'waiting'`, id); err != nil {
					return err
				}
			}
			if _, err := tx.ExecContext(ctx, `UPDATE agents SET disabled = 0, next_run_at = NULL, enabled_at = ?, empty_runs = 0
				WHERE id = ? AND disabled AND NOT placeholder`, now.UnixNano(), id); err != nil {
				return err
			}
		}
		return wakeAll(ctx, tx, now)
	})
}

// SetMemory replaces an agent's memory. An empty text clears it.
func (s *Store) SetMemory(ctx context.Context, id int64, memory string) error {
	memory, err := object("memory", memory)
	if err != nil {
		return err
	}
	return must(s.write.ExecContext(ctx, `UPDATE agents SET memory = ? WHERE id = ?`, memory, id))
}

// SetPlaceholder marks agents of a type as unsupported, or as supported again.
func (s *Store) SetPlaceholder(ctx context.Context, kind string, placeholder bool) error {
	_, err := s.write.ExecContext(ctx, `UPDATE agents SET placeholder = ?1, disabled = 1, next_run_at = NULL WHERE type = ?2 AND placeholder != ?1`, placeholder, kind)
	return err
}

// PlaceholderTypes returns the types of the placeholders.
func (s *Store) PlaceholderTypes(ctx context.Context) ([]string, error) {
	return query(ctx, s.read, scanText, `SELECT DISTINCT type FROM agents WHERE placeholder`)
}

// Link joins two agents.
type Link struct{ Source, Receiver int64 }

func scanLink(r row) (Link, error) {
	var l Link
	err := r.Scan(&l.Source, &l.Receiver)
	return l, err
}

// Links returns the event links and the control links between the agents of a
// scenario, or between all agents if scenario is 0. For a control link, Source
// is the controller.
func (s *Store) Links(ctx context.Context, scenario int64) (events, controls []Link, err error) {
	const inside = ` WHERE ?1 = 0 OR (%s IN (SELECT agent_id FROM scenario_agents WHERE scenario_id = ?1)
		AND %s IN (SELECT agent_id FROM scenario_agents WHERE scenario_id = ?1)) ORDER BY 1, 2`
	events, err = query(ctx, s.read, scanLink, `SELECT source_id, receiver_id FROM links`+fmt.Sprintf(inside, "source_id", "receiver_id"), scenario)
	if err != nil {
		return nil, nil, err
	}
	controls, err = query(ctx, s.read, scanLink, `SELECT controller_id, target_id FROM control_links`+fmt.Sprintf(inside, "controller_id", "target_id"), scenario)
	return events, controls, err
}
