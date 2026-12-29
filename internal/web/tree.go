package web

import (
	"html/template"
	"strconv"
	"strings"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

// Limits of one tree, so that a huge payload cannot make a huge page.
const (
	treeNodes  = 2000
	treeText   = 20000 // bytes of one text
	treeFold   = 400   // longer text is folded
	treeOpen   = 2     // levels that start open
	treeLevels = 40
)

// tree draws a decoded JSON value as nested lists. It writes HTML itself,
// because a recursive template is slow; every piece of data goes through
// esc.
func tree(v any) template.HTML {
	w := treeWriter{left: treeNodes}
	switch x := v.(type) {
	case nil:
		return `<p class="none">Empty</p>`
	case *value.Map:
		if x.Len() == 0 {
			return `<p class="none">Empty</p>`
		}
		w.object(x, 0)
	case []any:
		if len(x) == 0 {
			return `<p class="none">Empty</p>`
		}
		w.list(x, 0)
	default:
		w.scalar(v)
	}
	return template.HTML(w.b.String())
}

// jsonTree draws JSON text, or shows the text itself if it cannot be read.
func jsonTree(src string) template.HTML {
	if strings.TrimSpace(src) == "" {
		return tree(nil)
	}
	v, err := value.Decode([]byte(src))
	if err != nil {
		return template.HTML(`<pre>` + esc(cut(src, treeText)) + `</pre>`)
	}
	return tree(v)
}

func esc(s string) string { return template.HTMLEscapeString(s) }

type treeWriter struct {
	b    strings.Builder
	left int
}

func (w *treeWriter) object(m *value.Map, depth int) {
	w.b.WriteString(`<ul class="tree">`)
	for i, k := range m.Keys() {
		if w.left <= 0 {
			w.more(m.Len() - i)
			break
		}
		w.entry(k, m.Get(k), depth)
	}
	w.b.WriteString(`</ul>`)
}

func (w *treeWriter) list(a []any, depth int) {
	w.b.WriteString(`<ul class="tree">`)
	for i, v := range a {
		if w.left <= 0 {
			w.more(len(a) - i)
			break
		}
		w.entry(strconv.Itoa(i+1), v, depth)
	}
	w.b.WriteString(`</ul>`)
}

func (w *treeWriter) more(n int) {
	w.b.WriteString(`<li class="none">` + number(n) + ` more not shown</li>`)
}

func (w *treeWriter) entry(key string, v any, depth int) {
	w.left--
	size, inner := "", func() {}
	switch x := v.(type) {
	case *value.Map:
		if x.Len() > 0 {
			size, inner = plural(x.Len(), "field"), func() { w.object(x, depth+1) }
		}
	case []any:
		if len(x) > 0 {
			size, inner = plural(len(x), "item"), func() { w.list(x, depth+1) }
		}
	}
	w.b.WriteString(`<li>`)
	key = `<span class="key">` + esc(key) + `</span>`
	switch {
	case size == "":
		w.b.WriteString(key + ` `)
		w.scalar(v)
	case depth >= treeLevels:
		w.b.WriteString(key + ` <span class="none">` + size + `, nested too deep to show</span>`)
	default:
		w.b.WriteString(`<details`)
		if depth < treeOpen {
			w.b.WriteString(` open`)
		}
		w.b.WriteString(`><summary>` + key + ` <span class="none">` + size + `</span></summary>`)
		inner()
		w.b.WriteString(`</details>`)
	}
	w.b.WriteString(`</li>`)
}

func (w *treeWriter) scalar(v any) {
	switch x := v.(type) {
	case nil:
		w.b.WriteString(`<span class="none">null</span>`)
	case string:
		w.text(x)
	case *value.Map:
		w.b.WriteString(`<span class="none">no fields</span>`)
	case []any:
		w.b.WriteString(`<span class="none">no items</span>`)
	default: // numbers, true and false
		w.b.WriteString(`<span class="lit">` + esc(value.ToS(v)) + `</span>`)
	}
}

func (w *treeWriter) text(s string) {
	switch {
	case s == "":
		w.b.WriteString(`<span class="none">empty text</span>`)
	case isLink(s):
		w.b.WriteString(`<a class="val" href="` + esc(s) + `" rel="noopener noreferrer" data-no-prefetch>` + esc(s) + `</a>`)
	case len(s) > treeFold:
		w.b.WriteString(`<details class="long"><summary><span class="val">` + esc(cut(oneLine(s), 160)) +
			`</span> <span class="none">` + sizeOf(len(s)) + `</span></summary><div class="val">` + esc(cut(s, treeText)) + `</div></details>`)
	default:
		w.b.WriteString(`<span class="val">` + esc(s) + `</span>`)
	}
}
