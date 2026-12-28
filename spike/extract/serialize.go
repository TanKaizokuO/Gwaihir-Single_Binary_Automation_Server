package extract

import (
	"strings"

	"golang.org/x/net/html"
)

// This file writes nodes as libxml2 does, which is what Nokogiri's to_s gives:
// with its escaping and, for HTML, the line breaks it adds around some
// elements.

var voidElements = set("area base basefont br col embed frame hr img input isindex link meta param source track wbr")

// inlineElements are the HTML 4 elements libxml2 treats as inline.
var inlineElements = set("a abbr acronym applet b basefont bdo big br button cite code dfn del em font i iframe img input ins kbd label map object q s samp script select small span strike strong sub sup textarea tt u var")

// html4Elements are the elements libxml2 knows. It adds no line breaks around
// any other element.
var html4Elements = set("a abbr acronym address applet area b base basefont bdo big blockquote body br button caption center cite code col colgroup dd del dfn dir div dl dt em embed fieldset font form frame frameset h1 h2 h3 h4 h5 h6 head hr html i iframe img input ins isindex kbd label legend li link map menu meta noframes noscript object ol optgroup option p param pre q s samp script select small span strike strong style sub sup table tbody td textarea tfoot th thead title tr tt u ul var")

var booleanAttributes = set("checked compact declare defer disabled ismap multiple nohref noresize noshade nowrap readonly selected")

func set(words string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(words) {
		m[w] = true
	}
	return m
}

var textEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\r", "&#13;")

// OuterString is Nokogiri's to_s of a node, or of an attribute when attr >= 0.
func (d *Doc) OuterString(n *html.Node, attr int) string {
	if attr >= 0 {
		return n.Attr[attr].Val
	}
	var b strings.Builder
	switch {
	case n.Type == html.DocumentNode:
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			d.write(&b, c, 0)
			b.WriteByte('\n')
		}
	default:
		d.write(&b, n, 0)
	}
	return b.String()
}

func (d *Doc) write(b *strings.Builder, n *html.Node, depth int) {
	switch n.Type {
	case html.TextNode:
		switch {
		case n.Namespace == cdata:
			b.WriteString("<![CDATA[" + n.Data + "]]>")
		case !d.XML && n.Parent != nil && (n.Parent.Data == "script" || n.Parent.Data == "style"):
			b.WriteString(n.Data)
		default:
			b.WriteString(textEscaper.Replace(n.Data))
		}
	case html.CommentNode:
		b.WriteString("<!--" + n.Data + "-->")
	case html.DoctypeNode:
		b.WriteString("<!DOCTYPE " + n.Data + ">")
	case html.ElementNode:
		if d.XML {
			d.writeXML(b, n, depth)
		} else {
			d.writeHTML(b, n, depth)
		}
	}
}

func (d *Doc) name(n *html.Node) string {
	if d.XML && n.Namespace != "" && n.Namespace != defaultPrefix {
		return n.Namespace + ":" + n.Data
	}
	return n.Data
}

func hasTextChild(n *html.Node) bool {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.TextNode {
			return true
		}
	}
	return false
}

var xmlAttrEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "\n", "&#10;", "\r", "&#13;", "\t", "&#9;")

func (d *Doc) writeXML(b *strings.Builder, n *html.Node, depth int) {
	name := d.name(n)
	b.WriteString("<" + name)
	// Namespace declarations come first, as libxml2 keeps them apart.
	for _, declarations := range []bool{true, false} {
		for _, a := range n.Attr {
			if isDecl(a) != declarations {
				continue
			}
			key := a.Key
			if a.Namespace != "" {
				key = a.Namespace + ":" + a.Key
			}
			b.WriteString(" " + key + `="` + xmlAttrEscaper.Replace(a.Val) + `"`)
		}
	}
	if n.FirstChild == nil {
		b.WriteString("/>")
		return
	}
	b.WriteByte('>')
	indent := !hasTextChild(n)
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if indent {
			b.WriteString("\n" + strings.Repeat("  ", depth+1))
		}
		d.write(b, c, depth+1)
	}
	if indent {
		b.WriteString("\n" + strings.Repeat("  ", depth))
	}
	b.WriteString("</" + name + ">")
}

// uriEscape is what libxml2 does to href, src and action attributes.
func uriEscape(s string) string {
	const keep = "-_.!~*'()\"@/:=?;#%&+,[]$"
	s = strings.TrimLeft(s, " \t\r\n")
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte(keep, c) >= 0 {
			b.WriteByte(c)
			continue
		}
		const hex = "0123456789ABCDEF"
		b.Write([]byte{'%', hex[c>>4], hex[c&15]})
	}
	return b.String()
}

func (d *Doc) writeHTML(b *strings.Builder, n *html.Node, depth int) {
	name := n.Data
	b.WriteString("<" + name)
	for _, a := range n.Attr {
		key := a.Key
		if a.Namespace != "" {
			key = a.Namespace + ":" + a.Key
		}
		b.WriteString(" " + key)
		if booleanAttributes[key] {
			continue
		}
		val := a.Val
		if key == "href" || key == "src" || key == "action" || (key == "name" && name == "a") {
			val = uriEscape(val)
		}
		val = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(val)
		switch {
		case !strings.Contains(val, `"`):
			b.WriteString(`="` + val + `"`)
		case !strings.Contains(val, "'"):
			b.WriteString("='" + val + "'")
		default:
			b.WriteString(`="` + strings.ReplaceAll(val, `"`, "&quot;") + `"`)
		}
	}
	b.WriteByte('>')
	if voidElements[name] {
		d.breakAfter(b, n)
		return
	}
	block := html4Elements[name] && !inlineElements[name]
	breaks := block && n.FirstChild != nil && n.FirstChild != n.LastChild && name[0] != 'p'
	if breaks && n.FirstChild.Type != html.TextNode {
		b.WriteByte('\n')
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		d.write(b, c, depth+1)
	}
	if breaks && n.LastChild.Type != html.TextNode {
		b.WriteByte('\n')
	}
	b.WriteString("</" + name + ">")
	d.breakAfter(b, n)
}

func (d *Doc) breakAfter(b *strings.Builder, n *html.Node) {
	if !html4Elements[n.Data] || inlineElements[n.Data] {
		return
	}
	next, parent := n.NextSibling, n.Parent
	if next != nil && next.Type != html.TextNode && parent != nil && parent.Type == html.ElementNode && parent.Data[0] != 'p' {
		b.WriteByte('\n')
	}
}
