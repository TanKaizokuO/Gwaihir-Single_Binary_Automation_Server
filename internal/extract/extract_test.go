package extract

import (
	"reflect"
	"strings"
	"testing"
)

func values(t *testing.T, d *Doc, m Markup) []any {
	t.Helper()
	got, err := d.Values(m)
	if err != nil {
		t.Fatalf("%+v: %v", m, err)
	}
	return got
}

func htmlDoc(t *testing.T, src string) *Doc {
	t.Helper()
	d, err := ParseHTML(src)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestInsertedTbodyIsRemoved(t *testing.T) {
	d := htmlDoc(t, "<table><tr><td>a</td></tr><tr><td>b</td></tr></table>")
	if got := values(t, d, Markup{XPath: "//table/tr/td", Value: "string(.)"}); !reflect.DeepEqual(got, []any{"a", "b"}) {
		t.Errorf("rows = %v", got)
	}
	if got := values(t, d, Markup{XPath: "//tbody"}); len(got) != 0 {
		t.Errorf("tbody = %v", got)
	}
}

func TestOwnTbodyIsKept(t *testing.T) {
	d := htmlDoc(t, "<table><tbody><tr><td>a</td></tr></tbody></table><table><tr><td>b</td></tr></table>")
	if got := values(t, d, Markup{CSS: "table > tbody > tr > td", Value: "string(.)"}); !reflect.DeepEqual(got, []any{"a"}) {
		t.Errorf("own tbody: %v", got)
	}
	if got := values(t, d, Markup{CSS: "table > tr > td", Value: "string(.)"}); !reflect.DeepEqual(got, []any{"b"}) {
		t.Errorf("without tbody: %v", got)
	}
	// The mark that tells them apart does not show.
	for _, v := range values(t, d, Markup{XPath: "//tbody"}) {
		if strings.Contains(v.(string), "data-gwaihir-own") {
			t.Errorf("mark left behind: %s", v)
		}
	}
}

const feed = `<?xml version="1.0"?>
<rss xmlns="http://example.org/feed" xmlns:media="http://example.org/media">
<item><title>One &amp; two</title><media:thumb url="t.png"/></item></rss>`

func TestNamespacesAreStripped(t *testing.T) {
	d, err := ParseXML(feed, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []Markup{
		{XPath: "//item/thumb", Value: "string(@url)"},
		{CSS: "item > thumb", Value: "string(@url)"},
	} {
		if got := values(t, d, m); !reflect.DeepEqual(got, []any{"t.png"}) {
			t.Errorf("%+v = %v", m, got)
		}
	}
	if _, err := d.Values(Markup{XPath: "//media:thumb"}); err == nil {
		t.Error("a removed prefix was accepted")
	}
}

func TestNamespacesAreKept(t *testing.T) {
	d, err := ParseXML(feed, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := values(t, d, Markup{XPath: "//media:thumb", Value: "string(@url)"}); !reflect.DeepEqual(got, []any{"t.png"}) {
		t.Errorf("prefixed = %v", got)
	}
	if got := values(t, d, Markup{CSS: "item > title", Value: "string(.)"}); !reflect.DeepEqual(got, []any{"One & two"}) {
		t.Errorf("default namespace with CSS = %v", got)
	}
	if got := values(t, d, Markup{XPath: "//item"}); len(got) != 0 {
		t.Errorf("XPath without the prefix matched: %v", got)
	}
}

func TestBareAmpersandIsDropped(t *testing.T) {
	d, err := ParseXML("<a><b>x & y &nbsp;&#65;&lt;</b><c><![CDATA[p & q]]></c></a>", false)
	if err != nil {
		t.Fatal(err)
	}
	if got := values(t, d, Markup{XPath: "//b", Value: "string(.)"}); !reflect.DeepEqual(got, []any{"x  y A<"}) {
		t.Errorf("b = %q", got)
	}
	if got := values(t, d, Markup{XPath: "//c", Value: "string(.)"}); !reflect.DeepEqual(got, []any{"p & q"}) {
		t.Errorf("c = %q", got)
	}
}

func TestTextEncodings(t *testing.T) {
	for _, c := range []struct{ body, contentType, kind, want string }{
		{"caf\xe9", "text/html", "html", "café"},
		{"caf\xe9", "text/html; charset=iso-8859-1", "html", "café"},
		{"\x93a\x94", "text/html; charset=windows-1252", "html", "“a”"},
		// One replacement for each broken sequence, not for each run.
		{"a\xe9\xe9b\xe2\x80c", "text/plain; charset=utf-8", "text", "a\ufffd\ufffdb\ufffdc"},
	} {
		got, err := Text([]byte(c.body), c.contentType, "", c.kind)
		if err != nil || got != c.want {
			t.Errorf("Text(%q, %s) = %q, %v; want %q", c.body, c.contentType, got, err, c.want)
		}
	}
}
