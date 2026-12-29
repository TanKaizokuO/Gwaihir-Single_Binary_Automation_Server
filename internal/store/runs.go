package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"
	"unicode/utf8"
)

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
	Web     = "web"
)

const maxText = 64 << 10 // of one log line or error

// Match says how much one extractor found.
type Match struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// Run is one row of the run list.
type Run struct {
	ID         int64
	AgentID    int64
	AgentName  string
	AgentType  string // as in scenario files
	Trigger    string
	State      string
	Manual     bool // asked for by a person
	Attempt    int  // 0 is the first
	RetryOf    int64
	Planned    time.Time
	Started    time.Time
	Finished   time.Time
	Error      string // may be set on a done run that logged an error
	Status     int    // HTTP status, 0 when nothing was fetched
	Matches    []Match
	EventsMade int
	EventIDs   []int64   // the events it received
	Skipped    int       // scheduled checks that came due meanwhile
	RetryAt    time.Time // when a failed run will be tried again by itself
}

// Took is how long the run took.
func (r Run) Took() time.Duration {
	if r.Started.IsZero() || r.Finished.IsZero() {
		return 0
	}
	return r.Finished.Sub(r.Started)
}

// Few runs wait at a time, so the index of those finds the retry of a run. By
// its own choice SQLite would read every run of the agent, for each row.
const runColumns = `r.id, r.agent_id, a.name, a.type, r.trigger, r.state, r.manual, r.attempt, r.retry_of, r.planned_at, r.started_at,
	r.finished_at, r.error, r.http_status, r.matches, r.events_made, r.event_ids, r.skipped,
	(SELECT w.planned_at FROM runs w INDEXED BY runs_queue WHERE w.agent_id = r.agent_id AND w.state = 'waiting' AND w.retry_of = r.id LIMIT 1)`

func scanRun(r row) (Run, error) {
	var x Run
	var retry, planned, started, finished, again sql.NullInt64
	var matches, events string
	if err := r.Scan(&x.ID, &x.AgentID, &x.AgentName, &x.AgentType, &x.Trigger, &x.State, &x.Manual, &x.Attempt, &retry, &planned, &started,
		&finished, &x.Error, &x.Status, &matches, &x.EventsMade, &events, &x.Skipped, &again); err != nil {
		return x, err
	}
	x.RetryOf, x.Planned, x.Started, x.Finished = retry.Int64, when(planned), when(started), when(finished)
	x.RetryAt = when(again)
	return x, errors.Join(json.Unmarshal([]byte(matches), &x.Matches), json.Unmarshal([]byte(events), &x.EventIDs))
}

func runByID(ctx context.Context, db querier, id int64) (Run, error) {
	return one(ctx, db, scanRun, `SELECT `+runColumns+` FROM runs r JOIN agents a ON a.id = r.agent_id WHERE r.id = ?`, id)
}

// Run returns one run.
func (s *Store) Run(ctx context.Context, id int64) (Run, error) { return runByID(ctx, s.read, id) }

// RunFilter picks a page of runs.
type RunFilter struct {
	Agent int64  // 0 is all
	State string // "" is all
	Page
}

// Runs lists runs, newest first.
func (s *Store) Runs(ctx context.Context, f RunFilter) (Paged[Run], error) {
	where, args := "1 = 1", []any{}
	if f.Agent != 0 {
		where, args = where+" AND r.agent_id = ?", append(args, f.Agent)
	}
	if f.State != "" {
		where, args = where+" AND r.state = ?", append(args, f.State)
	}
	return paged(ctx, s.read, scanRun, func(r Run) int64 { return r.ID }, f.Page,
		`SELECT `+runColumns+` FROM runs r CROSS JOIN agents a ON a.id = r.agent_id WHERE `+where, "r.id", args)
}

// RunSlot sums up the finished runs that started in one stretch of time.
type RunSlot struct {
	Slot                  int // 0 is the first after the start
	Runs, Failed, Created int
}

// RunHistory divides the time since from into slots of this width and returns
// those in which the agent has finished runs, oldest first.
func (s *Store) RunHistory(ctx context.Context, agent int64, from time.Time, width time.Duration) ([]RunSlot, error) {
	return query(ctx, s.read, func(r row) (x RunSlot, err error) {
		err = r.Scan(&x.Slot, &x.Runs, &x.Failed, &x.Created)
		return x, err
	}, historySQL, agent, from.UnixNano(), int64(width))
}

