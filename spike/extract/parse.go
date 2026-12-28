// Package extract does what Huginn's WebsiteAgent does with a page: it reads
// HTML, XML, JSON or text and takes values out with CSS, XPath, JSONPath or a
// Ruby regexp.
//
// Huginn parses with Nokogiri, that is libxml2. Both parsers here produce
// golang.org/x/net/html trees, which are then shaped towards what libxml2
// would have built.
//
// Phase 0 code: throwaway.
package extract

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"mime"
	"regexp"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"golang.org/x/net/html/charset"
)

// Doc is a parsed HTML or XML document.
type Doc struct {
	Root *html.Node
	XML  bool
}

// cdata marks a text node of an XML document that was a CDATA section.
const cdata = "#cdata"

var (
	xmlDeclEncoding = regexp.MustCompile(`^<\?xml[^>]*?\sencoding\s*=\s*["']([A-Za-z0-9._:-]+)["']`)
	metaCharset     = regexp.MustCompile(`(?is)<meta\s[^>]*?charset\s*=\s*["']?\s*([A-Za-z0-9._:-]+)`)
)

// Text turns a response body into UTF-8 the way Huginn and libxml2 choose the
// encoding: force_encoding, then the charset of the response, then for HTML
// and XML what the document itself declares.
func Text(body []byte, contentType, force, kind string) (string, error) {
	name := force
	if name == "" {
		if _, params, err := mime.ParseMediaType(contentType); err == nil {
			name = params["charset"]
		}
	}
	if name == "" && (kind == "html" || kind == "xml") {
		switch {
		case bytes.HasPrefix(body, []byte("\xef\xbb\xbf")):
			name = "utf-8"
		case bytes.HasPrefix(body, []byte("\xfe\xff")):
			name = "utf-16be"
		case bytes.HasPrefix(body, []byte("\xff\xfe")):
			name = "utf-16le"
		}
		if name == "" {
			if m := xmlDeclEncoding.FindSubmatch(body); m != nil {
				name = string(m[1])
			} else if m := metaCharset.FindSubmatch(body); m != nil && kind == "html" {
				name = string(m[1])
			}
		}
		if name == "" {
			// libxml2 reads undeclared bytes that are not UTF-8 as Latin-1.
			if utf8.Valid(body) {
				return string(body), nil
			}
			return latin1(body), nil
		}
	}
	if name == "" {
		name = "utf-8"
	}
	switch strings.ToLower(name) {
	case "utf-8", "utf8":
		return scrub(strings.TrimPrefix(string(body), "\ufeff")), nil
	case "iso-8859-1", "latin1", "iso_8859-1":
		return latin1(body), nil
	}
	enc, _ := charset.Lookup(name)
	if enc == nil {
		return "", fmt.Errorf("unknown encoding name - %s", name)
	}
	out, err := enc.NewDecoder().Bytes(body)
	if err != nil {
		return "", err
	}
	return strings.TrimPrefix(string(out), "\ufeff"), nil
}

// scrub replaces each broken UTF-8 sequence with one U+FFFD, the way Ruby and
// the Unicode standard count them: the longest start of a valid sequence is one.
func scrub(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		if r != utf8.RuneError || n > 1 {
			b.WriteString(s[i : i+n])
			i += n
			continue
		}
		b.WriteRune(utf8.RuneError)
		i += brokenPrefix(s[i:])
	}
	return b.String()
}

// brokenPrefix is the length of the unfinished sequence at the start of s.
func brokenPrefix(s string) int {
	c := s[0]
	lo, hi, size := byte(0x80), byte(0xbf), 0
	switch {
	case c >= 0xc2 && c <= 0xdf:
		size = 2
	case c >= 0xe0 && c <= 0xef:
		size = 3
		if c == 0xe0 {
			lo = 0xa0
		} else if c == 0xed {
			hi = 0x9f
		}
	case c >= 0xf0 && c <= 0xf4:
		size = 4
		if c == 0xf0 {
			lo = 0x90
		} else if c == 0xf4 {
			hi = 0x8f
		}
	default:
		return 1
	}
	n := 1
	for n < size && n < len(s) && s[n] >= lo && s[n] <= hi {
		n++
		lo, hi = 0x80, 0xbf
	}
	return n
}

func latin1(b []byte) string {
	var s strings.Builder
	for _, c := range b {
		s.WriteRune(rune(c))
	}
	return s.String()
}

// markTbody adds an attribute to every <tbody> the page itself has, so that
// the ones the parser inserts can be told apart and removed.
const tbodyMark = "data-gwaihir-own"

func markTbody(src string) (marked string, hasHead bool) {
	z := html.NewTokenizer(strings.NewReader(src))
	var b strings.Builder
	for {
		tt := z.Next()
		raw := string(z.Raw())
		if tt == html.ErrorToken {
			b.WriteString(raw)
			return b.String(), hasHead
		}
		if tt == html.StartTagToken || tt == html.SelfClosingTagToken {
			name, _ := z.TagName()
			switch atom.Lookup(name) {
			case atom.Tbody:
				raw = raw[:len("<tbody")] + " " + tbodyMark + raw[len("<tbody"):]
			case atom.Head:
				hasHead = true
			}
		}
		b.WriteString(raw)
	}
}

