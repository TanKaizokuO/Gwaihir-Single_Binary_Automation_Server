package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// oldFolder makes a data folder with the database of testdata/v1.sql.
func oldFolder(t *testing.T) string {
	t.Helper()
	script, err := os.ReadFile(filepath.Join("testdata", "v1.sql"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(string(script)); err != nil {
		t.Fatal(err)
	}
	return dir
}

// schema is every table and index as SQLite holds it, without spacing and
// comments.
func schema(t *testing.T, s *Store) []string {
	t.Helper()
	list, err := query(context.Background(), s.read, func(r row) (string, error) {
		var name string
		var text sql.NullString
		err := r.Scan(&name, &text)
		var words []string
		for _, line := range strings.Split(text.String, "\n") {
			line, _, _ = strings.Cut(line, "--")
			words = append(words, strings.Fields(line)...)
		}
		return name + ": " + strings.Join(words, " "), err
	}, `SELECT name, sql FROM sqlite_master ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func dataOfV1(t *testing.T, s *Store) {
	t.Helper()
	ctx := context.Background()
	a, err := s.Agent(ctx, 1)
	if err != nil || a.Name != "Reader" || a.Options != `{"b":1,"a":2}` || a.Memory != `{"seen":["x"]}` || a.Schedule != "every_1h" ||
		!a.NextRun.Equal(time.Unix(0, 1900000000000000000)) {
		t.Errorf("agent %+v, %v", a, err)
	}
	for what, want := range map[string]int64{
		"agents": 2, "links": 1, "control_links": 1, "scenarios": 1, "scenario_agents": 2, "events": 2,
		"runs": 3, "run_logs": 1, "credentials": 1, "settings": 1, "admin": 1, "sessions": 1,
	} {
		if n, err := one(ctx, s.read, scanInt, `SELECT COUNT(*) FROM `+what); err != nil || n != want {
			t.Errorf("%d rows in %s, want %d (%v)", n, what, want, err)
		}
	}
	if v, err := s.Credential(ctx, "token"); err != nil || string(v) != "\x00\xff\x10" {
		t.Errorf("credential %x, %v", v, err)
	}
	// The retry that was waiting still takes the same event.
	ready, err := s.Ready(ctx, time.Unix(0, 6000), 10)
	if err != nil || len(ready) != 1 || ready[0].ID != 3 {
		t.Fatalf("waiting %+v, %v", ready, err)
	}
	if r, err := s.Run(ctx, 3); err != nil || r.Attempt != 1 || r.RetryOf != 2 || !slices.Equal(r.EventIDs, []int64{2}) {
		t.Errorf("the retry %+v, %v", r, err)
	}
}

// A database that an older version wrote opens with its data, has the same
// tables as a new one, and stays so when opened again. This fails if a released
// migration is edited instead of a new one being added.
func TestADatabaseFromVersion1Upgrades(t *testing.T) {
	dir := oldFolder(t)
	fresh := schema(t, open(t, t.TempDir()))
	for range 2 {
		s := open(t, dir)
		dataOfV1(t, s)
		if got := schema(t, s); !slices.Equal(got, fresh) {
			t.Errorf("the upgraded schema differs from a new one:\n%s\nnew:\n%s", strings.Join(got, "\n"), strings.Join(fresh, "\n"))
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// Of two new migrations the second fails: the first is kept, and the next start
// goes on from there instead of doing it again.
func TestAnUpgradeThatFailsHalfWayGoesOnWhereItStopped(t *testing.T) {
	dir := oldFolder(t)
	first := `ALTER TABLE agents ADD COLUMN colour TEXT NOT NULL DEFAULT 'grey';` // fails if run twice
	withMigrations(t, map[string]string{
		"0002_colour.sql": first,
		"0003_more.sql":   `DELETE FROM events; INSERT INTO nowhere VALUES (1);`,
	})
	fails(t, dir, "0003_more")
	all := migrations
	// What is left is a sound database at version 2 with all its data.
	migrations = embedded
	withMigrations(t, map[string]string{"0002_colour.sql": first})
	s := open(t, dir)
	if v := version(t, s); v != 2 {
		t.Fatalf("version %d", v)
	}
	dataOfV1(t, s)
	_ = s.Close()

	migrations = all
	withMigrations(t, map[string]string{"0003_more.sql": `CREATE TABLE more (id INTEGER PRIMARY KEY);`})
	s = open(t, dir)
	if v := version(t, s); v != 3 {
		t.Errorf("version %d", v)
	}
	dataOfV1(t, s)
}