// A run gets its id when it is queued, a moment before it starts. So the ids of
// the first runs that finished after the start of the history bound the search,
// and the older runs of the agent are not read.
const historySQL = `SELECT (started_at - ?2) / ?3, COUNT(*), SUM(state = 'failed'), SUM(events_made) FROM runs
	WHERE agent_id = ?1 AND id >= (SELECT MIN(id) FROM (SELECT id FROM runs WHERE finished_at >= ?2 ORDER BY finished_at LIMIT 100))
		AND started_at >= ?2 AND finished_at IS NOT NULL
	GROUP BY 1 ORDER BY 1`

// RunHistories is RunHistory for all agents at once.
func (s *Store) RunHistories(ctx context.Context, from time.Time, width time.Duration) (map[int64][]RunSlot, error) {
	out := map[int64][]RunSlot{}
	_, err := query(ctx, s.read, func(r row) (agent int64, err error) {
		var x RunSlot
		if err = r.Scan(&agent, &x.Slot, &x.Runs, &x.Failed, &x.Created); err == nil {
			out[agent] = append(out[agent], x)
		}
		return agent, err
	}, historiesSQL, from.UnixNano(), int64(width))
	return out, err
}

// A run finishes after it starts, so the index of the finished runs holds all
// that started in this time.
const historiesSQL = `SELECT agent_id, (started_at - ?1) / ?2, COUNT(*), SUM(state = 'failed'), SUM(events_made)
	FROM runs INDEXED BY runs_finished WHERE finished_at >= ?1 AND started_at >= ?1 GROUP BY 1, 2 ORDER BY 1, 2`

// RunsOfEvent returns the runs that received an event, oldest first.
func (s *Store) RunsOfEvent(ctx context.Context, event int64) ([]Run, error) {
	receivers, err := query(ctx, s.read, scanInt, `SELECT receiver_id FROM links WHERE source_id = (SELECT agent_id FROM events WHERE id = ?)`, event)
	if err != nil {
		return nil, err
	}
	var out []Run
	for _, agent := range receivers {
		// A run takes neighbouring events, so the first few after it are enough.
		list, err := query(ctx, s.read, scanRun, `SELECT `+runColumns+` FROM runs r JOIN agents a ON a.id = r.agent_id
			WHERE r.agent_id = ? AND r.last_event >= ? AND r.last_event IS NOT NULL ORDER BY r.last_event, r.id LIMIT 20`, agent, event)
		if err != nil {
			return nil, err
		}
		for _, r := range list {
			if r.State != Waiting && slices.Contains(r.EventIDs, event) {
				out = append(out, r)
			}
		}
	}
	slices.SortFunc(out, func(a, b Run) int { return cmp.Compare(a.ID, b.ID) })
	return out, nil
}

// Log is a line of a run's log.
type Log struct {
	At      time.Time
	Level   string
	Message string
}

// RunDetail is one run with its log, the events it got and those it made.
type RunDetail struct {
	Run
	Logs     []Log
	Received []Event
	Made     []Event
}

// RunDetail returns one run with its log. At most 100 events are listed each way.
func (s *Store) RunDetail(ctx context.Context, id int64) (RunDetail, error) {
	var d RunDetail
	var err error
	if d.Run, err = s.Run(ctx, id); err != nil {
		return d, err
	}
	if d.Logs, err = query(ctx, s.read, func(r row) (l Log, err error) {
		var at sql.NullInt64
		err = r.Scan(&at, &l.Level, &l.Message)
		l.At = when(at)
		return l, err
	}, `SELECT at, level, message FROM run_logs WHERE run_id = ? ORDER BY id`, id); err != nil {
		return d, err
	}
	if d.Received, err = s.EventsByID(ctx, d.EventIDs[:min(len(d.EventIDs), 100)]); err != nil {
		return d, err
	}
	d.Made, err = query(ctx, s.read, scanEvent, `SELECT `+eventColumns+eventFrom+` WHERE e.run_id = ? ORDER BY e.id LIMIT 100`, id)
	return d, err
}

// Upcoming is a planned check.
type Upcoming struct {
	Agent Ref
	At    time.Time
}

