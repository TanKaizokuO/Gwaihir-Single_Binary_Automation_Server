package extract

import (
	"strings"

	"github.com/antchfx/xpath"
	"golang.org/x/net/html"
)

// nav walks an html.Node tree for antchfx/xpath. The root is the document even
// when the query starts at a node inside it, so that absolute paths work.
type nav struct {
	doc  *Doc
	cur  *html.Node
	attr int // -1 when on the node itself
}

func (d *Doc) navigator(n *html.Node, attr int) *nav { return &nav{d, n, attr} }

func isDecl(a html.Attribute) bool {
	return a.Namespace == "xmlns" || (a.Namespace == "" && a.Key == "xmlns")
}

func (v *nav) NodeType() xpath.NodeType {
	if v.attr >= 0 {
		return xpath.AttributeNode
	}
	switch v.cur.Type {
	case html.DocumentNode:
		return xpath.RootNode
	case html.TextNode:
		return xpath.TextNode
	case html.CommentNode:
		return xpath.CommentNode
	}
	return xpath.ElementNode
}

func (v *nav) LocalName() string {
	if v.attr >= 0 {
		a := v.cur.Attr[v.attr]
		if !v.doc.XML && a.Namespace != "" {
			return a.Namespace + ":" + a.Key
		}
		return a.Key
	}
	if v.cur.Type == html.ElementNode {
		return v.cur.Data
	}
	return ""
}

func (v *nav) Prefix() string {
	if !v.doc.XML {
		return ""
	}
	if v.attr >= 0 {
		return v.cur.Attr[v.attr].Namespace
	}
	if v.cur.Type == html.ElementNode {
		return v.cur.Namespace
	}
	return ""
}

func (v *nav) Value() string {
	if v.attr >= 0 {
		return v.cur.Attr[v.attr].Val
	}
	switch v.cur.Type {
	case html.TextNode, html.CommentNode:
		return v.cur.Data
	}
	return textContent(v.cur)
}

func textContent(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

func (v *nav) Copy() xpath.NodeNavigator { c := *v; return &c }
func (v *nav) MoveToRoot()               { v.cur, v.attr = v.doc.Root, -1 }

func (v *nav) MoveToParent() bool {
	if v.attr >= 0 {
		v.attr = -1
		return true
	}
	if v.cur.Parent == nil {
		return false
	}
	v.cur = v.cur.Parent
	return true
}

func (v *nav) MoveToNextAttribute() bool {
	for i := v.attr + 1; i < len(v.cur.Attr); i++ {
		if !isDecl(v.cur.Attr[i]) {
			v.attr = i
			return true
		}
	}
	return false
}

func skip(n *html.Node, forward bool) *html.Node {
	for n != nil && n.Type == html.DoctypeNode {
		if forward {
			n = n.NextSibling
		} else {
			n = n.PrevSibling
		}
	}
	return n
}

func (v *nav) move(n *html.Node, forward bool) bool {
	if n = skip(n, forward); n == nil {
		return false
	}
	v.cur = n
	return true
}

func (v *nav) MoveToChild() bool {
	return v.attr < 0 && v.move(v.cur.FirstChild, true)
}

func (v *nav) MoveToFirst() bool {
	if v.attr >= 0 || v.cur.PrevSibling == nil || v.cur.Parent == nil {
		return false
	}
	return v.move(v.cur.Parent.FirstChild, true)
}

func (v *nav) MoveToNext() bool {
	return v.attr < 0 && v.move(v.cur.NextSibling, true)
}

func (v *nav) MoveToPrevious() bool {
	return v.attr < 0 && v.move(v.cur.PrevSibling, false)
}

func (v *nav) MoveTo(o xpath.NodeNavigator) bool {
	x, ok := o.(*nav)
	if !ok || x.doc != v.doc {
		return false
	}
	*v = *x
	return true
}