// ParseHTML parses an HTML page and shapes the tree towards libxml2's.
func ParseHTML(src string) (*Doc, error) {
	marked, hasHead := markTbody(src)
	root, err := html.ParseWithOptions(strings.NewReader(marked), html.ParseOptionEnableScripting(false))
	if err != nil {
		return nil, err
	}
	shape(root, hasHead)
	return &Doc{Root: root}, nil
}

func shape(n *html.Node, hasHead bool) {
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		shape(c, hasHead)
		switch {
		case c.Type == html.ElementNode && c.DataAtom == atom.Tbody:
			if !removeAttr(c, tbodyMark) {
				unwrap(c)
			}
		case c.Type == html.ElementNode && c.DataAtom == atom.Head && !hasHead && c.FirstChild == nil:
			n.RemoveChild(c)
		case c.Type == html.TextNode && n.Type == html.ElementNode && n.DataAtom == atom.Html && strings.TrimSpace(c.Data) == "":
			n.RemoveChild(c)
		}
		c = next
	}
}

func removeAttr(n *html.Node, key string) bool {
	for i, a := range n.Attr {
		if a.Key == key {
			n.Attr = append(n.Attr[:i], n.Attr[i+1:]...)
			return true
		}
	}
	return false
}

// unwrap puts a node's children in its place.
func unwrap(n *html.Node) {
	parent := n.Parent
	for c := n.FirstChild; c != nil; c = n.FirstChild {
		n.RemoveChild(c)
		parent.InsertBefore(c, n)
	}
	parent.RemoveChild(n)
}

var namedEntity = regexp.MustCompile(`(?s)<!\[CDATA\[.*?\]\]>|<!--.*?-->|&([A-Za-z_][A-Za-z0-9_.-]*);`)

const maxXMLDepth = 256

// ParseXML parses XML and recovers from errors as libxml2 does: an unknown
// entity is dropped and an end tag closes the element that is open. With
// keepNamespaces false it does Nokogiri's remove_namespaces!.
func ParseXML(src string, keepNamespaces bool) (*Doc, error) {
	src = dropBareAmpersands(src)
	src = namedEntity.ReplaceAllStringFunc(src, func(m string) string {
		switch m {
		case "&amp;", "&lt;", "&gt;", "&quot;", "&apos;":
			return m
		}
		if m[0] == '&' {
			return ""
		}
		return m
	})
	d := xml.NewDecoder(strings.NewReader(src))
	d.Strict = false
	d.CharsetReader = func(_ string, in io.Reader) (io.Reader, error) { return in, nil }

	root := &html.Node{Type: html.DocumentNode}
	cur, depth := root, 0
	// defaultNS counts the open elements that declare a default namespace.
	declares := []bool{}
	defaultNS := 0
	for {
		start := d.InputOffset()
		tok, err := d.RawToken()
		if err != nil {
			if errors.Is(err, io.EOF) || root.FirstChild != nil {
				break
			}
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if depth++; depth > maxXMLDepth {
				return nil, errors.New("XML nested too deep")
			}
			n := &html.Node{Type: html.ElementNode, Data: t.Name.Local, Namespace: t.Name.Space}
			declared := false
			for _, a := range t.Attr {
				isDecl := a.Name.Space == "xmlns" || (a.Name.Space == "" && a.Name.Local == "xmlns")
				if a.Name.Space == "" && a.Name.Local == "xmlns" && a.Value != "" {
					declared = true
				}
				if isDecl && !keepNamespaces {
					continue
				}
				ns := a.Name.Space
				if !keepNamespaces {
					ns = ""
				}
				n.Attr = append(n.Attr, html.Attribute{Namespace: ns, Key: a.Name.Local, Val: a.Value})
			}
			if declared {
				defaultNS++
			}
			declares = append(declares, declared)
			switch {
			case !keepNamespaces:
				n.Namespace = ""
			case n.Namespace == "" && defaultNS > 0:
				n.Namespace = defaultPrefix
			}
			cur.AppendChild(n)
			cur = n
		case xml.EndElement:
			if cur != root {
				cur = cur.Parent
				depth--
				if declares[len(declares)-1] {
					defaultNS--
				}
				declares = declares[:len(declares)-1]
			}
		case xml.CharData:
			if cur == root {
				continue
			}
			n := &html.Node{Type: html.TextNode, Data: string(t)}
			if strings.HasPrefix(src[start:], "<![CDATA[") {
				n.Namespace = cdata
			}
			cur.AppendChild(n)
		case xml.Comment:
			cur.AppendChild(&html.Node{Type: html.CommentNode, Data: string(t)})
		}
	}
	if root.FirstChild == nil {
		return nil, errors.New("the XML document has no element")
	}
	return &Doc{Root: root, XML: true}, nil
}

// defaultPrefix is the prefix Nokogiri gives the default namespace in a query.
const defaultPrefix = "xmlns"

// ampersand also matches the parts of a document where & is ordinary text.
var ampersand = regexp.MustCompile(`(?s)<!\[CDATA\[.*?\]\]>|<!--.*?-->|<\?.*?\?>|&(#[0-9]+;|#x[0-9a-fA-F]+;|[A-Za-z_:][A-Za-z0-9._:-]*;?)?`)

// dropBareAmpersands removes a & that starts no reference, with the name that
// follows it if the ; is missing, as libxml2 does in recovery mode.
func dropBareAmpersands(src string) string {
	return ampersand.ReplaceAllStringFunc(src, func(m string) string {
		if m[0] != '&' || strings.HasSuffix(m, ";") {
			return m
		}
		return ""
	})
}
