// Package app joins the parts of Gwaihir: it opens the data folder, wires the
// engine to the network, the mail server and the secrets, and gives the screens
// and the command line what they ask for.
package app

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/engine"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/fetch"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/mail"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/secret"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/store"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/web"
)

// Options set up an App.
type Options struct {
	// Overrides are settings from flags and environment variables by their key.
	Overrides map[string]Override
	Log       *slog.Logger
	Version   string
}

// live is what a change of the settings replaces as a whole.
type live struct {
	config
	sender *mail.Sender
}

// App is an open data folder. It is the web.Backend of the server.
type App struct {
	dir    string
	opt    Options
	log    *slog.Logger
	store  *store.Store
	engine *engine.Engine
	client *fetch.Client
	setup  *secret.Setup

	live      atomic.Pointer[live]
	saving    sync.Mutex // one change of the settings at a time
	creating  sync.Mutex // one first admin at a time
	importing sync.Mutex // one import at a time

	keyMu sync.Mutex
	key   *secret.Box

	uploads   uploads
	counts    eventCounts
	histories runHistories

	// local is the server's own address, for links while no public one is set.
	local atomic.Pointer[string]
	// rebuilt is called when the public address has changed.
	rebuilt func()
}

var (
	_ web.Backend = (*App)(nil)
	_ Control     = (*App)(nil)
)

// Open opens a data folder. It fails if another process has it open. The
// caller must link internal/agents in.
func Open(ctx context.Context, dir string, o Options) (_ *App, err error) {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	s, err := store.Open(ctx, dir)
	if err != nil {
		return nil, err
	}
	a := &App{dir: dir, opt: o, log: o.Log, store: s, client: fetch.New(false), setup: secret.NewSetup(), rebuilt: func() {}}
	defer func() {
		if err != nil {
			_ = s.Close()
		}
	}()
	a.dropOldCopies()
	switch _, err := a.box(false); {
	case errors.Is(err, secret.ErrWrongKey):
		// Going on would seal new secrets with a key that is not this folder's.
		return nil, err
	case err != nil && !errors.Is(err, errNoSecrets):
		a.log.Error("stored credentials cannot be read", "error", err)
	}
	stored, err := s.Settings(ctx)
	if err != nil {
		return nil, err
	}
	c, err := a.load(stored)
	if err != nil {
		return nil, err
	}
	if err := a.apply(c); err != nil {
		return nil, err
	}
	a.engine = engine.New(s, engine.Options{
		Fetch: a.client.Do,
		Send: func(ctx context.Context, m agent.Mail) error {
			l := a.live.Load()
			if l.mailHost == "" {
				return errors.New("no mail server is set up; add one in Settings")
			}
			return l.sender.Send(ctx, m)
		},
		Credential: a.credential,
		BaseURL:    a.baseURL,
		Now:        func() time.Time { return time.Now().In(a.Zone()) },
		KeepRuns: func() time.Duration {
			if keep := a.live.Load().keepRuns; keep > 0 {
				return keep
			}
			return 100 * 365 * 24 * time.Hour
		},
	})
	return a, nil
}

// Close closes the data folder.
func (a *App) Close() error { return a.store.Close() }

// apply puts settings into force.
func (a *App) apply(c config) error {
	if err := a.client.Allow(c.allowed); err != nil {
		return fmt.Errorf("allowed addresses: %w", err)
	}
	s := mail.Settings{Host: c.mailHost, Port: c.mailPort, User: c.mailUser, Password: c.mailPassword,
		TLS: mail.TLSMode(c.mailSecurity), From: c.mailFrom}
	if c.mailFrom != "" {
		// Mail without a recipient goes to the owner, as in Huginn.
		s.To = []string{c.mailFrom}
	}
	a.live.Store(&live{config: c, sender: mail.New(s)})
	return nil
}

func (a *App) baseURL() string {
	if u := a.live.Load().baseURL; u != "" {
		return u
	}
	if u := a.local.Load(); u != nil {
		return *u
	}
	return ""
}

// errNoSecrets means that there is no key file yet, and no need for one.
var errNoSecrets = errors.New("no secret has been stored yet")

