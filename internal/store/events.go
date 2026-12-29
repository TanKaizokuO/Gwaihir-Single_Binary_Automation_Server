package store

import (
	"cmp"
	"context"
	"database/sql"
	"slices"
	"time"
)

// Event is a stored event.
type Event struct {
	ID        int64
	AgentID   int64
	AgentName string
	AgentType string
	Payload   string // JSON
	Parent    int64  // the event that led to it, 0 if none; it may be gone
	RunID     int64  // the run that made it; it may be gone
	Hops      int    // 1 for the first of a trail
	CreatedAt time.Time
	ExpiresAt time.Time // zero is never
}

const (
	eventColumns = `e.id, e.agent_id, a.name, a.type, e.payload, e.parent_id, e.run_id, e.hops, e.created_at, e.expires_at`
	eventFrom    = ` FROM events e JOIN agents a ON a.id = e.agent_id`
	trailLimit   = 200
)

func scanEvent(r row) (Event, error) {
	var e Event
	var parent, run, created, expires sql.NullInt64
	err := r.Scan(&e.ID, &e.AgentID, &e.AgentName, &e.AgentType, &e.Payload, &parent, &run, &e.Hops, &created, &expires)
	e.Parent, e.RunID, e.CreatedAt, e.ExpiresAt = parent.Int64, run.Int64, when(created), when(expires)
	return e, err
}

func addEvent(ctx context.Context, tx *sql.Tx, agent int64, e NewEvent, run, now int64, expires any) (int64, error) {
	return one(ctx, tx, scanInt, `INSERT INTO events (agent_id, payload, parent_id, run_id, hops, created_at, expires_at)
		VALUES (?, ?, NULLIF(?, 0), NULLIF(?, 0), ?, ?, ?) RETURNING id`, agent, e.Payload, e.Parent, run, max(e.Hops, 1), now, expires)
}

// pending returns the events an agent has yet to receive, oldest first.
func pending(ctx context.Context, db querier, a Agent, limit int) ([]Event, error) {
	// The cross join makes SQLite start from the few links.
	return query(ctx, db, scanEvent, `SELECT `+eventColumns+`
		FROM links l CROSS JOIN events e JOIN agents a ON a.id = e.agent_id
		WHERE l.receiver_id = ?1 AND e.agent_id = l.source_id AND e.id > MAX(?2, l.after_event)
		ORDER BY e.id LIMIT ?3`, a.ID, a.Position, limit)
}

// Pending returns the events an agent has yet to receive, oldest first.
func (s *Store) Pending(ctx context.Context, agent int64, limit int) ([]Event, error) {
	a, err := s.Agent(ctx, agent)
	if err != nil {
		return nil, err
	}
	return pending(ctx, s.read, a, limit)
}

// Made returns an agent's own events, newest first.
func (s *Store) Made(ctx context.Context, agent int64, limit int) ([]Event, error) {
	return query(ctx, s.read, scanEvent, `SELECT `+eventColumns+eventFrom+` WHERE e.agent_id = ? ORDER BY e.id DESC LIMIT ?`, agent, max(limit, 0))
}

// Received returns the newest events that reached an agent through its links,
// newest first.
func (s *Store) Received(ctx context.Context, agent int64, limit int) ([]Event, error) {
	limit = max(limit, 0)
	type link struct{ source, after int64 }
	links, err := query(ctx, s.read, func(r row) (l link, err error) {
		err = r.Scan(&l.source, &l.after)
		return l, err
	}, `SELECT source_id, after_event FROM links WHERE receiver_id = ?`, agent)
	if err != nil {
		return nil, err
	}
	// One short query for each source is far cheaper than sorting all events.
	var all []Event
	for _, l := range links {
		list, err := query(ctx, s.read, scanEvent, `SELECT `+eventColumns+eventFrom+` WHERE e.agent_id = ? AND e.id > ? ORDER BY e.id DESC LIMIT ?`,
			l.source, l.after, limit)
		if err != nil {
			return nil, err
		}
		all = append(all, list...)
	}
	slices.SortFunc(all, func(a, b Event) int { return cmp.Compare(b.ID, a.ID) })
	return all[:min(len(all), limit)], nil
}

func eventsByID(ctx context.Context, db querier, list []int64) ([]Event, error) {
	if len(list) == 0 {
		return nil, nil
	}
	return query(ctx, db, scanEvent, `SELECT `+eventColumns+eventFrom+` WHERE e.id IN (SELECT value FROM json_each(?)) ORDER BY e.id`, ids(list))
}

// EventsByID returns the events with these ids that still exist, in id order.
func (s *Store) EventsByID(ctx context.Context, list []int64) ([]Event, error) {
	return eventsByID(ctx, s.read, list)
}

// Event returns one event.
func (s *Store) Event(ctx context.Context, id int64) (Event, error) {
	return one(ctx, s.read, scanEvent, `SELECT `+eventColumns+eventFrom+` WHERE e.id = ?`, id)
}

// EventFilter picks a page of events.
type EventFilter struct {
	Agent    int64 // 0 is all
	Scenario int64 // 0 is all
	Page
}

