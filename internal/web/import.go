package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	maxImport  = 5 << 20
	importWait = 10 * time.Second
	sidePrefix = "side:" // form field of the choice for one agent, then its guid
	// fieldPrefix starts the choice for one field: then the escaped guid, a
	// colon and the field.
	fieldPrefix = "field:"
	importLimit = "A scenario may be 5 MB at most."
)

type importView struct {
	URL, Text string
	Error     string
}

func (s *server) showImport(w http.ResponseWriter, r *http.Request, status int, v importView) error {
	return s.render(w, r, "import", &page{Title: "Import a scenario", Section: "scenarios", Status: status, Data: v})
}

func (s *server) importPage(w http.ResponseWriter, r *http.Request) error {
	return s.showImport(w, r, http.StatusOK, importView{})
}

// reportAgent is one agent of the report with what the page shows about it.
type reportAgent struct {
	ImportAgent
	Mark, Words, KindName string
	Fields                []reportField
}

// reportField is one difference and the name of its choice in the form.
type reportField struct {
	Change
	Input string
}

type reportView struct {
	R         ImportReport
	Summary   string
	Agents    []reportAgent
	Missing   []string // credentials to add
	Scheduled bool
	Addresses bool // some addresses will change
}

var verdicts = []struct {
	v                      Verdict
	mark, words, one, many string
}{
	{ImportWorks, "ok", "Works", "works", "work"},
	{ImportChanged, "active", "Changed", "changed", "changed"},
	{ImportNeedsYou, "warn", "Needs you", "needs you", "need you"},
	{ImportUnsupported, "bad", "Not supported", "not supported", "not supported"},
}

func newReportView(r ImportReport) reportView {
	v := reportView{R: r}
	count := map[Verdict]int{}
	existing := 0
	for _, a := range r.Agents {
		x := reportAgent{ImportAgent: a, Mark: "wait", Words: string(a.Verdict)}
		x.Type = strings.TrimPrefix(a.Type, "Agents::")
		x.KindName = kindWords(x.Type)
		for _, d := range verdicts {
			if d.v == a.Verdict {
				x.Mark, x.Words = d.mark, d.words
			}
		}
		count[a.Verdict]++
		if a.Existing.ID != 0 {
			existing++
		}
		for _, d := range a.Differences {
			x.Fields = append(x.Fields, reportField{d, fieldPrefix + url.QueryEscape(a.GUID) + ":" + d.Field})
		}
		if x.Type == "WebhookAgent" || x.Type == "DataOutputAgent" {
			v.Addresses = true
		}
		v.Agents = append(v.Agents, x)
	}
	var parts []string
	for _, d := range verdicts {
		switch n := count[d.v]; {
		case n == 1:
			parts = append(parts, "1 "+d.one)
		case n > 1:
			parts = append(parts, number(n)+" "+d.many)
		}
	}
	v.Summary = plural(len(r.Agents), "agent")
	if len(parts) > 0 {
		v.Summary += ": " + strings.Join(parts, ", ")
	}
	v.Summary += "."
	switch {
	case existing == 1:
		v.Summary += " 1 of them is here already."
	case existing > 1:
		v.Summary += " " + number(existing) + " of them are here already."
	}
	for _, c := range r.Credentials {
		if !c.Exists {
			v.Missing = append(v.Missing, c.Name)
		}
	}
	return v
}

// importSource reads the one thing that was given: a file, text or an address.
// A *UserError says what is wrong.
func importSource(r *http.Request, v *importView) (ImportSource, error) {
	var src ImportSource
	v.URL = strings.TrimSpace(r.PostFormValue("url"))
	v.Text = r.PostFormValue("text")
	given := 0
	if v.URL != "" {
		given++
		src.URL = v.URL
	}
	if strings.TrimSpace(v.Text) != "" {
		given++
		src.JSON = []byte(v.Text)
	}
	file, head, err := r.FormFile("file")
	switch {
	case err == nil:
		defer file.Close()
		given++
		if head.Size > maxImport {
			return src, &UserError{Message: importLimit}
		}
		data, err := io.ReadAll(file)
		if err != nil {
			return src, err
		}
		src.JSON = data
	case !errors.Is(err, http.ErrMissingFile) && !errors.Is(err, http.ErrNotMultipart):
		return src, errBadInput
	}
	switch {
	case given == 0:
		return src, &UserError{Message: "Choose a file, paste the text, or give an address."}
	case given > 1:
		return src, &UserError{Message: "Give only one of the three: a file, the text or an address."}
	case len(src.JSON) > maxImport:
		return src, &UserError{Message: importLimit}
	case src.URL != "" && !strings.HasPrefix(src.URL, "http://") && !strings.HasPrefix(src.URL, "https://"):
		return src, &UserError{Message: "An address starts with http:// or https://."}
	}
	return src, nil
}

