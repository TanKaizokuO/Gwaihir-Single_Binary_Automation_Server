package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Setting returns a setting, or "" if it is not set.
func (s *Store) Setting(ctx context.Context, key string) (string, error) {
	v, err := one(ctx, s.read, scanText, `SELECT value FROM settings WHERE key = ?`, key)
	if errors.Is(err, ErrNotFound) {
		err = nil
	}
	return v, err
}

// Settings returns all settings.
func (s *Store) Settings(ctx context.Context) (map[string]string, error) {
	type pair struct{ k, v string }
	list, err := query(ctx, s.read, func(r row) (p pair, err error) {
		err = r.Scan(&p.k, &p.v)
		return p, err
	}, `SELECT key, value FROM settings`)
	out := make(map[string]string, len(list))
	for _, p := range list {
		out[p.k] = p.v
	}
	return out, err
}

// SetSettings saves settings together. An empty value removes the setting.
func (s *Store) SetSettings(ctx context.Context, values map[string]string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		for k, v := range values {
			q, args := `INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, []any{k, v}
			if v == "" {
				q, args = `DELETE FROM settings WHERE key = ?`, []any{k}
			}
			if _, err := tx.ExecContext(ctx, q, args...); err != nil {
				return err
			}
		}
		return nil
	})
}

// Admin is the one user.
type Admin struct {
	Name         string
	PasswordHash string
	CreatedAt    time.Time
}

// Admin returns the admin, or ErrNotFound before the first start is done.
func (s *Store) Admin(ctx context.Context) (Admin, error) {
	return one(ctx, s.read, func(r row) (a Admin, err error) {
		var created sql.NullInt64
		err = r.Scan(&a.Name, &a.PasswordHash, &created)
		a.CreatedAt = when(created)
		return a, err
	}, `SELECT name, password_hash, created_at FROM admin`)
}

// CreateAdmin adds the admin. ErrExists means there is one already.
func (s *Store) CreateAdmin(ctx context.Context, name, passwordHash string) error {
	err := must(s.write.ExecContext(ctx, `INSERT INTO admin (id, name, password_hash, created_at, updated_at) VALUES (1, ?1, ?2, ?3, ?3)
		ON CONFLICT DO NOTHING`, name, passwordHash, time.Now().UnixNano()))
	if errors.Is(err, ErrNotFound) {
		return ErrExists
	}
	return err
}

// SetPassword gives the admin a new password and ends every session but one.
// An empty keepSession ends all.
func (s *Store) SetPassword(ctx context.Context, passwordHash, keepSession string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := must(tx.ExecContext(ctx, `UPDATE admin SET password_hash = ?, updated_at = ?`, passwordHash, time.Now().UnixNano())); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash != ?`, keepSession)
		return err
	})
}

// Session is one login. The token itself is never stored.
type Session struct {
	CreatedAt, SeenAt, ExpiresAt time.Time
}

// AddSession saves a login by the hash of its token.
func (s *Store) AddSession(ctx context.Context, tokenHash string, expires time.Time) error {
	_, err := s.write.ExecContext(ctx, `INSERT INTO sessions (token_hash, created_at, seen_at, expires_at) VALUES (?1, ?2, ?2, ?3)`,
		tokenHash, time.Now().UnixNano(), expires.UnixNano())
	return err
}

// Session returns a login that has not ended, or ErrNotFound.
func (s *Store) Session(ctx context.Context, tokenHash string) (Session, error) {
	return one(ctx, s.read, func(r row) (x Session, err error) {
		var created, seen, expires sql.NullInt64
		err = r.Scan(&created, &seen, &expires)
		x.CreatedAt, x.SeenAt, x.ExpiresAt = when(created), when(seen), when(expires)
		return x, err
	}, `SELECT created_at, seen_at, expires_at FROM sessions WHERE token_hash = ? AND expires_at > ?`, tokenHash, time.Now().UnixNano())
}

// TouchSession notes that a login was used and moves its end.
func (s *Store) TouchSession(ctx context.Context, tokenHash string, expires time.Time) error {
	return must(s.write.ExecContext(ctx, `UPDATE sessions SET seen_at = ?, expires_at = ? WHERE token_hash = ?`, time.Now().UnixNano(), expires.UnixNano(), tokenHash))
}

// DeleteSession ends one login.
func (s *Store) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := s.write.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
	return err
}

// DeleteSessions ends every login.
func (s *Store) DeleteSessions(ctx context.Context) error {
	_, err := s.write.ExecContext(ctx, `DELETE FROM sessions`)
	return err
}
