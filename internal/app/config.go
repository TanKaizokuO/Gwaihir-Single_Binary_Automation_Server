package app

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/mail"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/engine"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/fetch"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/web"
)

// The settings. The same names are used in the database, for the fields of the
// Settings screen and, in capitals after GWAIHIR_, for environment variables.
const (
	keyZone         = "zone"
	keyBaseURL      = "base_url"
	keyAllowed      = "allowed_addresses"
	keyKeepRuns     = "keep_runs"
	keyKeepEvents   = "keep_events"
	keyMailHost     = "mail_host"
	keyMailPort     = "mail_port"
	keyMailSecurity = "mail_security"
	keyMailUser     = "mail_user"
	keyMailPassword = "mail_password"
	keyMailFrom     = "mail_from"
)

// SettingKeys are all settings.
var SettingKeys = []string{keyZone, keyBaseURL, keyAllowed, keyKeepRuns, keyKeepEvents,
	keyMailHost, keyMailPort, keyMailSecurity, keyMailUser, keyMailPassword, keyMailFrom}

// Override is a setting from a flag or an environment variable. It wins over
// the Settings screen.
type Override struct {
	Value string
	// From names the flag or variable, for the screen.
	From string
}

// config is every setting in its final form.
type config struct {
	zone       string
	location   *time.Location
	baseURL    string
	allowed    []string
	keepRuns   time.Duration // 0 is forever
	keepEvents time.Duration // 0 is forever

	mailHost, mailSecurity, mailUser, mailPassword, mailFrom string
	mailPort                                                 int
}

func defaults() config {
	return config{location: time.Local, keepRuns: engine.KeepRuns}
}

// set reads one setting from its text. The mail password is given in the clear.
func (c *config) set(key, text string) error {
	text = strings.TrimSpace(text)
	var err error
	switch key {
	case keyZone:
		location := time.Local
		if text != "" {
			if location, err = time.LoadLocation(text); err != nil {
				return errors.New("this time zone is not known; write it like Europe/Vienna")
			}
		}
		c.zone, c.location = text, location
	case keyBaseURL:
		text = strings.TrimRight(text, "/")
		if text != "" {
			u, err := url.Parse(text)
			if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" {
				return errors.New("write the address like https://gwaihir.example.com, without a path")
			}
		}
		c.baseURL = text
	case keyAllowed:
		list := splitList(text)
		if err := fetch.New(false).Allow(list); err != nil {
			return err
		}
		c.allowed = list
	case keyKeepRuns:
		c.keepRuns, err = parseSpan(text)
	case keyKeepEvents:
		c.keepEvents, err = parseSpan(text)
	case keyMailHost:
		if strings.ContainsAny(text, " /:@") && !strings.Contains(text, "::") {
			return errors.New("write only the server's name, such as mail.example.com")
		}
		c.mailHost = text
	case keyMailPort:
		c.mailPort = 0
		if text != "" {
			if c.mailPort, err = strconv.Atoi(text); err != nil || c.mailPort < 0 || c.mailPort > 65535 {
				return errors.New("a port is a number from 1 to 65535")
			}
		}
	case keyMailSecurity:
		if !slices.Contains([]string{"", "tls", "starttls", "none"}, text) {
			return errors.New("choose tls, starttls or none")
		}
		c.mailSecurity = text
	case keyMailUser:
		c.mailUser = text
	case keyMailPassword:
		c.mailPassword = text
	case keyMailFrom:
		if text != "" {
			if _, err := mail.ParseAddress(text); err != nil {
				return errors.New("this is not an email address")
			}
		}
		c.mailFrom = text
	default:
		return fmt.Errorf("there is no setting %q", key)
	}
	return err
}

func splitList(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\r' || r == '\t' })
}

// parseSpan reads "30d", "12h" or "0" for forever.
func parseSpan(text string) (time.Duration, error) {
	if text == "" || text == "0" {
		return 0, nil
	}
	bad := errors.New("write a time like 30d or 12h, or 0 for forever")
	var d time.Duration
	if days, ok := strings.CutSuffix(text, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil || n > 100_000 {
			return 0, bad
		}
		d = time.Duration(n) * 24 * time.Hour
	} else {
		var err error
		if d, err = time.ParseDuration(text); err != nil {
			return 0, bad
		}
	}
	if d < 0 {
		return 0, bad
	}
	return d, nil
}

// load works out the settings from the database and the overrides. A stored
// value that cannot be read is skipped with a warning; an override is an error.
func (a *App) load(stored map[string]string) (config, error) {
	c := defaults()
	for _, key := range SettingKeys {
		if o, ok := a.opt.Overrides[key]; ok {
			if err := c.set(key, o.Value); err != nil {
				return c, fmt.Errorf("%s: %w", o.From, err)
			}
			continue
		}
		text, ok := stored[key]
		if !ok {
			continue
		}
		if key == keyMailPassword {
			plain, err := a.unsealText(key, text)
			if err != nil {
				a.log.Error("the mail password cannot be read; enter it again in Settings", "error", err)
				continue
			}
			c.mailPassword = plain // as typed, spaces included
			continue
		}
		if err := c.set(key, text); err != nil {
			a.log.Error("a stored setting cannot be read and is ignored", "setting", key, "error", err)
		}
	}
	return c, nil
}

func (a *App) sealText(name, plain string) (string, error) {
	box, err := a.box(true)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(box.Seal("setting:"+name, []byte(plain))), nil
}

func (a *App) unsealText(name, text string) (string, error) {
	box, err := a.box(false)
	if err != nil {
		return "", err
	}
	sealed, err := base64.StdEncoding.DecodeString(text)
	if err != nil {
		return "", err
	}
	plain, err := box.Open("setting:"+name, sealed)
	return string(plain), err
}

func invalid(field, format string, args ...any) error {
	return &web.FormError{Problems: []agent.Problem{{Field: field, Message: fmt.Sprintf(format, args...)}}}
}

func refuse(format string, args ...any) error {
	return &web.UserError{Message: fmt.Sprintf(format, args...)}
}

// sentence makes an error's text fit for a form.
func sentence(err error) string {
	text := err.Error()
	if text == "" {
		return text
	}
	return strings.ToUpper(text[:1]) + strings.TrimSuffix(text[1:], ".") + "."
}