// Events lists events, newest first.
func (s *Store) Events(ctx context.Context, f EventFilter) (Paged[Event], error) {
	where, args := "1 = 1", []any{}
	if f.Agent != 0 {
		where, args = where+" AND e.agent_id = ?", append(args, f.Agent)
	}
	if f.Scenario != 0 {
		// The plus keeps SQLite walking the ids from the newest.
		where, args = where+" AND +e.agent_id IN (SELECT agent_id FROM scenario_agents WHERE scenario_id = ?)", append(args, f.Scenario)
	}
	// Cross join: walk the events in order, then look up the agent.
	return paged(ctx, s.read, scanEvent, func(e Event) int64 { return e.ID }, f.Page,
		`SELECT `+eventColumns+` FROM events e CROSS JOIN agents a ON a.id = e.agent_id WHERE `+where, "e.id", args)
}

// CountEvents returns how many events an agent has.
func (s *Store) CountEvents(ctx context.Context, agent int64) (int, error) {
	n, err := one(ctx, s.read, scanInt, `SELECT COUNT(*) FROM events WHERE agent_id = ?`, agent)
	return int(n), err
}

// Trail is an event with the events that led to it and those it led to. Only
// the event itself has a payload.
type Trail struct {
	Event  Event
	Before []Event // the origin first
	After  []Event // by id; Parent says how they hang together
	Cut    bool    // there are more events after it than are listed
}

// The CROSS JOINs start at the few events of the trail. By its own choice SQLite
// would read every event in the order of the result.
const (
	trailColumns = `e.id, e.agent_id, a.name, a.type, '', e.parent_id, e.run_id, e.hops, e.created_at, e.expires_at`
	beforeSQL    = `
		WITH RECURSIVE up(id, depth) AS (
			SELECT parent_id, 1 FROM events WHERE id = ?1
			UNION ALL SELECT e.parent_id, depth + 1 FROM up CROSS JOIN events e ON e.id = up.id WHERE depth < ?2)
		SELECT ` + trailColumns + ` FROM up CROSS JOIN events e ON e.id = up.id JOIN agents a ON a.id = e.agent_id ORDER BY e.id`
	afterSQL = `
		WITH RECURSIVE down(id) AS (
			SELECT id FROM events WHERE parent_id = ?1
			UNION ALL SELECT e.id FROM down CROSS JOIN events e ON e.parent_id = down.id LIMIT ?2)
		SELECT ` + trailColumns + ` FROM down CROSS JOIN events e ON e.id = down.id JOIN agents a ON a.id = e.agent_id ORDER BY e.id`
)

// Trail returns an event with its trail in both directions.
func (s *Store) Trail(ctx context.Context, id int64) (Trail, error) {
	var t Trail
	var err error
	if t.Event, err = s.Event(ctx, id); err != nil {
		return t, err
	}
	if t.Before, err = query(ctx, s.read, scanEvent, beforeSQL, id, trailLimit); err != nil {
		return t, err
	}
	t.After, err = query(ctx, s.read, scanEvent, afterSQL, id, trailLimit+1)
	t.After, t.Cut = cut(t.After, trailLimit)
	return t, err
}

// Loop returns the agents of the loop an event went round, in order, starting
// and ending at the same agent. It is empty if the trail shows none.
func (s *Store) Loop(ctx context.Context, event int64) ([]Ref, error) {
	t, err := s.Trail(ctx, event)
	if err != nil {
		return nil, err
	}
	chain := append(t.Before, t.Event)
	last := chain[len(chain)-1].AgentID
	for i := len(chain) - 2; i >= 0; i-- {
		if chain[i].AgentID != last {
			continue
		}
		var out []Ref
		for _, e := range chain[i:] {
			out = append(out, Ref{e.AgentID, e.AgentName, e.AgentType})
		}
		return out, nil
	}
	return nil, nil
}

// Reemit makes a new event with the payload of an old one, as if its agent had
// just made it, and queues the receivers. The old event is its parent.
func (s *Store) Reemit(ctx context.Context, id int64) (made int64, err error) {
	err = s.tx(ctx, func(tx *sql.Tx) error {
		e, err := one(ctx, tx, scanEvent, `SELECT `+eventColumns+eventFrom+` WHERE e.id = ?`, id)
		if err != nil {
			return err
		}
		a, err := agentByID(ctx, tx, e.AgentID)
		if err != nil {
			return err
		}
		now := time.Now()
		var expires any
		if a.KeepFor > 0 {
			expires = now.Add(a.KeepFor).UnixNano()
		}
		// The hops do not grow: a person did this, not a loop.
		if made, err = addEvent(ctx, tx, e.AgentID, NewEvent{Payload: e.Payload, Parent: e.ID, Hops: e.Hops}, 0, now.UnixNano(), expires); err != nil {
			return err
		}
		return wake(ctx, tx, now, e.AgentID)
	})
	return made, err
}

// DeleteEvent removes one event.
func (s *Store) DeleteEvent(ctx context.Context, id int64) error {
	return must(s.write.ExecContext(ctx, `DELETE FROM events WHERE id = ?`, id))
}
