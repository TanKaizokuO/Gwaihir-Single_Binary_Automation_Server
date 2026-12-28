// Package store is the SQLite database. All SQL of the spike is here.
//
// Phase 0 code: throwaway.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE IF NOT EXISTS agents (
	id INTEGER PRIMARY KEY,
	guid TEXT NOT NULL UNIQUE,
	type TEXT NOT NULL,
	name TEXT NOT NULL,
	options TEXT NOT NULL,
	source TEXT NOT NULL,
	schedule TEXT NOT NULL DEFAULT 'never',
	keep_events_for INTEGER NOT NULL DEFAULT 0,
	disabled INTEGER NOT NULL DEFAULT 1,
	memory TEXT NOT NULL DEFAULT '{}',
	position INTEGER NOT NULL DEFAULT 0,
	next_run_at INTEGER
);
CREATE TABLE IF NOT EXISTS links (
	source_id INTEGER NOT NULL REFERENCES agents(id),
	receiver_id INTEGER NOT NULL REFERENCES agents(id),
	after_event INTEGER NOT NULL,
	PRIMARY KEY (source_id, receiver_id)
);
CREATE TABLE IF NOT EXISTS events (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	agent_id INTEGER NOT NULL REFERENCES agents(id),
	payload TEXT NOT NULL,
	hops INTEGER NOT NULL,
	created_at INTEGER NOT NULL,
	expires_at INTEGER
);
CREATE INDEX IF NOT EXISTS events_agent ON events(agent_id, id);
CREATE INDEX IF NOT EXISTS events_expiry ON events(expires_at) WHERE expires_at IS NOT NULL;
CREATE TABLE IF NOT EXISTS runs (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	agent_id INTEGER NOT NULL REFERENCES agents(id),
	trigger TEXT NOT NULL,
	state TEXT NOT NULL,
	attempt INTEGER NOT NULL DEFAULT 0,
	planned_at INTEGER NOT NULL,
	started_at INTEGER,
	finished_at INTEGER,
	events_made INTEGER NOT NULL DEFAULT 0,
	error TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS runs_waiting ON runs(agent_id, trigger) WHERE state = 'waiting';
CREATE INDEX IF NOT EXISTS runs_state ON runs(state, planned_at);
CREATE INDEX IF NOT EXISTS runs_agent ON runs(agent_id, id);
CREATE TABLE IF NOT EXISTS run_logs (
	run_id INTEGER NOT NULL REFERENCES runs(id),
	level TEXT NOT NULL,
	message TEXT NOT NULL
);
`

// The states of a run.
const (
	Waiting = "waiting"
	Running = "running"
	Done    = "done"
	Failed  = "failed"
)

// The triggers of a run.
const (
	Check   = "check"
	Receive = "receive"
)

// Store is the database: one writer connection and a few readers.
type Store struct {
	write, read *sql.DB
}

// Agent is one configured agent.
type Agent struct {
	ID       int64
	GUID     string
	Type     string
	Name     string
	Options  string // the original JSON text
	Source   string // the whole agent as it was imported
	Schedule string
	KeepFor  time.Duration
	Disabled bool
	Memory   string
	Position int64
	NextRun  time.Time // zero when not scheduled
}

// Event is a stored event.
type Event struct {
	ID        int64
	AgentID   int64
	Payload   string
	Hops      int
	CreatedAt time.Time
}

// Run is one row of the runs table.
type Run struct {
	ID      int64
	AgentID int64
	Trigger string
	Attempt int
	Planned time.Time
}

// Log is a line an agent logged during a run.
type Log struct{ Level, Message string }

// Open opens or creates the database in a data folder.
func Open(ctx context.Context, dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(filepath.Join(dir, "gwaihir-spike.db"))
	if err != nil {
		return nil, err
	}
	dsn := (&url.URL{Scheme: "file", Path: abs}).String() +
		"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)&_txlock=immediate"
	write, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	write.SetMaxOpenConns(1)
	read, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, errors.Join(err, write.Close())
	}
	read.SetMaxOpenConns(4)
	s := &Store{write, read}
	if _, err := write.ExecContext(ctx, schema); err != nil {
		return nil, errors.Join(err, s.Close())
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return errors.Join(s.read.Close(), s.write.Close()) }

func (s *Store) tx(ctx context.Context, f func(*sql.Tx) error) error {
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := f(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func nanos(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UnixNano()
}

func when(n sql.NullInt64) time.Time {
	if !n.Valid {
		return time.Time{}
	}
	return time.Unix(0, n.Int64)
}

const agentColumns = `id, guid, type, name, options, source, schedule, keep_events_for, disabled, memory, position, next_run_at`

type row interface{ Scan(...any) error }

func scanAgent(r row) (Agent, error) {
	var a Agent
	var keep int64
	var next sql.NullInt64
	err := r.Scan(&a.ID, &a.GUID, &a.Type, &a.Name, &a.Options, &a.Source, &a.Schedule, &keep, &a.Disabled, &a.Memory, &a.Position, &next)
	a.KeepFor, a.NextRun = time.Duration(keep)*time.Second, when(next)
	return a, err
}

func query[T any](ctx context.Context, db *sql.DB, scan func(row) (T, error), q string, args ...any) ([]T, error) {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// Agent returns one agent.
func (s *Store) Agent(ctx context.Context, id int64) (Agent, error) {
	return scanAgent(s.read.QueryRowContext(ctx, `SELECT `+agentColumns+` FROM agents WHERE id = ?`, id))
}

// Agents returns all agents.
func (s *Store) Agents(ctx context.Context) ([]Agent, error) {
	return query(ctx, s.read, scanAgent, `SELECT `+agentColumns+` FROM agents ORDER BY id`)
}

// Link connects two agents of an import, by their place in the list.
type Link struct{ Source, Receiver int }

// Import adds agents and links in one transaction. An agent whose guid is
// known is updated and keeps its id, events and memory.
func (s *Store) Import(ctx context.Context, agents []Agent, links []Link) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		ids := make([]int64, len(agents))
		for i, a := range agents {
			err := tx.QueryRowContext(ctx, `
				INSERT INTO agents (guid, type, name, options, source, schedule, keep_events_for, disabled, next_run_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT (guid) DO UPDATE SET type = excluded.type, name = excluded.name,
					options = excluded.options, source = excluded.source, schedule = excluded.schedule,
					keep_events_for = excluded.keep_events_for, disabled = excluded.disabled,
					next_run_at = excluded.next_run_at
				RETURNING id`,
				a.GUID, a.Type, a.Name, a.Options, a.Source, a.Schedule, int64(a.KeepFor/time.Second), a.Disabled, nanos(a.NextRun),
			).Scan(&ids[i])
			if err != nil {
				return fmt.Errorf("agent %q: %w", a.Name, err)
			}
		}
		for _, l := range links {
			// A new link only passes events made after it.
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO links (source_id, receiver_id, after_event)
				VALUES (?, ?, (SELECT COALESCE(MAX(id), 0) FROM events))
				ON CONFLICT DO NOTHING`, ids[l.Source], ids[l.Receiver]); err != nil {
				return err
			}
		}
		return nil
	})
}

