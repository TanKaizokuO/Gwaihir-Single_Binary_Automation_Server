package web

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	day     = 24 * time.Hour
	maxDays = 36500
)

// The form's field names. They are also the keys of SettingsView.Fixed and the
// fields of a *FormError from SaveSettings.
var settingFields = []string{
	"zone", "base_url", "allowed_addresses", "keep_runs", "keep_events",
	"mail_host", "mail_port", "mail_security", "mail_user", "mail_password", "mail_from",
}

var mailSecurities = []Schedule{{"starttls", "STARTTLS (usually port 587)"}, {"tls", "TLS (usually port 465)"}, {"none", "None: not encrypted"}}

// settingsView holds the form as typed, so that a refused one comes back whole.
type settingsView struct {
	Values      map[string]string
	HasPassword bool
	Drop        bool
	Fixed       map[string]string
	Errors      fieldErrors
	Password    fieldErrors // of the password form
	TestTo      string
	TestError   string
	Securities  []Schedule
	Min         int
}

func days(d time.Duration) string {
	return strconv.Itoa(int((d + day - 1) / day))
}

func settingsForm(v SettingsView) settingsView {
	port := ""
	if v.Mail.Port != 0 {
		port = strconv.Itoa(v.Mail.Port)
	}
	security := v.Mail.Security
	if security == "" {
		security = "starttls"
	}
	return settingsView{
		Values: map[string]string{
			"zone": v.Zone, "base_url": v.BaseURL, "allowed_addresses": strings.Join(v.AllowedAddresses, "\n"),
			"keep_runs": days(v.KeepRuns), "keep_events": days(v.KeepEvents),
			"mail_host": v.Mail.Host, "mail_port": port, "mail_security": security,
			"mail_user": v.Mail.User, "mail_password": "", "mail_from": v.Mail.From,
		},
		HasPassword: v.Mail.HasPassword,
		Fixed:       v.Fixed,
	}
}

func (s *server) showSettings(w http.ResponseWriter, r *http.Request, status int, v settingsView) error {
	v.Securities, v.Min = mailSecurities, minPassword
	return s.render(w, r, "settings", &page{Title: "Settings", Section: "settings", Status: status, Data: v})
}

func (s *server) currentSettings(r *http.Request) (settingsView, error) {
	now, err := s.backend.Settings(r.Context())
	return settingsForm(now), err
}

func (s *server) settingsShow(w http.ResponseWriter, r *http.Request) error {
	v, err := s.currentSettings(r)
	if err != nil {
		return err
	}
	return s.showSettings(w, r, http.StatusOK, v)
}

// readSettings puts the typed values into f and reports what is wrong. Fields
// that a flag or the environment sets keep their value.
func readSettings(r *http.Request, f *SettingsForm, v *settingsView) {
	for _, name := range settingFields {
		if v.Fixed[name] == "" {
			v.Values[name] = strings.TrimSpace(r.PostForm.Get(name))
		}
	}
	free := func(name string) bool { return v.Fixed[name] == "" }
	bad := func(name, text string) { v.Errors[name] = text }

	if free("zone") {
		f.Zone = v.Values["zone"]
		if _, err := time.LoadLocation(f.Zone); err != nil {
			bad("zone", "This time zone is not known. Write it like Europe/Vienna, or leave it empty.")
		}
	}
	if free("base_url") {
		f.BaseURL = strings.TrimRight(v.Values["base_url"], "/")
		if f.BaseURL != "" {
			u, err := url.Parse(f.BaseURL)
			if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
				bad("base_url", "Write an address like https://gwaihir.example.com, or leave it empty.")
			}
		}
	}
	if free("allowed_addresses") {
		f.AllowedAddresses = strings.FieldsFunc(v.Values["allowed_addresses"], func(c rune) bool {
			return c == '\n' || c == '\r' || c == ',' || c == ' ' || c == '\t'
		})
	}
	keep := func(name string, was time.Duration, to *time.Duration) {
		if !free(name) || v.Values[name] == days(was) {
			return // unchanged, also when it is not a whole number of days
		}
		n, err := strconv.Atoi(v.Values[name])
		if err != nil || n < 0 || n > maxDays {
			bad(name, "Enter a number of days, or 0 to keep them for ever.")
			return
		}
		*to = time.Duration(n) * day
	}
	keep("keep_runs", f.KeepRuns, &f.KeepRuns)
	keep("keep_events", f.KeepEvents, &f.KeepEvents)

	if free("mail_host") {
		f.Mail.Host = v.Values["mail_host"]
	}
	if free("mail_port") {
		f.Mail.Port = 0
		if p := v.Values["mail_port"]; p != "" {
			n, err := strconv.Atoi(p)
			if err != nil || n < 1 || n > 65535 {
				bad("mail_port", "A port is a number from 1 to 65535.")
			}
			f.Mail.Port = n
		}
	}
	if free("mail_security") {
		f.Mail.Security = v.Values["mail_security"]
		if f.Mail.Security != "tls" && f.Mail.Security != "starttls" && f.Mail.Security != "none" {
			bad("mail_security", "Choose one of the three.")
		}
	}
	if free("mail_user") {
		f.Mail.User = v.Values["mail_user"]
	}
	if free("mail_from") {
		f.Mail.From = v.Values["mail_from"]
	}
	if free("mail_password") {
		f.MailPassword = r.PostForm.Get("mail_password")
		f.DropPassword = r.PostForm.Get("drop_password") != ""
		v.Drop = f.DropPassword
	}
	v.Values["mail_password"] = "" // never sent back
}

