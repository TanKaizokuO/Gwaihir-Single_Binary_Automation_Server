package extract

import (
	"context"
	"errors"
	"fmt"
	"strings"

	hh "github.com/lestrrat-go/helium/html"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// Limits for pages from outside. libxml2 refuses deeper documents too, and the
// parser's time grows with the square of the depth.
const (
	maxHTMLSize  = 10 << 20
	maxHTMLDepth = 2048
	maxHTMLNodes = 500_000
)

// noValue marks an attribute that the page wrote without a value. libxml2
// writes it back the same way.
const noValue = "#novalue"

var errTooDeep = errors.New("HTML nested too deep or has too many nodes")

// ParseHTML parses an HTML page as libxml2 does. The text must be UTF-8.
func ParseHTML(src string) (doc *Doc, err error) {
	if len(src) > maxHTMLSize {
		return nil, errors.New("HTML document too large")
	}
	src = strings.TrimPrefix(src, "\ufeff")
	// The parser decodes a page that declares ISO-8859-1 again, even though it
	// is UTF-8 by now. It only looks at the first 1024 bytes, and leading
	// blank lines change nothing else.
	if strings.Contains(strings.ToLower(src[:min(len(src), 1024)]), "8859-1") {
		src = strings.Repeat("\n", 1024) + src
	}
	defer func() {
		if r := recover(); r != nil {
			doc, err = nil, fmt.Errorf("cannot parse HTML: %v", r)
		}
	}()

	root := &html.Node{Type: html.DocumentNode}
	cur, depth, nodes := root, 0, 0
	// add stops the parser by panic: it ignores errors from its callbacks.
	add := func(n *html.Node) {
		if nodes++; nodes > maxHTMLNodes {
			panic(errTooDeep)
		}
		cur.AppendChild(n)
	}
	var text strings.Builder
	var textNode *html.Node
	flush := func() {
		if textNode != nil {
			textNode.Data = text.String()
			text.Reset()
			textNode = nil
		}
	}
	chars := func(b []byte) error {
		if cur == root || len(b) == 0 {
			return nil
		}
		// Neighbouring pieces of text are one node.
		if textNode == nil {
			textNode = &html.Node{Type: html.TextNode}
			add(textNode)
		}
		text.Write(b)
		return nil
	}

	h := &hh.SAXCallbacks{}
	h.SetOnStartElement(hh.StartElementFunc(func(name string, attrs []hh.Attribute) error {
		flush()
		if depth++; depth > maxHTMLDepth {
			panic(errTooDeep)
		}
		n := &html.Node{Type: html.ElementNode, Data: name, DataAtom: atom.Lookup([]byte(name))}
		seen := make(map[string]bool, len(attrs))
		for _, a := range attrs {
			if seen[a.Name] { // libxml2 keeps the first
				continue
			}
			seen[a.Name] = true
			attr := html.Attribute{Key: a.Name, Val: a.Value}
			if a.Boolean {
				attr.Namespace, attr.Val = noValue, ""
			}
			n.Attr = append(n.Attr, attr)
		}
		add(n)
		cur = n
		return nil
	}))
	h.SetOnEndElement(hh.EndElementFunc(func(string) error {
		flush()
		if cur != root {
			cur = cur.Parent
			depth--
		}
		return nil
	}))
	h.SetOnCharacters(hh.CharactersFunc(chars))
	h.SetOnCDataBlock(hh.CDataBlockFunc(chars))
	h.SetOnIgnorableWhitespace(hh.IgnorableWhitespaceFunc(chars))
	h.SetOnComment(hh.CommentFunc(func(b []byte) error {
		flush()
		add(&html.Node{Type: html.CommentNode, Data: string(b)})
		return nil
	}))
	h.SetOnInternalSubset(hh.InternalSubsetFunc(func(name, public, system string) error {
		flush()
		d := name
		switch {
		case public != "":
			d += ` PUBLIC "` + public + `"`
			if system != "" {
				d += ` "` + system + `"`
			}
		case system != "":
			d += ` SYSTEM "` + system + `"`
		}
		add(&html.Node{Type: html.DoctypeNode, Data: d})
		return nil
	}))

	parser := hh.NewParser().SuppressErrors(true).SuppressWarnings(true)
	if err := parser.ParseWithSAX(context.Background(), []byte(src), h); err != nil {
		return nil, err
	}
	flush()
	return &Doc{Root: root}, nil
}
