package app

import (
	"cmp"
	"context"
	"io"
	"net/mail"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/web"
)

func (a *App) now() time.Time { return time.Now().In(a.Zone()) }

// ---- Credentials ----

// Credentials implements web.Credentials.
func (a *App) Credentials(ctx context.Context) ([]web.CredentialRow, error) {
	have, err := a.store.Credentials(ctx)
	if err != nil {
		return nil, err
	}
	missing, err := a.store.MissingCredentials(ctx)
	if err != nil {
		return nil, err
	}
	var out []web.CredentialRow
	for _, c := range have {
		out = append(out, web.CredentialRow{Name: c.Name, Updated: c.UpdatedAt, UsedBy: refs(c.UsedBy)})
	}
	for name, users := range missing {
		out = append(out, web.CredentialRow{Name: name, UsedBy: refs(users), Missing: true})
	}
	slices.SortFunc(out, func(x, y web.CredentialRow) int {
		return cmp.Or(strings.Compare(strings.ToLower(x.Name), strings.ToLower(y.Name)), strings.Compare(x.Name, y.Name))
	})
	return out, nil
}

var credentialName = regexp.MustCompile(`^[\pL\pN_][\pL\pN_.-]*$`)

// SetCredential implements web.Credentials.
func (a *App) SetCredential(ctx context.Context, name, text string) error {
	name = strings.TrimSpace(name)
	switch {
	case name == "":
		return invalid("name", "Enter a name.")
	case !credentialName.MatchString(name) || len(name) > 200:
		return invalid("name", "Use only letters, digits, underscores, dots and dashes.")
	case text == "":
		return invalid("value", "Enter a value.")
	}
	box, err := a.box(true)
	if err != nil {
		return refuse("%s", sentence(err))
	}
	return a.store.SetCredential(ctx, name, box.Seal("credential:"+name, []byte(text)))
}

// DeleteCredential implements web.Credentials.
func (a *App) DeleteCredential(ctx context.Context, name string) error {
	return known(a.store.DeleteCredential(ctx, name))
}

// ---- Settings ----

// Settings implements web.Settings.
func (a *App) Settings(ctx context.Context) (web.SettingsView, error) {
	c := a.live.Load()
	v := web.SettingsView{
		Mail: web.MailSettings{Host: c.mailHost, Port: c.mailPort, Security: c.mailSecurity, User: c.mailUser,
			HasPassword: c.mailPassword != "", From: c.mailFrom},
		Zone: c.zone, BaseURL: c.baseURL, AllowedAddresses: slices.Clone(c.allowed),
		KeepRuns: c.keepRuns, KeepEvents: c.keepEvents, Fixed: map[string]string{},
	}
	if !v.Mail.HasPassword {
		// One that cannot be opened is still there, and can be removed.
		text, err := a.store.Setting(ctx, keyMailPassword)
		if err != nil {
			return v, err
		}
		v.Mail.HasPassword = text != ""
	}
	for key, o := range a.opt.Overrides {
		v.Fixed[key] = o.From
	}
	return v, nil
}

// SaveSettings implements web.Settings. Everything takes effect at once.
func (a *App) SaveSettings(ctx context.Context, f web.SettingsForm) error {
	a.saving.Lock()
	defer a.saving.Unlock()
	port := ""
	if f.Mail.Port != 0 {
		port = strconv.Itoa(f.Mail.Port)
	}
	texts := map[string]string{
		keyZone: f.Zone, keyBaseURL: f.BaseURL, keyAllowed: strings.Join(f.AllowedAddresses, "\n"),
		keyKeepRuns: spanText(f.KeepRuns), keyKeepEvents: spanText(f.KeepEvents),
		keyMailHost: f.Mail.Host, keyMailPort: port, keyMailSecurity: f.Mail.Security,
		keyMailUser: f.Mail.User, keyMailFrom: f.Mail.From,
	}
	old := a.live.Load().config
	next := old
	stored := map[string]string{}
	var problems []agent.Problem
	for _, key := range SettingKeys {
		text, ok := texts[key]
		if _, fixed := a.opt.Overrides[key]; fixed || !ok {
			continue
		}
		if err := next.set(key, text); err != nil {
			problems = append(problems, agent.Problem{Field: key, Message: sentence(err)})
		}
		stored[key] = strings.TrimSpace(text)
	}
	if len(problems) > 0 {
		return &web.FormError{Problems: problems}
	}
	if _, fixed := a.opt.Overrides[keyMailPassword]; !fixed {
		switch {
		case f.MailPassword != "":
			sealed, err := a.sealText(keyMailPassword, f.MailPassword)
			if err != nil {
				return invalid(keyMailPassword, "%s", sentence(err))
			}
			next.mailPassword, stored[keyMailPassword] = f.MailPassword, sealed
		case f.DropPassword:
			next.mailPassword, stored[keyMailPassword] = "", ""
		}
	}
	if err := a.store.SetSettings(ctx, stored); err != nil {
		return err
	}
	if err := a.apply(next); err != nil {
		return err
	}
	if next.location.String() != old.location.String() {
		if err := a.engine.ResetSchedules(context.WithoutCancel(ctx)); err != nil {
			return err
		}
	}
	if next.baseURL != old.baseURL {
		a.rebuilt()
	}
	a.log.Info("settings changed")
	return nil
}

// spanText is what parseSpan reads. Zero is written out: no text would mean
// the default.
func spanText(d time.Duration) string {
	if d == 0 {
		return "0"
	}
	return d.String()
}

// SendTestMail implements web.Settings.
func (a *App) SendTestMail(ctx context.Context, to string) error {
	l := a.live.Load()
	if l.mailHost == "" {
		return refuse("No mail server is set. Enter one and save first.")
	}
	to = strings.TrimSpace(to)
	if _, err := mail.ParseAddress(to); err != nil {
		return refuse("“%s” is not an email address.", to)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	err := l.sender.Send(ctx, agent.Mail{To: []string{to}, Subject: "Test message from Gwaihir",
		Text: "This is a test. If you can read it, Gwaihir can send mail.\n"})
	if err != nil {
		return refuse("The message was not sent: %s", err)
	}
	return nil
}

// Backup implements web.Settings. The copy is made in the data folder first,
// so that a slow reader does not hold the database up.
func (a *App) Backup(ctx context.Context, w io.Writer) error {
	dir, err := os.MkdirTemp(a.dir, copyPrefix)
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, "copy.db")
	if err := a.store.Backup(ctx, path); err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	_, err = io.Copy(w, f)
	return err
}
