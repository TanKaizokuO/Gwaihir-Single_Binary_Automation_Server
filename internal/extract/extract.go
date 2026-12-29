package extract

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/antchfx/xpath"
	"golang.org/x/net/html"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/rubyre"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

const maxNodes = 100_000

var errTooMany = errors.New("too many matches")

// hit is one node of a node-set: an element or an attribute of it.
type hit struct {
	n    *html.Node
	attr int
}

// Markup says how to take values out of an HTML or XML document.
type Markup struct {
	CSS   string
	XPath string
	// Value is the XPath expression evaluated on each node; "." when empty.
	Value string
	Raw   bool
}

// Values returns one value for each node the selector matches, as
// WebsiteAgent's extract_xml.
func (d *Doc) Values(m Markup) (out []any, err error) {
	defer func() {
		// antchfx/xpath panics on some expressions.
		if r := recover(); r != nil {
			out, err = nil, fmt.Errorf("xpath: %v", r)
		}
	}()
	query := m.XPath
	if m.CSS != "" {
		ns := ""
		if d.XML && d.hasDefaultNamespace() {
			ns = defaultPrefix
		}
		if query, err = CSSToXPath(m.CSS, ns); err != nil {
			return nil, err
		}
	}
	if query == "" {
		return nil, errors.New(`"css" or "xpath" is required for HTML or XML extraction`)
	}
	namespaces := d.namespaces()
	selector, err := xpath.CompileWithNS(query, namespaces)
	if err != nil {
		return nil, err
	}
	found, ok := selector.Evaluate(d.navigator(d.Root, -1)).(*xpath.NodeIterator)
	if !ok {
		return nil, errors.New("the result of HTML/XML extraction was not a NodeSet")
	}
	nodes, err := d.nodeSet(found)
	if err != nil {
		return nil, err
	}
	expression := m.Value
	if expression == "" {
		expression = "."
	}
	inner, err := xpath.CompileWithNS(expression, namespaces)
	if err != nil {
		return nil, err
	}
	out = make([]any, 0, len(nodes))
	for _, h := range nodes {
		v, err := d.jsonify(inner.Evaluate(d.navigator(h.n, h.attr)), m.Raw)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

func (d *Doc) hasDefaultNamespace() bool {
	for c := d.Root.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode {
			return c.Namespace == defaultPrefix
		}
	}
	return false
}

// namespaces are the prefixes an expression may use: those the root element
// declares, as Nokogiri registers them.
func (d *Doc) namespaces() map[string]string {
	out := map[string]string{"xml": "http://www.w3.org/XML/1998/namespace"}
	for c := d.Root.FirstChild; d.XML && c != nil; c = c.NextSibling {
		if c.Type != html.ElementNode {
			continue
		}
		for _, a := range c.Attr {
			switch {
			case a.Namespace == "xmlns":
				out[a.Key] = a.Val
			case a.Namespace == "" && a.Key == "xmlns":
				out[defaultPrefix] = a.Val
			}
		}
		break
	}
	return out
}

// nodeSet drains an iterator into document order without duplicates.
func (d *Doc) nodeSet(it *xpath.NodeIterator) ([]hit, error) {
	var hits []hit
	seen := map[hit]bool{}
	for it.MoveNext() {
		v, ok := it.Current().(*nav)
		if !ok {
			return nil, errors.New("xpath: unexpected node")
		}
		h := hit{v.cur, v.attr}
		if !seen[h] {
			seen[h] = true
			hits = append(hits, h)
		}
		if len(hits) > maxNodes {
			return nil, errTooMany
		}
	}
	if len(hits) > 1 {
		order := map[*html.Node]int{}
		var walk func(*html.Node)
		walk = func(n *html.Node) {
			order[n] = len(order)
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c)
			}
		}
		walk(d.Root)
		sort.SliceStable(hits, func(i, j int) bool {
			a, b := order[hits[i].n], order[hits[j].n]
			if a != b {
				return a < b
			}
			return hits[i].attr < hits[j].attr
		})
	}
	return hits, nil
}

// jsonify turns an XPath result into the value of an event, as Huginn does with
// and without "raw".
func (d *Doc) jsonify(v any, raw bool) (any, error) {
	switch x := v.(type) {
	case *xpath.NodeIterator:
		nodes, err := d.nodeSet(x)
		if err != nil {
			return nil, err
		}
		texts := make([]any, len(nodes))
		var all strings.Builder
		for i, h := range nodes {
			s := d.OuterString(h.n, h.attr)
			texts[i] = s
			all.WriteString(s)
		}
		if raw {
			return texts, nil
		}
		return all.String(), nil
	case float64:
		switch {
		case math.IsNaN(x):
			return "NaN", nil
		case math.IsInf(x, 1):
			return "Infinity", nil
		case math.IsInf(x, -1):
			return "-Infinity", nil
		}
		var n any = x
		if x == math.Trunc(x) && math.Abs(x) < 1e18 {
			n = int(x)
		}
		if raw {
			return n, nil
		}
		return value.ToS(n), nil
	case bool:
		if raw {
			return x, nil
		}
		return strconv.FormatBool(x), nil
	case string:
		return x, nil
	case int:
		if raw {
			return x, nil
		}
		return strconv.Itoa(x), nil
	}
	return nil, fmt.Errorf("xpath: unexpected result %T", v)
}

// Regexp returns one capture for every match in text, as WebsiteAgent's
// extract_text. index is a group number or name.
func Regexp(text, pattern string, index any) ([]any, error) {
	re, err := rubyre.Compile(pattern, false)
	if err != nil {
		return nil, err
	}
	if s, ok := index.(string); ok {
		if n, err := strconv.Atoi(s); err == nil && n >= 0 {
			index = n
		}
	}
	matches, err := re.All(text)
	if err != nil {
		return nil, err
	}
	if len(matches) > maxNodes {
		return nil, errTooMany
	}
	out := make([]any, 0, len(matches))
	for _, m := range matches {
		v, err := m.Index(index)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}