// box returns the key of the stored secrets, once it is known to be that of
// this database. With create it makes one, but never while the database holds
// secrets that need the old key.
func (a *App) box(create bool) (*secret.Box, error) {
	a.keyMu.Lock()
	defer a.keyMu.Unlock()
	if a.key != nil {
		return a.key, nil
	}
	b, err := secret.Load(a.dir)
	if errors.Is(err, secret.ErrNoKey) {
		ctx := context.Background()
		credentials, err2 := a.store.Credentials(ctx)
		if err2 != nil {
			return nil, err2
		}
		password, err2 := a.store.Setting(ctx, keyMailPassword)
		if err2 != nil {
			return nil, err2
		}
		switch {
		case len(credentials) > 0 || password != "":
			return nil, fmt.Errorf("%w: put it back and restart, or delete every credential and the mail password and enter them again", err)
		case !create:
			return nil, errNoSecrets
		}
		// The check value of the old key goes before the new key comes, so
		// that a stop in between cannot lock the folder.
		if err := a.store.SetSettings(ctx, map[string]string{keyCheck: ""}); err != nil {
			return nil, err
		}
		if b, err = secret.Create(a.dir); err == nil {
			a.markKey(ctx, b)
		}
	} else if err == nil {
		err = a.checkKey(context.Background(), b)
	}
	if err != nil {
		return nil, err
	}
	a.key = b
	return b, nil
}

// keyCheck is the setting that holds a known value, sealed with the key of the
// data folder. Only that key opens it.
const keyCheck = "key_check"

// wrongKey says that the key file is not that of the database.
type wrongKey string

func (e wrongKey) Error() string { return string(e) }
func (e wrongKey) Unwrap() error { return secret.ErrWrongKey }

// markKey remembers b as the key of this database. If that fails, the next
// start checks what is sealed and tries again.
func (a *App) markKey(ctx context.Context, b *secret.Box) {
	sealed := base64.StdEncoding.EncodeToString(b.Seal("setting:"+keyCheck, []byte(keyCheck)))
	if err := a.store.SetSettings(ctx, map[string]string{keyCheck: sealed}); err != nil {
		a.log.Warn("the check value of the key file could not be saved", "error", err)
	}
}

// checkKey fails with a wrongKey if b is not the key of this database. A
// database without a check value gets one if b opens all that is sealed in it.
func (a *App) checkKey(ctx context.Context, b *secret.Box) error {
	opens := func(name, text string) bool {
		sealed, err := base64.StdEncoding.DecodeString(text)
		if err == nil {
			_, err = b.Open(name, sealed)
		}
		return err == nil
	}
	file := secret.KeyFile + " in " + a.dir
	mark, err := a.store.Setting(ctx, keyCheck)
	if err != nil {
		return err
	}
	if mark != "" {
		if opens("setting:"+keyCheck, mark) {
			return nil
		}
		return wrongKey("the key file " + file + " does not belong to this database; it may be from another data folder. " +
			"Put this folder's own key file back. If it is lost, move this one out of the folder, start Gwaihir, " +
			"delete every credential and the mail password, and enter them again (see docs/backup.md)")
	}
	credentials, err := a.store.Credentials(ctx)
	if err != nil {
		return err
	}
	var shut []string
	for _, c := range credentials {
		sealed, err := a.store.Credential(ctx, c.Name)
		if err != nil {
			return err
		}
		if _, err := b.Open("credential:"+c.Name, sealed); err != nil {
			shut = append(shut, "the credential "+c.Name)
		}
	}
	password, err := a.store.Setting(ctx, keyMailPassword)
	if err != nil {
		return err
	}
	if password != "" && !opens("setting:"+keyMailPassword, password) {
		shut = append(shut, "the mail password")
	}
	if len(shut) > 0 {
		return wrongKey("the key file " + file + " does not open " + strings.Join(shut, ", ") +
			"; it may be from another data folder. Put this folder's own key file back. If it is there already, " +
			"move it out of the folder, start Gwaihir, delete what is named here, stop, and put the key file back. " +
			"If the key is lost, delete every credential and the mail password instead, and enter them again (see docs/backup.md)")
	}
	a.markKey(ctx, b)
	return nil
}

// credential reads a credential for a run.
func (a *App) credential(ctx context.Context, name string) (string, bool, error) {
	sealed, err := a.store.Credential(ctx, name)
	if errors.Is(err, store.ErrNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	box, err := a.box(false)
	if err != nil {
		return "", false, err
	}
	plain, err := box.Open("credential:"+name, sealed)
	return string(plain), err == nil, err
}

// copyPrefix starts the names of folders that hold a backup being made.
const copyPrefix = ".backup-"

// dropOldCopies removes backups that a stopped server left half done.
func (a *App) dropOldCopies() {
	old, _ := filepath.Glob(filepath.Join(a.dir, copyPrefix+"*"))
	for _, p := range old {
		if err := os.RemoveAll(p); err != nil {
			a.log.Warn("an unfinished backup could not be removed", "path", p, "error", err)
		}
	}
}

// known turns the store's "not found" into that of the screens.
func known(err error) error {
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("%w (%w)", web.ErrNotFound, err)
	}
	return err
}