// Schedule adds a waiting check for every due agent and moves it to its next
// time. next gives the time after now for a schedule. It returns the earliest
// next time of all scheduled agents.
func (s *Store) Schedule(ctx context.Context, now time.Time, next func(string, time.Time) time.Time) (skipped []int64, earliest time.Time, err error) {
	err = s.tx(ctx, func(tx *sql.Tx) error {
		type due struct {
			id       int64
			schedule string
			at       int64
			busy     bool
		}
		rows, err := tx.QueryContext(ctx, `
			SELECT id, schedule, next_run_at,
				EXISTS (SELECT 1 FROM runs WHERE runs.agent_id = agents.id AND trigger = 'check' AND state IN ('waiting', 'running'))
			FROM agents WHERE disabled = 0 AND next_run_at IS NOT NULL AND next_run_at <= ? ORDER BY next_run_at, id`, now.UnixNano())
		if err != nil {
			return err
		}
		var all []due
		for rows.Next() {
			var d due
			if err := rows.Scan(&d.id, &d.schedule, &d.at, &d.busy); err != nil {
				return errors.Join(err, rows.Close())
			}
			all = append(all, d)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		for _, d := range all {
			if d.busy {
				skipped = append(skipped, d.id)
			} else if _, err := tx.ExecContext(ctx,
				`INSERT INTO runs (agent_id, trigger, state, planned_at) VALUES (?, 'check', 'waiting', ?)`, d.id, d.at); err != nil {
				return err
			}
			// A schedule missed during downtime runs once: the next time
			// counts from now.
			if _, err := tx.ExecContext(ctx, `UPDATE agents SET next_run_at = ? WHERE id = ?`, nanos(next(d.schedule, now)), d.id); err != nil {
				return err
			}
		}
		var first sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT MIN(next_run_at) FROM agents WHERE disabled = 0`).Scan(&first); err != nil {
			return err
		}
		earliest = when(first)
		return nil
	})
	return skipped, earliest, err
}

// Ready returns the waiting runs that may start now, oldest first. An agent
// with a running run is left out.
func (s *Store) Ready(ctx context.Context, now time.Time) ([]Run, error) {
	return query(ctx, s.read, func(r row) (Run, error) {
		var run Run
		var planned int64
		err := r.Scan(&run.ID, &run.AgentID, &run.Trigger, &run.Attempt, &planned)
		run.Planned = time.Unix(0, planned)
		return run, err
	}, `
		SELECT r.id, r.agent_id, r.trigger, r.attempt, r.planned_at FROM runs r
		JOIN agents a ON a.id = r.agent_id
		WHERE r.state = 'waiting' AND r.planned_at <= ? AND a.disabled = 0
			AND NOT EXISTS (SELECT 1 FROM runs b WHERE b.agent_id = r.agent_id AND b.state = 'running')
		ORDER BY r.planned_at, r.id`, now.UnixNano())
}

// NextRetry is when the earliest run that waits for later may start.
func (s *Store) NextRetry(ctx context.Context, now time.Time) (time.Time, error) {
	var at sql.NullInt64
	err := s.read.QueryRowContext(ctx, `SELECT MIN(planned_at) FROM runs WHERE state = 'waiting' AND planned_at > ?`, now.UnixNano()).Scan(&at)
	return when(at), err
}

// Start marks a waiting run as running.
func (s *Store) Start(ctx context.Context, run int64, at time.Time) error {
	_, err := s.write.ExecContext(ctx, `UPDATE runs SET state = 'running', started_at = ? WHERE id = ? AND state = 'waiting'`, at.UnixNano(), run)
	return err
}

func scanEvent(r row) (Event, error) {
	var e Event
	var at int64
	err := r.Scan(&e.ID, &e.AgentID, &e.Payload, &e.Hops, &at)
	e.CreatedAt = time.Unix(0, at)
	return e, err
}

// Pending returns the events an agent has yet to receive, oldest first.
func (s *Store) Pending(ctx context.Context, agent int64, limit int) ([]Event, error) {
	return query(ctx, s.read, scanEvent, `
		SELECT e.id, e.agent_id, e.payload, e.hops, e.created_at FROM events e
		JOIN links l ON l.source_id = e.agent_id AND l.receiver_id = ?1
		JOIN agents a ON a.id = ?1
		WHERE e.id > a.position AND e.id > l.after_event
		ORDER BY e.id LIMIT ?2`, agent, limit)
}

// Latest returns an agent's own events, newest first.
func (s *Store) Latest(ctx context.Context, agent int64, limit int) ([]Event, error) {
	return query(ctx, s.read, scanEvent,
		`SELECT id, agent_id, payload, hops, created_at FROM events WHERE agent_id = ? ORDER BY id DESC LIMIT ?`, agent, limit)
}

// Result is everything a finished run saves.
type Result struct {
	Run      Run
	Finished time.Time
	Error    string
	Failed   bool
	Events   []string // payloads
	Hops     int
	Memory   *string
	Touch    []int64
	Position int64     // last event handled; 0 leaves it
	Retry    time.Time // when to try again; zero means never
	KeepFor  time.Duration
	Logs     []Log
}

// Finish saves a run in one transaction: events, memory and position together
// with the run, or for a failed run only its error. It then adds a waiting
// receive for every agent with something to receive, and returns how many
// events were saved.
func (s *Store) Finish(ctx context.Context, r Result) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		state := Done
		if r.Failed {
			state = Failed
			r.Events, r.Memory, r.Touch = nil, nil, nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE runs SET state = ?, finished_at = ?, error = ?, events_made = ? WHERE id = ?`,
			state, r.Finished.UnixNano(), r.Error, len(r.Events), r.Run.ID); err != nil {
			return err
		}
		for _, l := range r.Logs {
			if _, err := tx.ExecContext(ctx, `INSERT INTO run_logs (run_id, level, message) VALUES (?, ?, ?)`, r.Run.ID, l.Level, l.Message); err != nil {
				return err
			}
		}
		var expires any
		if r.KeepFor > 0 {
			expires = r.Finished.Add(r.KeepFor).UnixNano()
		}
		for _, payload := range r.Events {
			if _, err := tx.ExecContext(ctx, `INSERT INTO events (agent_id, payload, hops, created_at, expires_at) VALUES (?, ?, ?, ?, ?)`,
				r.Run.AgentID, payload, r.Hops, r.Finished.UnixNano(), expires); err != nil {
				return err
			}
		}
		for _, id := range r.Touch {
			if _, err := tx.ExecContext(ctx, `UPDATE events SET expires_at = ? WHERE id = ?`, expires, id); err != nil {
				return err
			}
		}
		if r.Memory != nil {
			if _, err := tx.ExecContext(ctx, `UPDATE agents SET memory = ? WHERE id = ?`, *r.Memory, r.Run.AgentID); err != nil {
				return err
			}
		}
		if !r.Retry.IsZero() {
			// The retry takes the place of a receive that started waiting
			// meanwhile, so later events stay behind this one.
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO runs (agent_id, trigger, state, attempt, planned_at) VALUES (?, ?, 'waiting', ?, ?)
				ON CONFLICT (agent_id, trigger) WHERE state = 'waiting'
				DO UPDATE SET attempt = excluded.attempt, planned_at = excluded.planned_at`,
				r.Run.AgentID, r.Run.Trigger, r.Run.Attempt+1, r.Retry.UnixNano()); err != nil {
				return err
			}
		} else if r.Position > 0 {
			if _, err := tx.ExecContext(ctx, `UPDATE agents SET position = ? WHERE id = ?`, r.Position, r.Run.AgentID); err != nil {
				return err
			}
		}
		return wake(ctx, tx, r.Finished)
	})
}

// wake adds a waiting receive for every enabled agent that has events to
// handle and no run for them yet.
func wake(ctx context.Context, tx *sql.Tx, now time.Time) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO runs (agent_id, trigger, state, planned_at)
		SELECT a.id, 'receive', 'waiting', ?1 FROM agents a
		WHERE a.disabled = 0
			AND EXISTS (SELECT 1 FROM links l JOIN events e ON e.agent_id = l.source_id
				WHERE l.receiver_id = a.id AND e.id > a.position AND e.id > l.after_event)
			AND NOT EXISTS (SELECT 1 FROM runs r WHERE r.agent_id = a.id AND r.trigger = 'receive' AND r.state IN ('waiting', 'running'))`,
		now.UnixNano())
	return err
}

// Recover fails the runs a stopped server left running. Their receives are
// started again.
func (s *Store) Recover(ctx context.Context, now time.Time) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`UPDATE runs SET state = 'failed', finished_at = ?, error = 'the server stopped during this run' WHERE state = 'running'`,
			now.UnixNano()); err != nil {
			return err
		}
		return wake(ctx, tx, now)
	})
}

