package liquid

import (
	"context"
	"testing"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

func scope(t *testing.T, data string) *Scope {
	t.Helper()
	m := value.NewMap()
	if err := m.UnmarshalJSON([]byte(data)); err != nil {
		t.Fatal(err)
	}
	return &Scope{Data: m, Credential: func(name string) string { return "secret of " + name }}
}

func TestRubyBehaviour(t *testing.T) {
	s := scope(t, `{"empty":"","no":false,"hash":{"z":1,"a":[2.0,null]},"text":"banana","pad":" x\u00a0 "}`)
	for template, want := range map[string]string{
		`{% if empty %}yes{% else %}no{% endif %}`:                      "yes",
		`{% unless empty %}yes{% else %}no{% endunless %}`:              "no",
		`{% if no %}yes{% elsif missing %}maybe{% else %}no{% endif %}`: "no",
		`{{ hash }}`:                         `{"z"=>1, "a"=>[2.0, nil]}`,
		`{{ 2.0 | plus: 1 }}`:                "3.0",
		`{{ 5 | size }}`:                     "8",
		`{{ 'straße' | upcase }}`:            "STRASSE",
		"{{ pad | strip }}":                  "x\u00a0",
		`{{ 1234 | round: -2 }}`:             "1200",
		`{{ text | replace: 'na', '<\0>' }}`: "ba<na><na>",
		`{{ 'say "hi"' | to_xpath }}`:        `concat("say ", '"hi"')`,
		`{% regex_replace "a(.)" in %}{{ text }}{% with %}{{ match[1] | upcase }}{% endregex_replace %}`: "bNNa",
		`{{ text | regex_replace: '(?<l>a)', '[\k<l>]' }}`:                                               "b[a]n[a]n[a]",
		`{% credential key %}`:               "secret of key",
		`{{ "}" | append: "{" }}`:            "}{",
		`{% if hash == empty %}e{% endif %}`: "",
	} {
		got, err := RenderString(context.Background(), template, s)
		if err != nil || got != want {
			t.Errorf("%s = %q, %v; want %q", template, got, err, want)
		}
	}
}

func TestAsObjectKeepsTheValue(t *testing.T) {
	got, err := Render(context.Background(), `{{ list | as_object }}`, scope(t, `{"list":[1,"a"]}`))
	if err != nil || value.Dump(got) != `[1,"a"]` {
		t.Errorf("got %v, %v", value.Dump(got), err)
	}
}

func TestInterpolateRendersValuesNotKeys(t *testing.T) {
	opts := value.NewMap("{{ a }}", []any{"{{ a }}", 1, value.NewMap("k", "<{{ a }}>")})
	got, err := Interpolate(context.Background(), opts, scope(t, `{"a":"x"}`))
	if err != nil || value.Dump(got) != `{"{{ a }}":["x",1,{"k":"<x>"}]}` {
		t.Errorf("got %v, %v", value.Dump(got), err)
	}
}

func TestErrorsAreReturned(t *testing.T) {
	for _, template := range []string{`{% if %}`, `{{ 1 | divided_by: 0 }}`, `{% nonsense %}`} {
		if _, err := Render(context.Background(), template, scope(t, `{}`)); err == nil {
			t.Errorf("%s: no error", template)
		}
	}
}
