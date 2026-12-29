package store

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func open(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// withMigrations adds files to the real ones for one test.
func withMigrations(t *testing.T, more map[string]string) {
	t.Helper()
	old := migrations
	t.Cleanup(func() { migrations = old })
	all := fstest.MapFS{}
	names, err := fs.Glob(old, "migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		text, err := fs.ReadFile(old, name)
		if err != nil {
			t.Fatal(err)
		}
		all[name] = &fstest.MapFile{Data: text}
	}
	for name, text := range more {
		all["migrations/"+name] = &fstest.MapFile{Data: []byte(text)}
	}
	migrations = all
}

func version(t *testing.T, s *Store) int64 {
	t.Helper()
	v, err := one(context.Background(), s.read, scanInt, `PRAGMA user_version`)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func copies(t *testing.T, dir string) []string {
	t.Helper()
	list, err := filepath.Glob(filepath.Join(dir, FileName+".v*"))
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func TestUpgradeKeepsDataAndCopiesTheDatabaseFirst(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := open(t, dir)
	id, err := s.CreateAgent(ctx, Agent{Name: "Old", Type: "A", Options: `{"b":1,"a":2}`, Memory: `{"n":1}`}, Relations{})
	if err != nil {
		t.Fatal(err)
	}
	before := version(t, s)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if len(copies(t, dir)) != 0 {
		t.Error("a new database was copied")
	}

	withMigrations(t, map[string]string{
		"0002_colour.sql": `ALTER TABLE agents ADD COLUMN colour TEXT NOT NULL DEFAULT 'grey';`,
		"0003_more.sql":   `CREATE TABLE more (id INTEGER PRIMARY KEY); INSERT INTO more VALUES (7);`,
	})
	s = open(t, dir)
	if v := version(t, s); v != before+2 {
		t.Errorf("version %d after the upgrade", v)
	}
	if a, err := s.Agent(ctx, id); err != nil || a.Name != "Old" || a.Options != `{"b":1,"a":2}` || a.Memory != `{"n":1}` {
		t.Errorf("the agent is now %+v, %v", a, err)
	}
	if colour, err := one(ctx, s.read, scanText, `SELECT colour FROM agents`); err != nil || colour != "grey" {
		t.Errorf("colour %q, %v", colour, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	list := copies(t, dir)
	if len(list) != 1 {
		t.Fatalf("copies %v", list)
	}
	if info, err := os.Stat(list[0]); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("the copy: %v, %v", info, err)
	}

	// Starting again changes nothing more, and the copy is the old database.
	_ = open(t, dir).Close()
	if len(copies(t, dir)) != 1 {
		t.Error("a second start made another copy")
	}
	migrations = embedded
	back := t.TempDir()
	if err := os.Rename(list[0], filepath.Join(back, FileName)); err != nil {
		t.Fatal(err)
	}
	old := open(t, back)
	if a, err := old.Agent(ctx, id); err != nil || a.Name != "Old" || version(t, old) != before {
		t.Errorf("in the copy: %+v, %v", a, err)
	}
}

func TestFailedUpgradeLeavesTheLastGoodState(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := open(t, dir)
	id, err := s.CreateAgent(ctx, Agent{Name: "Old", Type: "A"}, Relations{})
	if err != nil {
		t.Fatal(err)
	}
	before := version(t, s)
	_ = s.Close()
	withMigrations(t, map[string]string{"0002_bad.sql": `DELETE FROM agents; INSERT INTO nowhere VALUES (1);`})
	if s, err := Open(ctx, dir); err == nil || !strings.Contains(err.Error(), "0002_bad") {
		_ = s.Close()
		t.Fatalf("error = %v", err)
	}
	migrations = embedded
	s = open(t, dir) // the folder's lock is free again
	if _, err := s.Agent(ctx, id); err != nil || version(t, s) != before {
		t.Errorf("version %d, agent: %v", version(t, s), err)
	}
}

func TestNewerDatabaseIsRefusedUntouched(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := open(t, dir)
	if _, err := s.write.Exec(`PRAGMA user_version = 99`); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	if s, err := Open(ctx, dir); !errors.Is(err, ErrNewer) {
		_ = s.Close()
		t.Fatalf("error = %v", err)
	}
	if len(copies(t, dir)) != 0 {
		t.Error("it was copied")
	}
}

func TestOneProcessForEachFolder(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := open(t, dir)
	if _, err := Open(ctx, dir); !errors.Is(err, ErrLocked) {
		t.Fatalf("second: %v", err)
	}
	if err := s.Ping(ctx); err != nil {
		t.Errorf("the first one after that: %v", err)
	}
	_ = s.Close()
	_ = open(t, dir).Close()
}

func TestFolderThatCannotBeWritten(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permissions do not hold this user back")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(dir, 0o700) }()
	if s, err := Open(context.Background(), dir); !errors.Is(err, fs.ErrPermission) {
		_ = s.Close()
		t.Errorf("error = %v", err)
	}
	if _, err := Open(context.Background(), filepath.Join(dir, "deeper")); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("a folder inside: %v", err)
	}
}

func TestFullDiskIsNamedAndChangesNothing(t *testing.T) {
	ctx := context.Background()
	s := open(t, t.TempDir())
	id, err := s.CreateAgent(ctx, Agent{Name: "A", Type: "A"}, Relations{})
	if err != nil {
		t.Fatal(err)
	}
	pages, err := one(ctx, s.write, scanInt, `PRAGMA page_count`)
	if err != nil {
		t.Fatal(err)
	}
	limit := func(n int64) {
		if _, err := s.write.Exec(`PRAGMA max_page_count = ` + strconv.FormatInt(n, 10)); err != nil {
			t.Fatal(err)
		}
	}
	limit(pages + 2)
	memory := `{"n":1}`
	r := Result{Run: Run{AgentID: id, Trigger: Web, Started: time.Now()}, Finished: time.Now(), Memory: &memory,
		Events: []NewEvent{{Payload: `{"a":"` + strings.Repeat("x", 100_000) + `"}`}}}
	_, _, err = s.Finish(ctx, r)
	if !IsFull(err) {
		t.Fatalf("error = %v", err)
	}
	if a, err := s.Agent(ctx, id); err != nil || a.Memory != "{}" {
		t.Errorf("half of the run was saved: %+v, %v", a, err)
	}
	limit(1 << 30)
	if _, made, err := s.Finish(ctx, r); err != nil || len(made) != 1 {
		t.Errorf("with room again: %v, %v", made, err)
	}
}

func TestBackupNeverReplacesAFile(t *testing.T) {
	s := open(t, t.TempDir())
	path := filepath.Join(t.TempDir(), "b.db")
	if err := os.WriteFile(path, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Backup(context.Background(), path); !errors.Is(err, fs.ErrExist) {
		t.Errorf("error = %v", err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "mine" {
		t.Errorf("the file is now %q, %v", b, err)
	}
}

func TestClockWentBack(t *testing.T) {
	ctx := context.Background()
	s := open(t, t.TempDir())
	id, err := s.CreateAgent(ctx, Agent{Name: "A", Type: "A", Schedule: "every_1h"}, Relations{})
	if err != nil {
		t.Fatal(err)
	}
	right := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	wrong := right.AddDate(4, 0, 0)
	next := func(_ string, at time.Time) time.Time { return at.Add(time.Hour) }
	for _, at := range []time.Time{wrong.Add(-2 * time.Hour), wrong} { // the second one queues a check
		if _, _, err := s.Schedule(ctx, at, next); err != nil {
			t.Fatal(err)
		}
	}
	if list, err := s.Ready(ctx, right, 10); err != nil || len(list) != 0 {
		t.Fatalf("ready before: %v, %v", list, err)
	}
	if err := s.ClockWentBack(ctx, wrong, right); err != nil {
		t.Fatal(err)
	}
	list, err := s.Ready(ctx, right, 10)
	if err != nil || len(list) != 1 || list[0].AgentID != id {
		t.Errorf("ready: %v, %v", list, err)
	}
	if _, at, err := s.Schedule(ctx, right, next); err != nil || !at.Equal(right.Add(time.Hour)) {
		t.Errorf("next check at %v, %v", at, err)
	}
}

// fails opens a folder whose upgrade must break off at the named migration.
func fails(t *testing.T, dir, at string) {
	t.Helper()
	s, err := Open(context.Background(), dir)
	if err == nil {
		_ = s.Close()
		t.Fatal("the upgrade went through")
	}
	if !strings.Contains(err.Error(), at) {
		t.Fatalf("error = %v", err)
	}
}

func TestFailedUpgradesKeepOneCopyOfEachVersion(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := open(t, dir)
	if _, err := s.CreateAgent(ctx, Agent{Name: "First", Type: "A"}, Relations{}); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	bad := map[string]string{"0002_bad.sql": `INSERT INTO nowhere VALUES (1);`}
	withMigrations(t, bad)
	for range 3 {
		fails(t, dir, "0002_bad")
	}
	if list := copies(t, dir); len(list) != 1 {
		t.Fatalf("copies %v", list)
	}

	// The old program runs on for a while; the copy follows the database.
	migrations = embedded
	s = open(t, dir)
	if _, err := s.CreateAgent(ctx, Agent{Name: "Second", Type: "A"}, Relations{}); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	withMigrations(t, bad)
	fails(t, dir, "0002_bad")
	list := copies(t, dir)
	if len(list) != 1 {
		t.Fatalf("copies %v", list)
	}
	agents := func(path string) (n int64) {
		t.Helper()
		back := t.TempDir()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(back, FileName), data, 0o600); err != nil {
			t.Fatal(err)
		}
		migrations = embedded
		old := open(t, back)
		n, err = one(ctx, old.read, scanInt, `SELECT count(*) FROM agents`)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := agents(list[0]); n != 2 {
		t.Errorf("%d agents in the copy", n)
	}

	// A new copy that cannot be made leaves the old one as it is.
	before, err := os.ReadFile(list[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(list[0]+".new", "in the way"), 0o700); err != nil {
		t.Fatal(err)
	}
	withMigrations(t, bad)
	fails(t, dir, "copying the database")
	if after, err := os.ReadFile(list[0]); err != nil || string(after) != string(before) {
		t.Errorf("the good copy is gone or changed: %v", err)
	}
}

// member makes a folder with one agent in one scenario.
func member(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	s := open(t, dir)
	id, err := s.CreateAgent(ctx, Agent{Name: "A", Type: "A"}, Relations{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateScenario(ctx, Scenario{Name: "S"}, []int64{id}); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	return dir
}

func members(t *testing.T, s *Store) int64 {
	t.Helper()
	n, err := one(context.Background(), s.read, scanInt, `SELECT count(*) FROM scenario_agents`)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestRebuildingATableKeepsTheRowsThatPointAtIt(t *testing.T) {
	dir := member(t)
	withMigrations(t, map[string]string{"0002_rebuild.sql": `
		CREATE TABLE scenarios_new (id INTEGER PRIMARY KEY AUTOINCREMENT, guid TEXT NOT NULL UNIQUE, name TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '', source_url TEXT NOT NULL DEFAULT '', extra TEXT NOT NULL DEFAULT '{}',
			created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
		INSERT INTO scenarios_new SELECT * FROM scenarios;
		DROP TABLE scenarios;
		ALTER TABLE scenarios_new RENAME TO scenarios;`})
	s := open(t, dir)
	if n := members(t, s); n != 1 {
		t.Errorf("%d agents in the scenario after the rebuild", n)
	}
	if on, err := one(context.Background(), s.write, scanInt, `PRAGMA foreign_keys`); err != nil || on != 1 {
		t.Errorf("foreign keys after the upgrade: %d, %v", on, err)
	}
}

func TestUpgradeThatLeavesARowPointingNowhereIsUndone(t *testing.T) {
	dir := member(t)
	withMigrations(t, map[string]string{"0002_dangling.sql": `DELETE FROM scenarios;`})
	fails(t, dir, "0002_dangling")
	migrations = embedded
	s := open(t, dir)
	if n := members(t, s); n != 1 {
		t.Errorf("%d agents in the scenario", n)
	}
}