// Upcoming returns the next planned checks, soonest first.
func (s *Store) Upcoming(ctx context.Context, limit int) ([]Upcoming, error) {
	return query(ctx, s.read, func(r row) (u Upcoming, err error) {
		var at sql.NullInt64
		err = r.Scan(&u.Agent.ID, &u.Agent.Name, &u.Agent.Type, &at)
		u.At = when(at)
		return u, err
	}, `SELECT id, name, type, next_run_at FROM agents WHERE disabled = 0 AND placeholder = 0 AND next_run_at IS NOT NULL
		ORDER BY next_run_at LIMIT ?`, page(limit))
}

// CountRuns returns how many runs are in each state.
func (s *Store) CountRuns(ctx context.Context) (map[string]int, error) {
	return counts[string](ctx, s.read, `SELECT state, COUNT(*) FROM runs GROUP BY state`)
}

// Schedule adds a waiting check for every due agent and moves it to its next
// time. next gives the time after now for a schedule, zero for none. A check
// that is still waiting or running is not added twice; the first skip is noted
// in its log. It returns the skipped agents and the earliest next time.
func (s *Store) Schedule(ctx context.Context, now time.Time, next func(string, time.Time) time.Time) (skipped []int64, earliest time.Time, err error) {
	err = s.tx(ctx, func(tx *sql.Tx) error {
		type item struct {
			id       int64
			schedule string
			at       sql.NullInt64
			active   sql.NullInt64
		}
		scan := func(r row) (d item, err error) {
			err = r.Scan(&d.id, &d.schedule, &d.at, &d.active)
			return d, err
		}
		// New, changed and just enabled agents have no time yet.
		fresh, err := query(ctx, tx, scan, `SELECT id, schedule, NULL, NULL FROM agents
			WHERE disabled = 0 AND placeholder = 0 AND next_run_at IS NULL AND schedule != 'never'`)
		if err != nil {
			return err
		}
		due, err := query(ctx, tx, scan, `
			SELECT id, schedule, next_run_at, (SELECT MIN(r.id) FROM runs r
				WHERE r.agent_id = agents.id AND r.trigger = 'check' AND r.state IN ('waiting', 'running'))
			FROM agents WHERE disabled = 0 AND placeholder = 0 AND next_run_at <= ? ORDER BY next_run_at, id`, now.UnixNano())
		if err != nil {
			return err
		}
		for _, d := range due {
			if d.active.Valid {
				skipped = append(skipped, d.id)
				if _, err := tx.ExecContext(ctx, `INSERT INTO run_logs (run_id, at, level, message)
					SELECT id, ?, 'warn', 'A scheduled check came due before this run had finished. It was skipped.'
					FROM runs WHERE id = ? AND skipped = 0`, now.UnixNano(), d.active.Int64); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `UPDATE runs SET skipped = skipped + 1 WHERE id = ?`, d.active.Int64); err != nil {
					return err
				}
			} else if _, err := tx.ExecContext(ctx,
				`INSERT INTO runs (agent_id, trigger, state, planned_at) VALUES (?, 'check', 'waiting', ?)`, d.id, d.at.Int64); err != nil {
				return err
			}
		}
		// Counting from now makes a schedule missed during downtime run once.
		for _, d := range append(fresh, due...) {
			if _, err := tx.ExecContext(ctx, `UPDATE agents SET next_run_at = ? WHERE id = ?`, nanos(next(d.schedule, now)), d.id); err != nil {
				return err
			}
		}
		var first sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT MIN(next_run_at) FROM agents
			WHERE disabled = 0 AND placeholder = 0 AND next_run_at IS NOT NULL`).Scan(&first); err != nil {
			return err
		}
		earliest = when(first)
		return nil
	})
	return skipped, earliest, err
}

// LastFinished is when the latest run ended, zero if there is none.
func (s *Store) LastFinished(ctx context.Context) (time.Time, error) {
	var at sql.NullInt64
	err := s.read.QueryRowContext(ctx, `SELECT MAX(finished_at) FROM runs WHERE finished_at IS NOT NULL`).Scan(&at)
	return when(at), err
}

// ClockWentBack puts right what was planned by a clock that has been set back:
// every next run time is worked out again, and what waits comes as much earlier
// as the clock did. Ends of runs that now lie ahead become now, so that this is
// done once.
func (s *Store) ClockWentBack(ctx context.Context, from, to time.Time) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE agents SET next_run_at = NULL`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE runs SET planned_at = CASE WHEN retry_of IS NULL THEN MIN(planned_at - ?1, ?2) ELSE planned_at - ?1 END
			WHERE state = 'waiting'`, int64(from.Sub(to)), to.UnixNano()); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE runs SET finished_at = ?1 WHERE finished_at > ?1`, to.UnixNano())
		return err
	})
}

