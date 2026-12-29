package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

// Values are written only. Nothing here reads one, and a form that failed comes
// back without it.

func (s *server) credentialList(w http.ResponseWriter, r *http.Request) error {
	rows, err := s.backend.Credentials(r.Context())
	if err != nil {
		return err
	}
	return s.render(w, r, "credentials", &page{Title: "Credentials", Section: "credentials", Data: rows})
}

func (s *server) findCredential(ctx context.Context, name string) (CredentialRow, bool, error) {
	rows, err := s.backend.Credentials(ctx)
	if err != nil {
		return CredentialRow{}, false, err
	}
	for _, c := range rows {
		if c.Name == name {
			return c, true, nil
		}
	}
	return CredentialRow{}, false, nil
}

type credentialView struct {
	Name   string
	Fixed  bool // the name came with the link
	Exists bool // there is a value to replace
	UsedBy []Ref
	Errors fieldErrors
}

func (s *server) showCredential(w http.ResponseWriter, r *http.Request, status int, v credentialView) error {
	c, found, err := s.findCredential(r.Context(), v.Name)
	if err != nil {
		return err
	}
	v.Exists, v.UsedBy = found && !c.Missing, c.UsedBy
	title := "New credential"
	switch {
	case v.Exists:
		title = "Replace a credential"
	case v.Fixed:
		title = "Set a credential"
	}
	return s.render(w, r, "credential_form", &page{Title: title, Section: "credentials", Status: status, Data: v})
}

func (s *server) credentialPage(w http.ResponseWriter, r *http.Request) error {
	name := r.URL.Query().Get("name")
	return s.showCredential(w, r, http.StatusOK, credentialView{Name: name, Fixed: name != ""})
}

func (s *server) credentialSave(w http.ResponseWriter, r *http.Request) error {
	if err := r.ParseForm(); err != nil {
		return formError(err)
	}
	v := credentialView{Name: strings.TrimSpace(r.PostForm.Get("name")), Fixed: r.PostForm.Get("fixed") != ""}
	value := r.PostForm.Get("value")
	v.Errors = fieldErrors{}
	if v.Name == "" {
		v.Errors["name"] = "Enter a name."
	}
	if value == "" {
		v.Errors["value"] = "Enter a value."
	}
	if len(v.Errors) == 0 {
		err := s.backend.SetCredential(r.Context(), v.Name, value)
		problems, invalid := asForm(err)
		if !invalid {
			if err != nil {
				return err
			}
			return s.done(w, r, "/credentials", "“"+v.Name+"” saved.")
		}
		v.Errors = problems
	}
	return s.showCredential(w, r, http.StatusUnprocessableEntity, v)
}

func (s *server) credentialDeletePage(w http.ResponseWriter, r *http.Request) error {
	c, found, err := s.findCredential(r.Context(), r.URL.Query().Get("name"))
	if err != nil {
		return err
	}
	if !found || c.Missing {
		return ErrNotFound
	}
	text := []string{"No agent uses it. This cannot be undone."}
	if len(c.UsedBy) > 0 {
		names := make([]string, 0, 6)
		for i, a := range c.UsedBy {
			if i == 5 {
				names = append(names, number(len(c.UsedBy)-5)+" more")
				break
			}
			names = append(names, a.Name)
		}
		text = []string{
			"These agents use it and will not work until it is set again: " + strings.Join(names, ", ") + ".",
			"The value cannot be read back, so you need to have it somewhere else.",
		}
	}
	return s.confirm(w, r, "credentials", confirmView{
		Heading: "Delete “" + c.Name + "”?", Text: text,
		Action: "/credentials/delete?name=" + url.QueryEscape(c.Name), Label: "Delete credential", Back: "/credentials",
	})
}

func (s *server) credentialDelete(w http.ResponseWriter, r *http.Request) error {
	name := r.URL.Query().Get("name")
	err := s.backend.DeleteCredential(r.Context(), name)
	var refused *UserError
	if errors.As(err, &refused) {
		s.flash(w, r, flashError, refused.Message)
		return s.done(w, r, "/credentials", "")
	}
	if err != nil {
		return err
	}
	return s.done(w, r, "/credentials", "“"+name+"” deleted.")
}
