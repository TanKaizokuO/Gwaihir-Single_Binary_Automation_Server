package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
)

// The lists of the screens are read on every page, so none of them may read
// all runs or all events (target P7).
func TestScreensUseIndexes(t *testing.T) {
	s := open(t, t.TempDir())
	plan := func(q string, args ...any) string {
		steps, err := query(context.Background(), s.read, func(r row) (string, error) {
			var id, parent, unused int
			var text string
			err := r.Scan(&id, &parent, &unused, &text)
			return text, err
		}, `EXPLAIN QUERY PLAN `+q, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(steps, "\n")
	}
	runs := plan(`SELECT ` + runColumns + ` FROM runs r CROSS JOIN agents a ON a.id = r.agent_id WHERE r.agent_id = 1 ORDER BY r.id DESC LIMIT 25`)
	if !strings.Contains(runs, "SEARCH r USING INDEX runs_agent") || !strings.Contains(runs, "w USING INDEX runs_queue") {
		t.Errorf("run list:\n%s", runs)
	}
	history := plan(historySQL, 1, 2, 3)
	if !strings.Contains(history, "runs_agent (agent_id=? AND id>?)") || strings.Contains(history, "SCAN") {
		t.Errorf("run history:\n%s", history)
	}
	for _, q := range []string{beforeSQL, afterSQL} {
		if trail := plan(q, 1, 2); strings.Contains(trail, "SCAN e") || strings.Contains(trail, "AUTOMATIC") {
			t.Errorf("the trail of an event reads all events:\n%s", trail)
		}
	}
	if all := plan(historiesSQL, 1, 2); !strings.Contains(all, "SEARCH runs USING INDEX runs_finished (finished_at>?)") {
		t.Errorf("run histories:\n%s", all)
	}
}

func TestScreenNumbers(t *testing.T) {
	ctx, s := context.Background(), open(t, t.TempDir())
	var agents []int64
	for _, name := range []string{"Feeds", "Mail"} {
		id, err := s.CreateAgent(ctx, Agent{Name: name, Type: "Agents::RssAgent"}, Relations{})
		if err != nil {
			t.Fatal(err)
		}
		agents = append(agents, id)
	}
	scenario, err := s.CreateScenario(ctx, Scenario{Name: "Digest"}, agents[:1])
	if err != nil {
		t.Fatal(err)
	}
	in, err := s.Memberships(ctx)
	if err != nil || len(in) != 1 || len(in[agents[0]]) != 1 || in[agents[0]][0].ID != scenario || in[agents[0]][0].Name != "Digest" {
		t.Fatalf("memberships %v, %v", in, err)
	}

	now := time.Now()
	from := now.Add(-24 * time.Hour)
	run := func(agent int64, state string, at time.Time, made int) {
		t.Helper()
		var ended any
		if state != Running {
			ended = at.Add(time.Second).UnixNano()
		}
		if _, err := s.write.ExecContext(ctx, `INSERT INTO runs (agent_id, trigger, state, planned_at, started_at, finished_at, events_made)
			VALUES (?1, 'check', ?2, ?3, ?3, ?4, ?5)`, agent, state, at.UnixNano(), ended, made); err != nil {
			t.Fatal(err)
		}
	}
	run(agents[0], Done, from.Add(-time.Hour), 7) // too old
	run(agents[0], Done, from.Add(10*time.Minute), 2)
	run(agents[1], Done, from.Add(12*time.Minute), 9) // another agent
	run(agents[0], Failed, from.Add(20*time.Minute), 0)
	run(agents[0], Done, from.Add(70*time.Minute), 3)
	run(agents[0], Running, now, 0) // not finished
	slots, err := s.RunHistory(ctx, agents[0], from, 30*time.Minute)
	if err != nil || len(slots) != 2 || slots[0] != (RunSlot{0, 2, 1, 2}) || slots[1] != (RunSlot{2, 1, 0, 3}) {
		t.Errorf("history %v, %v", slots, err)
	}
	histories, err := s.RunHistories(ctx, from, 30*time.Minute)
	if err != nil || len(histories) != 2 || !slices.Equal(histories[agents[0]], slots) || !slices.Equal(histories[agents[1]], []RunSlot{{0, 1, 0, 9}}) {
		t.Errorf("histories %v, %v", histories, err)
	}

	for i, at := range []time.Time{from.Add(-time.Hour), from.Add(time.Hour), now} {
		if _, err := s.write.ExecContext(ctx, `INSERT INTO events (agent_id, payload, hops, created_at) VALUES (?, '{}', 0, ?)`, agents[i/2], at.UnixNano()); err != nil {
			t.Fatal(err)
		}
	}
	made, err := s.EventCounts(ctx, from)
	if err != nil || made[agents[0]] != 1 || made[agents[1]] != 1 {
		t.Errorf("events %v, %v", made, err)
	}
	all, err := s.AgentsByID(ctx, nil)
	if err != nil || len(all) != 2 {
		t.Errorf("a nil list gave %d agents, %v", len(all), err)
	}
	if none, err := s.AgentsByID(ctx, []int64{}); err != nil || len(none) != 0 {
		t.Errorf("an empty list gave %d agents, %v", len(none), err)
	}
}
