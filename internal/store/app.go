package store

import (
	"context"
	"strings"
	"time"
)

// Rehash replaces the admin's password hash by a stronger one of the same
// password. Unlike SetPassword it ends no session. Nothing happens if the
// password has been changed meanwhile.
func (s *Store) Rehash(ctx context.Context, old, fresh string) error {
	_, err := s.write.ExecContext(ctx, `UPDATE admin SET password_hash = ?, updated_at = ? WHERE password_hash = ?`,
		fresh, time.Now().UnixNano(), old)
	return err
}

// Ping checks that the database answers.
func (s *Store) Ping(ctx context.Context) error {
	_, err := one(ctx, s.read, scanInt, `SELECT 1`)
	return err
}

// AgentsByID lists agents like Agents, but without counting their events, which
// is the costly part.
func (s *Store) AgentsByID(ctx context.Context, list []int64) ([]AgentRow, error) {
	columns := strings.NewReplacer("a.options", "''", "a.memory", "''", "a.extra", "''").Replace(agentColumns)
	return query(ctx, s.read, func(r row) (AgentRow, error) {
		var a AgentRow
		dest, finish := agentFields(&a.Agent)
		err := r.Scan(append(dest, &a.Running, &a.Waiting)...)
		finish()
		return a, err
	}, `SELECT `+columns+`,
			EXISTS (SELECT 1 FROM runs r WHERE r.agent_id = a.id AND r.state = 'running'),
			EXISTS (SELECT 1 FROM runs r WHERE r.agent_id = a.id AND r.state = 'waiting' AND r.manual = 0)
		FROM agents a WHERE a.id IN (SELECT value FROM json_each(?)) ORDER BY a.name COLLATE NOCASE, a.id`, ids(list))
}

// EventCounts returns how many events each agent has made since a time.
func (s *Store) EventCounts(ctx context.Context, since time.Time) (map[int64]int, error) {
	type pair struct {
		id int64
		n  int
	}
	list, err := query(ctx, s.read, func(r row) (p pair, err error) {
		err = r.Scan(&p.id, &p.n)
		return p, err
	}, `SELECT agent_id, COUNT(*) FROM events WHERE created_at > ? GROUP BY agent_id`, since.UnixNano())
	out := make(map[int64]int, len(list))
	for _, p := range list {
		out[p.id] = p.n
	}
	return out, err
}
