// Package store is the SQLite database: every table, every migration and all
// SQL of Gwaihir. One connection writes, several read.
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"modernc.org/sqlite"
)

// The files in a data folder that belong to the store.
const (
	FileName = "gwaihir.db"
	lockName = "gwaihir.lock"
)

const readers = 8

var (
	// ErrLocked means another process uses the data folder.
	ErrLocked = errors.New("the data folder is in use by another Gwaihir process")
	// ErrNewer means the database was written by a newer version.
	ErrNewer = errors.New("the database is from a newer version of Gwaihir")
	// ErrNotFound means there is no such row.
	ErrNotFound = errors.New("not found")
	// ErrExists means the thing to create is already there.
	ErrExists = errors.New("already exists")
)

//go:embed migrations/*.sql
var embedded embed.FS

// migrations is replaced by tests of an upgrade.
var migrations fs.FS = embedded

// Store is an open database.
type Store struct {
	write, read *sql.DB
	lock        *os.File
	path        string
}

// Open opens or creates the database in a data folder, and brings it up to
// date. It holds the folder's lock until Close.
func Open(ctx context.Context, dir string) (_ *Store, err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path, err := filepath.Abs(filepath.Join(dir, FileName))
	if err != nil {
		return nil, err
	}
	s := &Store{path: path}
	defer func() {
		if err != nil {
			_ = s.Close()
		}
	}()
	if s.lock, err = lock(filepath.Join(dir, lockName)); err != nil {
		return nil, err
	}
	// Made here for its mode: SQLite gives its other files the same one.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	slashed := filepath.ToSlash(path)
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed // C:/data on Windows
	}
	dsn := (&url.URL{Scheme: "file", Path: slashed}).String() +
		"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)" +
		"&_pragma=foreign_keys(1)&_pragma=temp_store(2)&_txlock=immediate"
	if s.write, err = sql.Open("sqlite", dsn); err != nil {
		return nil, err
	}
	s.write.SetMaxOpenConns(1)
	if s.read, err = sql.Open("sqlite", dsn); err != nil {
		return nil, err
	}
	s.read.SetMaxOpenConns(readers)
	s.read.SetMaxIdleConns(readers)
	if err := s.migrate(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

// Close closes the database and gives the folder free.
func (s *Store) Close() error {
	var errs []error
	if s.read != nil {
		errs = append(errs, s.read.Close())
	}
	if s.write != nil {
		errs = append(errs, s.write.Close())
	}
	if s.lock != nil {
		errs = append(errs, s.lock.Close())
	}
	return errors.Join(errs...)
}

// migrate runs the numbered files that the database has not seen yet.
func (s *Store) migrate(ctx context.Context) (err error) {
	names, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(names)
	var version int
	if err := s.write.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return fmt.Errorf("reading the database: %w", err)
	}
	if version > len(names) {
		return fmt.Errorf("%w (database version %d, this program knows %d)", ErrNewer, version, len(names))
	}
	if version == len(names) {
		return nil
	}
	if version > 0 {
		if err := s.keepCopy(ctx, version); err != nil {
			return fmt.Errorf("copying the database before the upgrade: %w", err)
		}
	}
	// Foreign keys are off while the migrations run, as SQLite advises: a table
	// that is rebuilt would else delete the rows that point at it. The pragma
	// does nothing inside a transaction and holds for one connection.
	conn, err := s.write.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, conn.Close()) }()
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		return err
	}
	defer func() {
		_, on := conn.ExecContext(context.WithoutCancel(ctx), `PRAGMA foreign_keys = ON`)
		err = errors.Join(err, on)
	}()
	for i, name := range names[version:] {
		number := version + i + 1
		prefix, _, _ := strings.Cut(filepath.Base(name), "_")
		if n, err := strconv.Atoi(prefix); err != nil || n != number {
			return fmt.Errorf("migration %s should have number %d", name, number)
		}
		text, err := fs.ReadFile(migrations, name)
		if err != nil {
			return err
		}
		if err := inTx(ctx, conn, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, string(text)); err != nil {
				return err
			}
			if err := checkForeignKeys(ctx, tx); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `PRAGMA user_version = `+strconv.Itoa(number))
			return err
		}); err != nil {
			return fmt.Errorf("migration %s: %w", name, err)
		}
	}
	return nil
}

// checkForeignKeys fails if a row points at one that is not there.
func checkForeignKeys(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	if rows.Next() {
		var table, parent string
		var row, key sql.NullInt64
		if err := rows.Scan(&table, &row, &parent, &key); err != nil {
			return err
		}
		return fmt.Errorf("a row of %s would point at a row of %s that is not there", table, parent)
	}
	return rows.Err()
}

// keepCopy copies the database before it is upgraded from a version. There is
// one copy for each version: a later try replaces it, but only with a complete
// new one.
func (s *Store) keepCopy(ctx context.Context, version int) error {
	to := fmt.Sprintf("%s.v%d", s.path, version)
	next := to + ".new"
	// What a stopped try left is half a copy.
	if err := os.Remove(next); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := s.Backup(ctx, next); err != nil {
		return err
	}
	return os.Rename(next, to)
}

