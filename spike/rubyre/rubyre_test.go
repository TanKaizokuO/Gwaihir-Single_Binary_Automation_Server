package rubyre

import "testing"

func TestKeepAndPossessive(t *testing.T) {
	for _, c := range []struct{ pattern, input, want string }{
		{`id=\K\w+`, "id=zz9 x", "zz9"},
		{`\w++=`, "ab=1", "ab="},
		{`(ab)++c`, "ababc", "ababc"},
		{`a\Rb`, "a\r\nb", "a\r\nb"},
	} {
		re, err := Compile(c.pattern, false)
		if err != nil {
			t.Fatalf("%q: %v", c.pattern, err)
		}
		m, err := re.Find(c.input)
		if err != nil || m == nil {
			t.Fatalf("%q: no match (%v)", c.pattern, err)
		}
		if got, _ := m.Group(0); got != c.want {
			t.Errorf("%q matched %q, want %q", c.pattern, got, c.want)
		}
	}
}

func TestRubySemantics(t *testing.T) {
	cases := []struct {
		pattern, input string
		want           bool
	}{
		{`^b$`, "a\nb\nc", true},        // ^ and $ match at line ends
		{`a.b`, "a\nb", false},          // no dotall by default
		{`(?m)a.b`, "a\nb", true},       // Ruby's m is dotall
		{`\A(?m:.)*\z`, "a\nb", true},   //
		{`\A\d+\z`, "١٢", false},        // \d is ASCII
		{`\A\h+\z`, "0aF", true},        //
		{`\A[[:alpha:]]+\z`, "é", true}, //
		{`\A\p{Alpha}+\z`, "abc", true}, //
		{`a{,2}b`, "aab", true},         //
		{`(?<=a)b`, "ab", true},         //
	}
	for _, c := range cases {
		re, err := Compile(c.pattern, false)
		if err != nil {
			t.Errorf("%s: %v", c.pattern, err)
			continue
		}
		if got, err := re.Test(c.input); err != nil || got != c.want {
			t.Errorf("%q on %q = %v, %v; want %v", c.pattern, c.input, got, err, c.want)
		}
	}
}

func TestUnsupportedIsReported(t *testing.T) {
	for _, p := range []string{`a|b\Kc`, `(?<x>a)\g<x>`, `[[a]b]`, `[`} {
		if _, err := Compile(p, false); err == nil {
			t.Errorf("%s: no error", p)
		}
	}
}

func TestExpandAndNamedGroups(t *testing.T) {
	re, err := Compile(`(?<last>\w+), (?<first>\w+)`, false)
	if err != nil {
		t.Fatal(err)
	}
	got, err := re.Replace("Doe, John", false, func(m *Match) (string, error) {
		return m.Expand(`\k<first> \1 [\&]`), nil
	})
	if err != nil || got != "John Doe [Doe, John]" {
		t.Fatalf("got %q, %v", got, err)
	}
}