// ResetSchedules forgets every next run time, for a new time zone. The next
// Schedule works them out again.
func (s *Store) ResetSchedules(ctx context.Context) error {
	_, err := s.write.ExecContext(ctx, `UPDATE agents SET next_run_at = NULL`)
	return err
}

// ReadyRun is a waiting run that may start.
type ReadyRun struct {
	ID, AgentID int64
	Trigger     string
	Planned     time.Time
}

// Ready returns waiting runs that may start now, oldest first. Agents that
// have a running run are left out.
func (s *Store) Ready(ctx context.Context, now time.Time, limit int) ([]ReadyRun, error) {
	return query(ctx, s.read, func(r row) (ReadyRun, error) {
		var x ReadyRun
		var planned sql.NullInt64
		err := r.Scan(&x.ID, &x.AgentID, &x.Trigger, &planned)
		x.Planned = when(planned)
		return x, err
	}, `
		SELECT r.id, r.agent_id, r.trigger, r.planned_at FROM runs r
		JOIN agents a ON a.id = r.agent_id
		WHERE r.state = 'waiting' AND r.planned_at <= ? AND a.disabled = 0 AND a.placeholder = 0
			AND NOT EXISTS (SELECT 1 FROM runs b WHERE b.agent_id = r.agent_id AND b.state = 'running')
		ORDER BY r.planned_at, r.id LIMIT ?`, now.UnixNano(), limit)
}

// NextPlanned is when the earliest run that waits for later may start.
func (s *Store) NextPlanned(ctx context.Context, now time.Time) (time.Time, error) {
	var at sql.NullInt64
	err := s.read.QueryRowContext(ctx, `SELECT MIN(planned_at) FROM runs WHERE state = 'waiting' AND planned_at > ?`, now.UnixNano()).Scan(&at)
	return when(at), err
}

// Job is a started run with what it needs.
type Job struct {
	Run    Run
	Agent  Agent
	Events []Event // for a receive, oldest first
}

// Begin marks a waiting run as running and, for a receive, picks its events:
// those of the failed run if it is a retry, else the next ones in line. batch
// says how many events an agent takes at once. ErrNotFound means there is
// nothing to run any more.
func (s *Store) Begin(ctx context.Context, id int64, at time.Time, batch func(Agent) int) (Job, error) {
	var j Job
	nothing := false
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var err error
		if j.Run, err = runByID(ctx, tx, id); err != nil {
			return err
		}
		if j.Agent, err = agentByID(ctx, tx, j.Run.AgentID); err != nil {
			return err
		}
		if j.Run.State != Waiting || j.Agent.Disabled || j.Agent.Placeholder {
			return ErrNotFound
		}
		if j.Run.Trigger == Receive {
			if wanted := j.Run.EventIDs; len(wanted) > 0 {
				if j.Events, err = eventsByID(ctx, tx, wanted); err != nil {
					return err
				}
				if len(j.Events) == 0 { // all of them expired
					if err := moveOn(ctx, tx, j.Agent.ID, wanted[len(wanted)-1]); err != nil {
						return err
					}
				}
			} else if j.Events, err = pending(ctx, tx, j.Agent, max(batch(j.Agent), 1)); err != nil {
				return err
			}
			if len(j.Events) == 0 {
				nothing = true
				if _, err := tx.ExecContext(ctx, `DELETE FROM runs WHERE id = ?`, id); err != nil {
					return err
				}
				return wakeOne(ctx, tx, at, j.Agent.ID)
			}
			j.Run.EventIDs = make([]int64, len(j.Events))
			for i, e := range j.Events {
				j.Run.EventIDs[i] = e.ID
			}
		}
		j.Run.State, j.Run.Started = Running, at
		_, err = tx.ExecContext(ctx, `UPDATE runs SET state = 'running', started_at = ?, event_ids = ?, last_event = ? WHERE id = ?`,
			at.UnixNano(), ids(j.Run.EventIDs), last(j.Run.EventIDs), id)
		return err
	})
	if err == nil && nothing {
		err = ErrNotFound
	}
	return j, err
}

