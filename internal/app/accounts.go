package app

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/secret"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/store"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/web"
)

const adminID = 1 // Huginn's number of the first user, part of every address

const (
	minPassword = 10
	maxPassword = 200
)

// someHash is compared against when there is no account, so that the answer
// takes as long as with one.
var someHash = sync.OnceValue(func() string { return secret.HashPassword("nobody has this password") })

// NeedsSetup implements web.Accounts.
func (a *App) NeedsSetup(ctx context.Context) (bool, error) {
	_, err := a.store.Admin(ctx)
	if errors.Is(err, store.ErrNotFound) {
		return true, nil
	}
	return false, err
}

// SetupTokenValid implements web.Accounts.
func (a *App) SetupTokenValid(ctx context.Context, token string) (bool, error) {
	if !a.setup.Check(token) {
		return false, nil
	}
	return a.NeedsSetup(ctx)
}

// CreateAdmin implements web.Accounts.
func (a *App) CreateAdmin(ctx context.Context, token, name, password string) (web.User, error) {
	a.creating.Lock()
	defer a.creating.Unlock()
	if ok, err := a.SetupTokenValid(ctx, token); err != nil {
		return web.User{}, err
	} else if !ok {
		return web.User{}, web.ErrNotFound
	}
	if name = strings.TrimSpace(name); name == "" {
		return web.User{}, invalid("name", "Enter a name.")
	}
	if msg := passwordProblem(password); msg != "" {
		return web.User{}, invalid("password", "%s", msg)
	}
	err := a.store.CreateAdmin(ctx, name, secret.HashPassword(password))
	if errors.Is(err, store.ErrExists) {
		return web.User{}, web.ErrNotFound
	}
	if err != nil {
		return web.User{}, err
	}
	a.setup.Use(token)
	return web.User{ID: adminID, Name: name}, nil
}

func passwordProblem(p string) string {
	switch {
	case len(p) < minPassword:
		return "Use at least 10 characters."
	case len(p) > maxPassword:
		return "Use at most 200 characters."
	}
	return ""
}

// CheckPassword implements web.Accounts.
func (a *App) CheckPassword(ctx context.Context, name, password string) (web.User, error) {
	admin, err := a.store.Admin(ctx)
	if errors.Is(err, store.ErrNotFound) {
		_, _ = secret.CheckPassword(someHash(), password)
		return web.User{}, web.ErrNotFound
	}
	if err != nil {
		return web.User{}, err
	}
	right, err := secret.CheckPassword(admin.PasswordHash, password)
	if err != nil {
		return web.User{}, err
	}
	if !secret.Equal(name, admin.Name) || !right {
		return web.User{}, web.ErrNotFound
	}
	if secret.NeedsRehash(admin.PasswordHash) {
		if err := a.store.Rehash(ctx, admin.PasswordHash, secret.HashPassword(password)); err != nil {
			a.log.Warn("the password could not be hashed anew", "error", err)
		}
	}
	return web.User{ID: adminID, Name: admin.Name}, nil
}

// ChangePassword implements web.Accounts.
func (a *App) ChangePassword(ctx context.Context, _ int64, current, next, keepSession string) error {
	admin, err := a.store.Admin(ctx)
	if err != nil {
		return known(err)
	}
	right, err := secret.CheckPassword(admin.PasswordHash, current)
	if err != nil {
		return err
	}
	if !right {
		return invalid("current", "This is not your current password.")
	}
	if msg := passwordProblem(next); msg != "" {
		return invalid("password", "%s", msg)
	}
	return known(a.store.SetPassword(ctx, secret.HashPassword(next), keepSession))
}

// ResetPassword gives the admin a new password and ends every session.
func (a *App) ResetPassword(ctx context.Context, password string) error {
	if msg := passwordProblem(password); msg != "" {
		return refuse("%s", msg)
	}
	err := a.store.SetPassword(ctx, secret.HashPassword(password), "")
	if errors.Is(err, store.ErrNotFound) {
		return refuse("There is no account yet. Start the server and open the setup link it prints.")
	}
	return err
}

// SaveSession implements web.Accounts.
func (a *App) SaveSession(ctx context.Context, hash string, _ int64, expires time.Time) error {
	return a.store.AddSession(ctx, hash, expires)
}

// SessionUser implements web.Accounts.
func (a *App) SessionUser(ctx context.Context, hash string) (web.User, error) {
	if _, err := a.store.Session(ctx, hash); err != nil {
		return web.User{}, known(err)
	}
	admin, err := a.store.Admin(ctx)
	return web.User{ID: adminID, Name: admin.Name}, known(err)
}

// DeleteSession implements web.Accounts.
func (a *App) DeleteSession(ctx context.Context, hash string) error {
	return a.store.DeleteSession(ctx, hash)
}
