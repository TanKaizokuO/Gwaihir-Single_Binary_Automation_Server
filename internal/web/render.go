package web

import (
	"bytes"
	"compress/gzip"
	"embed"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed templates/*.html
var templateFiles embed.FS

// page is what every template gets. A handler fills in the first block; render
// adds the rest.
type page struct {
	Title   string
	Section string // the menu entry to mark: "home", "agents", "events", ...
	Status  int    // 200 if 0
	Bare    bool   // no menu: login and setup
	Wide    bool   // the page has its own scene and uses the full width: home
	Refresh int    // reload after this many seconds, for a run that is going on
	Scripts []string
	Data    any

	User    User
	Flash   *flashMessage
	Zone    string
	Version string
	Source  string
	Path    string
}

type pageTemplate struct{ t *template.Template }

// loadPages parses templates/*.html. Files that start with "_" hold shared
// pieces; every other file is a page and defines "content".
func (s *server) loadPages() map[string]*pageTemplate {
	names, err := fs.Glob(templateFiles, "templates/*.html")
	if err != nil {
		panic(err)
	}
	base := template.New("base").Funcs(s.funcs())
	var pages []string
	for _, n := range names {
		if strings.HasPrefix(path.Base(n), "_") {
			template.Must(base.ParseFS(templateFiles, n))
		} else {
			pages = append(pages, n)
		}
	}
	all := map[string]*pageTemplate{}
	for _, n := range pages {
		t := template.Must(template.Must(base.Clone()).ParseFS(templateFiles, n))
		all[strings.TrimSuffix(path.Base(n), ".html")] = &pageTemplate{t}
	}
	return all
}

var buffers = sync.Pool{New: func() any { return new(bytes.Buffer) }}

var zippers = sync.Pool{New: func() any {
	z, _ := gzip.NewWriterLevel(nil, 4)
	return z
}}

func putBuffer(b *bytes.Buffer) {
	if b.Cap() < 1<<20 {
		b.Reset()
		buffers.Put(b)
	}
}

// render writes a page. The page is complete before the first byte is sent, so
// an error can still become an error page.
func (s *server) render(w http.ResponseWriter, r *http.Request, name string, p *page) error {
	t, ok := s.pages[name]
	if !ok {
		return fmt.Errorf("no page template %q", name)
	}
	p.User = userOf(r)
	p.Flash = s.takeFlash(w, r)
	p.Zone = s.zoneName()
	p.Version = s.opts.Version
	p.Source = s.opts.SourceURL
	p.Path = r.URL.Path
	if p.Status == 0 {
		p.Status = http.StatusOK
	}

	buf := buffers.Get().(*bytes.Buffer)
	defer putBuffer(buf)
	if err := t.t.ExecuteTemplate(buf, "layout", p); err != nil {
		return fmt.Errorf("template %s: %w", name, err)
	}

	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Add("Vary", "Accept-Encoding")
	if p.Refresh > 0 {
		h.Set("Refresh", strconv.Itoa(p.Refresh))
	}
	out := buf
	if buf.Len() > 1000 && acceptsGzip(r) {
		packed := buffers.Get().(*bytes.Buffer)
		defer putBuffer(packed)
		z := zippers.Get().(*gzip.Writer)
		z.Reset(packed)
		z.Write(buf.Bytes())
		z.Close()
		zippers.Put(z)
		h.Set("Content-Encoding", "gzip")
		out = packed
	}
	h.Set("Content-Length", strconv.Itoa(out.Len()))
	if start, ok := r.Context().Value(startKey{}).(time.Time); ok {
		h.Set("Server-Timing", fmt.Sprintf("html;dur=%.2f", float64(time.Since(start).Microseconds())/1000))
	}
	w.WriteHeader(p.Status)
	if r.Method != http.MethodHead {
		w.Write(out.Bytes())
	}
	return nil
}

// funcs are the template functions. README.md lists them.
func (s *server) funcs() template.FuncMap {
	return template.FuncMap{
		"asset": s.assets.url,
		"dict":  dict,
		"list":  func(v ...any) []any { return v },

		"ago":    s.relative,
		"exact":  s.exact,
		"clock":  s.clock,
		"second": func(t time.Time) string { return t.In(s.zone()).Format("15:04:05") },
		"took":   took,
		"span":   span,
		"plural": plural,
		"number": number,
		"bytes":  sizeOf,
		"cut":    cut,
		"tag":    tagOf,
		"count":  countWord,

		"mark":       mark,
		"stateWords": s.stateWords,
		"stateMark":  stateMark,
		"runWords":   runWords,
		"runMark":    runMark,
		"trigger":    triggerWords,
		"schedule":   scheduleWords,
		"kind":       kindWords,
		"icon":       iconName,
		"matches":    matchWords,

		// For places in a drawing.
		"plus":  func(a, b int) int { return a + b },
		"minus": func(a, b int) int { return a - b },
		"half":  func(a int) int { return a / 2 },
		"part":  func(r int) int { return r * 7 / 10 }, // where a badge sits on a circle

		"tree":     tree,
		"jsonTree": jsonTree,
		"isLink":   isLink,
	}
}

// dict builds the argument of a shared piece: {{template "field" (dict "Name" "x")}}.
func dict(pairs ...any) (map[string]any, error) {
	if len(pairs)%2 != 0 {
		return nil, fmt.Errorf("dict needs pairs")
	}
	m := make(map[string]any, len(pairs)/2)
	for i := 0; i < len(pairs); i += 2 {
		k, ok := pairs[i].(string)
		if !ok {
			return nil, fmt.Errorf("dict key %v is not text", pairs[i])
		}
		m[k] = pairs[i+1]
	}
	return m, nil
}