func last(list []int64) any {
	if len(list) == 0 {
		return nil
	}
	return list[len(list)-1]
}

// moveOn marks events up to this one as handled.
func moveOn(ctx context.Context, tx *sql.Tx, agent, event int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE agents SET position = MAX(position, ?) WHERE id = ?`, event, agent)
	return err
}

// planRetry queues the same events again. The retry takes the place of a
// receive that started waiting meanwhile, so later events stay behind these.
func planRetry(ctx context.Context, tx *sql.Tx, r Run, of int64, attempt int, at time.Time) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO runs (agent_id, trigger, state, attempt, retry_of, planned_at, event_ids) VALUES (?, 'receive', 'waiting', ?, ?, ?, ?)
		ON CONFLICT (agent_id, trigger) WHERE state = 'waiting' AND manual = 0
		DO UPDATE SET attempt = excluded.attempt, retry_of = excluded.retry_of, planned_at = excluded.planned_at, event_ids = excluded.event_ids`,
		r.AgentID, attempt, of, at.UnixNano(), ids(r.EventIDs))
	return err
}

// NewEvent is an event to save.
type NewEvent struct {
	Payload string // JSON
	Parent  int64  // 0 when nothing led to it
	Hops    int
}

// Result is everything a finished run saves.
type Result struct {
	Run      Run // with ID 0 the run is added first, for web requests
	Finished time.Time
	Error    string
	Failed   bool
	// Interrupted runs were cut off by a shutdown. That is not the agent's fault.
	Interrupted bool
	Status      int
	Matches     []Match
	Events      []NewEvent
	Memory      *string // nil leaves it
	Touch       []int64
	Logs        []Log
	// Position is the last event handled; 0 leaves it. It does not move while
	// a retry is planned.
	Position int64
	// Retry is when to try the same events again; zero is never.
	Retry        time.Time
	RetryAttempt int
	// NextCheck is the earliest next scheduled check, when a server asked us
	// to wait; zero leaves the schedule.
	NextCheck time.Time
}