// Expire deletes events past their time.
func (s *Store) Expire(ctx context.Context, now time.Time) error {
	_, err := s.write.ExecContext(ctx, `DELETE FROM events WHERE expires_at < ?`, now.UnixNano())
	return err
}

// Status is one line of the status page.
type Status struct {
	Agent   Agent
	State   string
	LastRun time.Time
	Error   string
	Events  int
}

// Statuses returns every agent with its last run.
func (s *Store) Statuses(ctx context.Context) ([]Status, error) {
	agents, err := s.Agents(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Status, len(agents))
	for i, a := range agents {
		out[i].Agent = a
		var at sql.NullInt64
		err := s.read.QueryRowContext(ctx, `SELECT state, COALESCE(finished_at, started_at), error FROM runs
			WHERE agent_id = ? AND state != 'waiting' ORDER BY id DESC LIMIT 1`, a.ID).Scan(&out[i].State, &at, &out[i].Error)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		out[i].LastRun = when(at)
		if err := s.read.QueryRowContext(ctx, `SELECT COUNT(*) FROM events WHERE agent_id = ?`, a.ID).Scan(&out[i].Events); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Counts returns how many runs are in each state.
func (s *Store) Counts(ctx context.Context) (map[string]int, error) {
	type count struct {
		state string
		n     int
	}
	rows, err := query(ctx, s.read, func(r row) (count, error) {
		var c count
		return c, r.Scan(&c.state, &c.n)
	}, `SELECT state, COUNT(*) FROM runs GROUP BY state`)
	out := map[string]int{}
	for _, c := range rows {
		out[c.state] = c.n
	}
	return out, err
}
