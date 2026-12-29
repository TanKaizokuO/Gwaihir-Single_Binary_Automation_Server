package store

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Concern is why an agent needs attention.
type Concern string

// The concerns, the most urgent first.
const (
	IsFailing         Concern = "failing"
	MissingCredential Concern = "missing_credential"
	IsQuiet           Concern = "quiet"
	IsPlaceholder     Concern = "placeholder"
)

// quietRuns is how many runs in a row may match nothing.
const quietRuns = 3

// Attention is one line of the home page.
type Attention struct {
	Agent   Ref
	Concern Concern
	Detail  string    // the error, or a sentence
	Since   time.Time // zero when not known
	Run     int64     // the last run, 0 if there was none
}

// Attention lists the agents that need a person: failing ones, those that name
// a missing credential, those that found nothing for unusually long, and
// placeholders.
//
// Unusually long is three runs in a row in which every selector matched
// nothing, or longer than the agent's own expected_update_period_in_days or
// expected_receive_period_in_days.
func (s *Store) Attention(ctx context.Context, now time.Time) ([]Attention, error) {
	type item struct {
		Ref
		placeholder                      bool
		err                              string
		failing, enabled, event, receive sql.NullInt64
		run                              sql.NullInt64
		empty                            int
		update, expect                   float64
	}
	list, err := query(ctx, s.read, func(r row) (a item, err error) {
		err = r.Scan(&a.ID, &a.Name, &a.Type, &a.placeholder, &a.err, &a.failing, &a.enabled, &a.event, &a.receive,
			&a.run, &a.empty, &a.update, &a.expect)
		return a, err
	}, `SELECT id, name, type, placeholder, last_error, failing_since, enabled_at, last_event_at, last_receive_at, last_run_id, empty_runs,
			COALESCE(CAST(json_extract(options, '$.expected_update_period_in_days') AS REAL), 0),
			COALESCE(CAST(json_extract(options, '$.expected_receive_period_in_days') AS REAL), 0)
		FROM agents WHERE placeholder OR NOT disabled ORDER BY name COLLATE NOCASE, id`)
	if err != nil {
		return nil, err
	}
	var out []Attention
	for _, a := range list {
		if a.placeholder {
			out = append(out, Attention{a.Ref, IsPlaceholder, strings.TrimPrefix(a.Type, "Agents::") + " is not supported. The agent is kept for export but does not run.", time.Time{}, 0})
			continue
		}
		if a.failing.Valid {
			out = append(out, Attention{a.Ref, IsFailing, a.err, when(a.failing), a.run.Int64})
			continue
		}
		// overdue gives the last sign of life, and whether it is too long ago.
		overdue := func(last sql.NullInt64, days float64) (time.Time, bool) {
			at := time.Unix(0, max(last.Int64, a.enabled.Int64))
			return at, days > 0 && now.Sub(at).Hours() > days*24
		}
		if at, late := overdue(a.event, a.update); late {
			out = append(out, Attention{a.Ref, IsQuiet, fmt.Sprintf("No event for longer than the expected %g days.", a.update), at, a.run.Int64})
		} else if at, late := overdue(a.receive, a.expect); late {
			out = append(out, Attention{a.Ref, IsQuiet, fmt.Sprintf("Received nothing for longer than the expected %g days.", a.expect), at, a.run.Int64})
		} else if a.empty >= quietRuns {
			out = append(out, Attention{a.Ref, IsQuiet, fmt.Sprintf("The selectors matched nothing in the last %d runs.", a.empty), when(a.event), a.run.Int64})
		}
	}
	missing, err := s.MissingCredentials(ctx)
	if err != nil {
		return nil, err
	}
	for name, agents := range missing {
		for _, a := range agents {
			out = append(out, Attention{a, MissingCredential, fmt.Sprintf("The credential %q is not stored.", name), time.Time{}, 0})
		}
	}
	order := []Concern{IsFailing, MissingCredential, IsQuiet, IsPlaceholder}
	slices.SortStableFunc(out, func(a, b Attention) int {
		return cmp.Or(
			cmp.Compare(slices.Index(order, a.Concern), slices.Index(order, b.Concern)),
			strings.Compare(strings.ToLower(a.Agent.Name), strings.ToLower(b.Agent.Name)),
			strings.Compare(a.Detail, b.Detail),
		)
	})
	return out, nil
}