func (s *server) settingsSave(w http.ResponseWriter, r *http.Request) error {
	if err := r.ParseForm(); err != nil {
		return formError(err)
	}
	now, err := s.backend.Settings(r.Context())
	if err != nil {
		return err
	}
	v := settingsForm(now)
	v.Errors = fieldErrors{}
	f := SettingsForm{SettingsView: now}
	readSettings(r, &f, &v)
	if len(v.Errors) == 0 {
		err := s.backend.SaveSettings(r.Context(), f)
		problems, invalid := asForm(err)
		if !invalid {
			if err != nil {
				return err
			}
			return s.done(w, r, "/settings", "Settings saved.")
		}
		// A problem with no field of its own goes above the form.
		known := map[string]bool{}
		for _, name := range settingFields {
			known[name] = true
		}
		for field, text := range problems {
			if !known[field] {
				field = ""
			}
			v.Errors[field] = text
		}
	}
	return s.showSettings(w, r, http.StatusUnprocessableEntity, v)
}

func (s *server) settingsTestMail(w http.ResponseWriter, r *http.Request) error {
	if err := r.ParseForm(); err != nil {
		return formError(err)
	}
	to := strings.TrimSpace(r.PostForm.Get("to"))
	problem := ""
	if to == "" {
		problem = "Enter the address to send the test to."
	} else {
		err := s.backend.SendTestMail(r.Context(), to)
		var refused *UserError
		switch {
		case errors.As(err, &refused):
			problem = refused.Message
		case err != nil:
			return err
		default:
			return s.done(w, r, "/settings", "Test mail sent to "+to+".")
		}
	}
	v, err := s.currentSettings(r)
	if err != nil {
		return err
	}
	v.TestTo, v.TestError = to, problem
	return s.showSettings(w, r, http.StatusUnprocessableEntity, v)
}

func (s *server) settingsPassword(w http.ResponseWriter, r *http.Request) error {
	if err := r.ParseForm(); err != nil {
		return formError(err)
	}
	current, next := r.PostForm.Get("current"), r.PostForm.Get("password")
	problems := fieldErrors{}
	if msg := passwordProblem(next); msg != "" {
		problems["password"] = msg
	} else if next != r.PostForm.Get("repeat") {
		problems["repeat"] = "The two passwords are not the same."
	}
	if current == "" || len(current) > maxPassword {
		problems["current"] = "Enter your current password."
	}
	// Checking the old password is as costly as a sign-in, and as limited.
	key := "password " + s.remote(r)
	if len(problems) == 0 {
		if _, ok := s.logins.take(key); !ok {
			problems["current"] = "Too many attempts. Wait a minute and try again."
		}
	}
	if len(problems) == 0 {
		select {
		case s.hashing <- struct{}{}:
			defer func() { <-s.hashing }()
		case <-r.Context().Done():
			return r.Context().Err()
		}
		err := s.backend.ChangePassword(r.Context(), userOf(r).ID, current, next, sessionHash(r))
		refused, invalid := asForm(err)
		if !invalid {
			if err != nil {
				return err
			}
			s.logins.forget(key)
			return s.done(w, r, "/settings", "Password changed. Other sessions are signed out.")
		}
		problems = refused
	}
	v, err := s.currentSettings(r)
	if err != nil {
		return err
	}
	v.Password = problems
	return s.showSettings(w, r, http.StatusUnprocessableEntity, v)
}

// download sets the headers with the first byte, so that a failure before it
// can still become an error page.
type download struct {
	w     http.ResponseWriter
	name  string
	begun bool
}

func (d *download) Write(p []byte) (int, error) {
	if !d.begun {
		d.begun = true
		attach(d.w, "application/octet-stream", d.name)
	}
	return d.w.Write(p)
}

// settingsBackup is a POST so that no browser fetches it ahead of a click.
func (s *server) settingsBackup(w http.ResponseWriter, r *http.Request) error {
	d := &download{w: w, name: "gwaihir-backup-" + time.Now().In(s.zone()).Format("2006-01-02") + ".db"}
	if err := s.backend.Backup(r.Context(), d); err != nil {
		if !d.begun {
			return err
		}
		s.log.Error("backup broke off", "error", err)
		panic(http.ErrAbortHandler) // so that the browser sees a failed download
	}
	return nil
}