// importCheck makes the report. Nothing changes.
func (s *server) importCheck(w http.ResponseWriter, r *http.Request) error {
	// All in memory: the request is already limited to maxForm.
	// First, because ParseMultipartForm hides that a URL-encoded body is too
	// large behind "not multipart".
	if err := r.ParseForm(); err != nil {
		return formError(err)
	}
	err := r.ParseMultipartForm(maxForm)
	if errors.Is(err, http.ErrNotMultipart) {
		// Bodies of other kinds are not read at all; a large one is still
		// too large.
		_, err = io.Copy(io.Discard, r.Body)
	}
	if err != nil {
		return formError(err)
	}
	var v importView
	refuse := func(text string) error {
		v.Error = text
		return s.showImport(w, r, http.StatusUnprocessableEntity, v)
	}
	src, err := importSource(r, &v)
	var refused *UserError
	if errors.As(err, &refused) {
		return refuse(refused.Message)
	}
	if err != nil {
		return err
	}
	ctx := r.Context()
	if src.URL != "" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, importWait)
		defer cancel()
	}
	report, err := s.backend.CheckImport(ctx, src)
	var invalid *FormError
	switch {
	case errors.As(err, &invalid):
		return refuse(invalid.Error())
	case errors.As(err, &refused):
		return refuse(refused.Message)
	case errors.Is(err, context.DeadlineExceeded) && r.Context().Err() == nil:
		return refuse("The address did not answer within 10 seconds.")
	case err != nil:
		return err
	}
	return s.render(w, r, "import_report", &page{Title: "Import report", Section: "scenarios", Data: newReportView(report)})
}

type newAddressLine struct {
	Agent Ref
	URL   string
}

type importResultView struct {
	ImportResult
	Started bool
	New     []newAddressLine
}

// publicURL is the full form of a path that outside systems call.
func (s *server) publicURL(r *http.Request, p string) string {
	if s.opts.BaseURL != "" {
		return strings.TrimSuffix(s.opts.BaseURL, "/") + p
	}
	scheme := "http://"
	if s.secure(r) {
		scheme = "https://"
	}
	return scheme + r.Host + p
}

// importSides reads which side wins. The choice for a whole agent, "here" or
// "file", goes before those for its fields.
func importSides(form url.Values) (keep []string, fields map[string][]string) {
	fields = map[string][]string{}
	for name := range form {
		rest, ok := strings.CutPrefix(name, fieldPrefix)
		if !ok || form.Get(name) != "here" {
			continue
		}
		escaped, field, ok := strings.Cut(rest, ":")
		guid, err := url.QueryUnescape(escaped)
		if ok && err == nil {
			fields[guid] = append(fields[guid], field)
		}
	}
	for name := range form {
		guid, ok := strings.CutPrefix(name, sidePrefix)
		if !ok {
			continue
		}
		switch form.Get(name) {
		case "here":
			keep = append(keep, guid)
			delete(fields, guid)
		case "file":
			delete(fields, guid)
		}
	}
	return keep, fields
}

// importApply confirms a report. The browser sends back only the token, the
// choices and whether to start: the file stays with the backend.
func (s *server) importApply(w http.ResponseWriter, r *http.Request) error {
	if err := r.ParseForm(); err != nil {
		return formError(err)
	}
	c := ImportChoice{Token: r.PostForm.Get("token"), Start: r.PostForm.Get("start") != ""}
	c.Keep, c.KeepFields = importSides(r.PostForm)
	res, err := s.backend.ApplyImport(r.Context(), c)
	if errors.Is(err, ErrNotFound) {
		return s.showImport(w, r, http.StatusNotFound, importView{
			Error: "That report has expired or was used already. Nothing was changed now. Give the file again.",
		})
	}
	var refused *UserError
	if errors.As(err, &refused) {
		return s.showImport(w, r, http.StatusConflict, importView{Error: refused.Message})
	}
	if err != nil {
		return err
	}
	v := importResultView{ImportResult: res, Started: c.Start}
	for _, a := range res.Addresses {
		v.New = append(v.New, newAddressLine{a.Agent, s.publicURL(r, a.Path)})
	}
	return s.render(w, r, "import_result", &page{Title: "Imported", Section: "scenarios", Data: v})
}
