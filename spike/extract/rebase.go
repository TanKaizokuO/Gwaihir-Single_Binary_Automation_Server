package extract

import (
	"net/url"
	"regexp"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

type uriFormat int

const (
	single uriFormat = iota
	multiple
	commaSeparated
)

// uriAttributes is Huginn's Utils::HtmlTransformer::URI_ATTRIBUTES.
var uriAttributes = map[string]map[string]uriFormat{
	"a": {"href": single}, "applet": {"archive": commaSeparated, "codebase": single},
	"area": {"href": single}, "audio": {"src": single}, "base": {"href": single},
	"blockquote": {"cite": single}, "body": {"background": single},
	"button": {"formaction": single}, "command": {"icon": single}, "del": {"cite": single},
	"embed": {"src": single}, "form": {"action": single},
	"frame": {"longdesc": single, "src": single}, "head": {"profile": single},
	"html": {"manifest": single}, "iframe": {"longdesc": single, "src": single},
	"img":   {"longdesc": single, "src": single, "srcset": commaSeparated, "usemap": single},
	"input": {"formaction": single, "src": single, "usemap": single}, "ins": {"cite": single},
	"link":   {"href": single},
	"object": {"archive": multiple, "classid": single, "codebase": single, "data": single, "usemap": single},
	"q":      {"cite": single}, "script": {"src": single},
	"source": {"src": single, "srcset": commaSeparated}, "video": {"poster": single, "src": single},
}

var (
	wholeDocument = regexp.MustCompile(`(?i)^\s*(?:<\?xml[\s?]|<!DOCTYPE\s)`)
	topElement    = regexp.MustCompile(`(?i)^\s*<(html|head|body)[\s>]`)
	words         = regexp.MustCompile(`\S+`)
	listed        = regexp.MustCompile(`((?:^|,)\s*)(\S+)`)
)

// RebaseHrefs makes the links of an HTML fragment absolute. It returns the
// input when it cannot.
func RebaseHrefs(input, base string) string {
	b, err := url.Parse(base)
	if err != nil {
		return input
	}
	src := input
	var whole, top bool
	var topName string
	switch {
	case wholeDocument.MatchString(input):
		whole = true
	case topElement.MatchString(input):
		top, topName = true, strings.ToLower(topElement.FindStringSubmatch(input)[1])
	default:
		src = "<html><body>" + input
	}
	d, err := ParseHTML(src)
	if err != nil {
		return input
	}
	absolute := func(ref string) string {
		u, err := url.Parse(ref)
		if err != nil {
			return ref
		}
		return b.ResolveReference(u).String()
	}
	var found *html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			for i, a := range n.Attr {
				format, ok := uriAttributes[n.Data][a.Key]
				if !ok {
					continue
				}
				switch format {
				case single:
					n.Attr[i].Val = absolute(strings.TrimSpace(a.Val))
				case multiple:
					n.Attr[i].Val = words.ReplaceAllStringFunc(a.Val, absolute)
				case commaSeparated:
					n.Attr[i].Val = listed.ReplaceAllStringFunc(a.Val, func(m string) string {
						parts := listed.FindStringSubmatch(m)
						return parts[1] + absolute(parts[2])
					})
				}
			}
			if found == nil && (n.Data == topName || (!whole && !top && n.DataAtom == atom.Body)) {
				found = n
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(d.Root)
	if whole {
		return d.OuterString(d.Root, -1)
	}
	if found == nil {
		return input
	}
	var out strings.Builder
	if top {
		for n := found; n != nil; n = n.NextSibling {
			out.WriteString(d.OuterString(n, -1))
		}
		return out.String()
	}
	for c := found.FirstChild; c != nil; c = c.NextSibling {
		out.WriteString(d.OuterString(c, -1))
	}
	return out.String()
}