func clip(s string) string {
	if len(s) <= maxText {
		return s
	}
	n := maxText
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

// Finish saves a run in one transaction: events, memory and position together
// with the run, or for a failed run only its error. It then adds a waiting
// receive for every agent that has something to receive. It returns the run's
// id and those of its events. ErrNotFound means the agent was deleted.
func (s *Store) Finish(ctx context.Context, r Result) (run int64, made []int64, err error) {
	if r.Failed {
		r.Events, r.Memory, r.Touch = nil, nil, nil
	}
	r.Error = clip(r.Error)
	err = s.tx(ctx, func(tx *sql.Tx) error {
		run, made = r.Run.ID, nil
		agent, now := r.Run.AgentID, r.Finished.UnixNano()
		state := Done
		if r.Failed {
			state = Failed
		}
		keep, err := one(ctx, tx, scanInt, `SELECT keep_events_for FROM agents WHERE id = ?`, agent)
		if err != nil {
			return err
		}
		matches := "[]"
		if len(r.Matches) > 0 {
			b, err := json.Marshal(r.Matches)
			if err != nil {
				return err
			}
			matches = string(b)
		}
		if run == 0 {
			run, err = one(ctx, tx, scanInt, `INSERT INTO runs (agent_id, trigger, state, planned_at, started_at)
				VALUES (?1, ?2, 'done', ?3, ?3) RETURNING id`, agent, r.Run.Trigger, r.Run.Started.UnixNano())
			if err != nil {
				return err
			}
		}
		if err := must(tx.ExecContext(ctx, `UPDATE runs SET state = ?, finished_at = ?, error = ?, http_status = ?, matches = ?, events_made = ?
			WHERE id = ?`, state, now, r.Error, r.Status, matches, len(r.Events), run)); err != nil {
			return err
		}
		for _, l := range r.Logs {
			if _, err := tx.ExecContext(ctx, `INSERT INTO run_logs (run_id, at, level, message) VALUES (?, ?, ?, ?)`,
				run, l.At.UnixNano(), l.Level, clip(l.Message)); err != nil {
				return err
			}
		}
		var expires any
		if keep > 0 {
			expires = now + keep*int64(time.Second)
		}
		for _, e := range r.Events {
			id, err := addEvent(ctx, tx, agent, e, run, now, expires)
			if err != nil {
				return err
			}
			made = append(made, id)
		}
		if len(r.Touch) > 0 {
			if _, err := tx.ExecContext(ctx, `UPDATE events SET expires_at = ? WHERE agent_id = ? AND id IN (SELECT value FROM json_each(?))`,
				expires, agent, ids(r.Touch)); err != nil {
				return err
			}
		}
		if r.Memory != nil {
			memory, err := object("memory", *r.Memory)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE agents SET memory = ? WHERE id = ?`, memory, agent); err != nil {
				return err
			}
		}
		if !r.Retry.IsZero() {
			err = planRetry(ctx, tx, r.Run, run, r.RetryAttempt, r.Retry)
		} else if r.Position > 0 {
			err = moveOn(ctx, tx, agent, r.Position)
		}
		if err != nil {
			return err
		}
		if !r.NextCheck.IsZero() {
			if _, err := tx.ExecContext(ctx, `UPDATE agents SET next_run_at = MAX(next_run_at, ?) WHERE id = ? AND next_run_at IS NOT NULL`, r.NextCheck.UnixNano(), agent); err != nil {
				return err
			}
		}
		if err := noteRun(ctx, tx, run, r); err != nil {
			return err
		}
		if len(made) > 0 {
			return wake(ctx, tx, r.Finished, agent)
		}
		return wakeOne(ctx, tx, r.Finished, agent)
	})
	return run, made, err
}

// noteRun keeps the summary of the runs on the agent.
func noteRun(ctx context.Context, tx *sql.Tx, run int64, r Result) error {
	now := r.Finished.UnixNano()
	if r.Interrupted {
		_, err := tx.ExecContext(ctx, `UPDATE agents SET last_run_id = ?, last_run_at = ? WHERE id = ?`, run, now, r.Run.AgentID)
		return err
	}
	empty := "0"
	switch {
	case r.Failed || len(r.Matches) == 0:
		empty = "empty_runs" // says nothing about the selectors
	case !found(r.Matches):
		empty = "empty_runs + 1"
	}
	_, err := tx.ExecContext(ctx, `
		UPDATE agents SET last_run_id = ?2, last_run_at = ?3, last_error = ?4,
			failing_since = CASE WHEN ?4 != '' THEN COALESCE(failing_since, ?3) END,
			last_event_at = CASE WHEN ?5 THEN ?3 ELSE last_event_at END,
			last_receive_at = CASE WHEN ?6 THEN ?3 ELSE last_receive_at END,
			empty_runs = `+empty+`
		WHERE id = ?1`, r.Run.AgentID, run, now, r.Error,
		len(r.Events)+len(r.Touch) > 0, r.Run.Trigger == Receive && !r.Failed)
	return err
}

func found(list []Match) bool {
	for _, m := range list {
		if m.Count > 0 {
			return true
		}
	}
	return false
}

const wakeSQL = `
	INSERT INTO runs (agent_id, trigger, state, planned_at)
	SELECT a.id, 'receive', 'waiting', ?1 FROM agents a
	WHERE a.disabled = 0 AND a.placeholder = 0
		AND EXISTS (SELECT 1 FROM links l CROSS JOIN events e
			WHERE l.receiver_id = a.id AND e.agent_id = l.source_id AND e.id > MAX(a.position, l.after_event))
		AND NOT EXISTS (SELECT 1 FROM runs r WHERE r.agent_id = a.id AND r.trigger = 'receive'
			AND (r.state = 'running' OR r.state = 'waiting' AND r.manual = 0))`

// wakeAll adds a waiting receive for every enabled agent that has events to
// handle and no run for them yet.
func wakeAll(ctx context.Context, tx *sql.Tx, now time.Time) error {
	_, err := tx.ExecContext(ctx, wakeSQL, now.UnixNano())
	return err
}

// wake does the same for one agent and its receivers.
func wake(ctx context.Context, tx *sql.Tx, now time.Time, agent int64) error {
	_, err := tx.ExecContext(ctx, wakeSQL+` AND a.id IN (SELECT ?2 UNION SELECT receiver_id FROM links WHERE source_id = ?2)`, now.UnixNano(), agent)
	return err
}

func wakeOne(ctx context.Context, tx *sql.Tx, now time.Time, agent int64) error {
	_, err := tx.ExecContext(ctx, wakeSQL+` AND a.id = ?2`, now.UnixNano(), agent)
	return err
}

// Recover fails the runs that a stopped server left running and returns how
// many there were. A receive is tried again after the delay for its attempt;
// when there is none left, the agent moves on.
func (s *Store) Recover(ctx context.Context, now time.Time, delays []time.Duration) (int, error) {
	n := 0
	err := s.tx(ctx, func(tx *sql.Tx) error {
		left, err := query(ctx, tx, scanRun, `SELECT `+runColumns+` FROM runs r JOIN agents a ON a.id = r.agent_id WHERE r.state = 'running'`)
		if err != nil {
			return err
		}
		n = len(left)
		for _, r := range left {
			if _, err := tx.ExecContext(ctx, `UPDATE runs SET state = 'failed', finished_at = ?, error = 'The server stopped during this run.' WHERE id = ?`,
				now.UnixNano(), r.ID); err != nil {
				return err
			}
			if r.Trigger != Receive || r.Manual || len(r.EventIDs) == 0 {
				continue
			}
			if r.Attempt < len(delays) {
				err = planRetry(ctx, tx, r, r.ID, r.Attempt+1, now.Add(delays[r.Attempt]))
			} else {
				err = moveOn(ctx, tx, r.AgentID, r.EventIDs[len(r.EventIDs)-1])
			}
			if err != nil {
				return err
			}
		}
		return wakeAll(ctx, tx, now)
	})
	return n, err
}

// CheckNow adds a check that may start at once and returns its run. If one is
// waiting or running already, it returns that one with ErrExists.
func (s *Store) CheckNow(ctx context.Context, agent int64, now time.Time) (run int64, err error) {
	err = s.tx(ctx, func(tx *sql.Tx) error {
		run, err = one(ctx, tx, scanInt, `SELECT id FROM runs WHERE agent_id = ? AND trigger = 'check' AND state IN ('waiting', 'running') LIMIT 1`, agent)
		if err == nil {
			return ErrExists
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		run, err = one(ctx, tx, scanInt, `INSERT INTO runs (agent_id, trigger, state, manual, planned_at) VALUES (?, 'check', 'waiting', 1, ?) RETURNING id`,
			agent, now.UnixNano())
		return err
	})
	return run, err
}

// RetryNow tries a failed receive again with the same events and returns the
// new run. If an automatic retry of it is waiting, that one starts at once.
func (s *Store) RetryNow(ctx context.Context, failed int64, now time.Time) (run int64, err error) {
	err = s.tx(ctx, func(tx *sql.Tx) error {
		r, err := runByID(ctx, tx, failed)
		if err != nil {
			return err
		}
		run, err = one(ctx, tx, scanInt, `UPDATE runs SET planned_at = MIN(planned_at, ?)
			WHERE agent_id = ? AND trigger = 'receive' AND state = 'waiting' AND event_ids = ? RETURNING id`, now.UnixNano(), r.AgentID, ids(r.EventIDs))
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		run, err = one(ctx, tx, scanInt, `INSERT INTO runs (agent_id, trigger, state, manual, retry_of, planned_at, event_ids)
			VALUES (?, 'receive', 'waiting', 1, ?, ?, ?) RETURNING id`, r.AgentID, failed, now.UnixNano(), ids(r.EventIDs))
		return err
	})
	return run, err
}

// Expire deletes events past their time, sessions that ended, and runs that
// finished before a time. An agent's last run always stays. It works in small
// steps so that other writers get their turn.
func (s *Store) Expire(ctx context.Context, now, runsBefore time.Time) error {
	const step = 1000
	for _, d := range []struct {
		sql string
		at  time.Time
	}{
		{`DELETE FROM events WHERE id IN (SELECT id FROM events WHERE expires_at IS NOT NULL AND expires_at < ?1 LIMIT ?2)`, now},
		{`DELETE FROM runs WHERE id IN (SELECT r.id FROM runs r JOIN agents a ON a.id = r.agent_id
			WHERE r.finished_at IS NOT NULL AND r.finished_at < ?1 AND a.last_run_id IS NOT r.id LIMIT ?2)`, runsBefore},
		{`DELETE FROM sessions WHERE token_hash IN (SELECT token_hash FROM sessions WHERE expires_at < ?1 LIMIT ?2)`, now},
	} {
		for {
			res, err := s.write.ExecContext(ctx, d.sql, d.at.UnixNano(), step)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n < step {
				break
			}
		}
	}
	return nil
}