// Backup writes a consistent copy of the database to a new file. It works
// while the server runs. An existing file gives an error that is fs.ErrExist.
func (s *Store) Backup(ctx context.Context, path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	// VACUUM INTO accepts an empty file.
	if _, err := s.read.ExecContext(ctx, `VACUUM INTO ?`, path); err != nil {
		return errors.Join(err, f.Close(), os.Remove(path))
	}
	return errors.Join(f.Sync(), f.Close())
}

// IsFull reports whether an error means that the disk is full.
func IsFull(err error) bool {
	const sqliteFull = 13
	var e *sqlite.Error
	return errors.As(err, &e) && e.Code()&0xff == sqliteFull || errors.Is(err, syscall.ENOSPC)
}

func (s *Store) tx(ctx context.Context, f func(*sql.Tx) error) error {
	return inTx(ctx, s.write, f)
}

// inTx runs f in a transaction of a database or of one of its connections.
func inTx(ctx context.Context, db interface {
	BeginTx(context.Context, *sql.TxOptions) (*sql.Tx, error)
}, f func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := f(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// querier is a database or a transaction.
type querier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type row interface{ Scan(...any) error }

func query[T any](ctx context.Context, db querier, scan func(row) (T, error), q string, args ...any) ([]T, error) {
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

func one[T any](ctx context.Context, db querier, scan func(row) (T, error), q string, args ...any) (T, error) {
	v, err := scan(db.QueryRowContext(ctx, q, args...))
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return v, err
}

func scanInt(r row) (int64, error) {
	var n int64
	err := r.Scan(&n)
	return n, err
}

// must turns "no row changed" into ErrNotFound.
func must(r sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err == nil && n == 0 {
		err = ErrNotFound
	}
	return err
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

// ids is a list for json_each.
func ids(list []int64) string {
	if len(list) == 0 {
		return "[]"
	}
	b, _ := json.Marshal(list)
	return string(b)
}

func newGUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// object checks that a text is a JSON object; empty becomes {}.
func object(what, text string) (string, error) {
	text = strings.TrimSpace(text)
	if text == "" || text == "null" {
		return "{}", nil
	}
	if text[0] != '{' || !json.Valid([]byte(text)) {
		return "", fmt.Errorf("%s: not a JSON object", what)
	}
	return text, nil
}

const (
	defaultPage = 50
	maxPage     = 500
)

func page(limit int) int {
	if limit <= 0 {
		return defaultPage
	}
	return min(limit, maxPage)
}

// Page asks for one page of a list by id. With Before set it gives the newest
// rows with a smaller id, with After the rows just above that id, with neither
// the newest rows. The order is always newest first. Limit 0 is 50.
type Page struct {
	Before, After int64
	Limit         int
}

// Paged is one page of a list. Older and Newer say whether there are rows
// beyond each end.
type Paged[T any] struct {
	Items        []T
	Older, Newer bool
}

// paged runs a query that ends in its WHERE part, one page at a time.
func paged[T any](ctx context.Context, db querier, scan func(row) (T, error), id func(T) int64, p Page, q, column string, args []any) (Paged[T], error) {
	limit := page(p.Limit)
	base, baseArgs := q, args
	order := " DESC"
	switch {
	case p.After != 0:
		q, args, order = q+" AND "+column+" > ?", append(slices.Clone(args), p.After), " ASC"
	case p.Before != 0:
		q, args = q+" AND "+column+" < ?", append(slices.Clone(args), p.Before)
	}
	var out Paged[T]
	list, err := query(ctx, db, scan, q+" ORDER BY "+column+order+" LIMIT ?", append(slices.Clone(args), limit+1)...)
	if err != nil {
		return out, err
	}
	list, more := cut(list, limit)
	out.Items = list
	// The other end needs a look only if the page does not start there.
	beyond := func(compare string, edge int64) (bool, error) {
		rest, err := query(ctx, db, scan, base+" AND "+column+compare+"? LIMIT 1", append(slices.Clone(baseArgs), edge)...)
		return len(rest) > 0, err
	}
	if p.After != 0 {
		slices.Reverse(out.Items)
		out.Newer = more
		edge := p.After + 1
		if len(list) > 0 {
			edge = id(out.Items[len(out.Items)-1])
		}
		out.Older, err = beyond(" < ", edge)
		return out, err
	}
	out.Older = more
	if p.Before != 0 {
		edge := p.Before - 1
		if len(list) > 0 {
			edge = id(out.Items[0])
		}
		out.Newer, err = beyond(" > ", edge)
	}
	return out, err
}

// cut drops the extra row that was read to see whether there are more.
func cut[T any](list []T, limit int) ([]T, bool) {
	if len(list) > limit {
		return list[:limit], true
	}
	return list, false
}
