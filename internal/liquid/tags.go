package liquid

import (
	"crypto/rand"
	"fmt"
	"reflect"
	"regexp"
	"strings"

	sl "github.com/Notifuse/liquidgo/v5/liquid"
	"github.com/Notifuse/liquidgo/v5/liquid/tags"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/rubyre"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

func newEnvironment() (*sl.Environment, error) {
	all := tags.Standard()
	all["if"] = conditionalTag(false)
	all["unless"] = conditionalTag(true)
	all["credential"] = simpleTag(func(ctx *sl.Context, markup string) string {
		s := stateOf(ctx).scope
		if s.Credential == nil {
			return ""
		}
		return s.Credential(strings.TrimSpace(markup))
	})
	all["line_break"] = simpleTag(func(*sl.Context, string) string { return "\n" })
	all["uuidv4"] = simpleTag(func(*sl.Context, string) string { return uuid4() })
	all["regex_replace"] = regexReplaceTag(false)
	all["regex_replace_first"] = regexReplaceTag(true)
	return sl.NewEnvironment(sl.EnvironmentConfig{Tags: all, Filters: filterDefs()})
}

func uuid4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

type textTag struct {
	*sl.Tag
	text func(*sl.Context, string) string
}

func (t *textTag) RenderToOutput(context sl.TagContext, output *sl.OutputBuffer) {
	output.WriteString(t.text(context.Context().(*sl.Context), t.Markup()))
}

func (t *textTag) Blank() bool { return false }

func simpleTag(text func(*sl.Context, string) string) sl.TagConstructor {
	return func(tagName, markup string, pc sl.ParseContextInterface) (sl.Node, error) {
		return &textTag{sl.NewTag(tagName, markup, pc), text}, nil
	}
}

// conditional is if and unless with Ruby's truthiness: liquidgo counts an
// empty string as false, Ruby Liquid as true.
type conditional struct {
	*tags.IfTag
	negate bool
}

func conditionalTag(negate bool) sl.TagConstructor {
	return func(tagName, markup string, pc sl.ParseContextInterface) (sl.Node, error) {
		t, err := tags.NewIfTag(tagName, markup, pc)
		if err != nil {
			return nil, err
		}
		return &conditional{t, negate}, nil
	}
}

func (c *conditional) RenderToOutput(context sl.TagContext, output *sl.OutputBuffer) {
	ctx := context.Context().(*sl.Context)
	for i, block := range c.Blocks() {
		var holds bool
		switch b := block.(type) {
		case *sl.Condition:
			h, err := evaluate(ctx, b)
			if err != nil {
				sl.Raise(err)
			}
			holds = h
		default:
			holds = true // else
		}
		if i == 0 && c.negate {
			holds = !holds
		}
		if holds {
			if body, ok := block.Attachment().(*sl.BlockBody); ok {
				body.RenderToOutput(context, output)
			}
			return
		}
	}
}

// evaluate is Condition.Evaluate with Ruby's truthiness and hashes.
func evaluate(ctx *sl.Context, c *sl.Condition) (bool, error) {
	result, err := compare(ctx, c)
	if err != nil {
		return false, err
	}
	// Liquid has no precedence: the chain is read right to left.
	child := c.ChildCondition()
	if child == nil {
		return result, nil
	}
	// The relation is not exported.
	switch reflect.ValueOf(c).Elem().FieldByName("childRelation").String() {
	case "or":
		if result {
			return true, nil
		}
	case "and":
		if !result {
			return false, nil
		}
	default:
		return result, nil
	}
	return evaluate(ctx, child)
}

func compare(ctx *sl.Context, c *sl.Condition) (bool, error) {
	if c.Operator() == "" {
		v := sl.ToLiquidValue(ctx.Evaluate(c.Left()))
		return v != nil && v != false, nil
	}
	left, right := c.Left(), c.Right()
	if c.Operator() == "contains" {
		if m, ok := ctx.Evaluate(left).(*value.Map); ok {
			key := ctx.Evaluate(right)
			if key == nil {
				return false, nil
			}
			_, found := m.Lookup(value.ToS(key))
			return found, nil
		}
	}
	if eq := c.Operator(); eq == "==" || eq == "!=" || eq == "<>" {
		if r, ok, err := hashLiteral(ctx, left, right); ok {
			return r == (eq == "=="), err
		}
	}
	return sl.NewCondition(left, c.Operator(), right).Evaluate(ctx)
}

// hashLiteral answers hash == empty and hash == blank.
func hashLiteral(ctx *sl.Context, left, right any) (result, ok bool, err error) {
	if _, isLit := left.(*sl.MethodLiteral); isLit {
		left, right = right, left
	}
	if _, isLit := right.(*sl.MethodLiteral); !isLit {
		return false, false, nil
	}
	m, isMap := ctx.Evaluate(left).(*value.Map)
	if !isMap {
		return false, false, nil
	}
	return m.Len() == 0, true, nil
}

// regexReplace is Huginn's {% regex_replace re in %}…{% with %}…{% endregex_replace %}.
type regexReplace struct {
	*sl.Block
	first   bool
	pattern any
	subject *sl.BlockBody
	with    *sl.BlockBody
}

var regexSyntax = regexp.MustCompile(`^\s*(` + sl.QuotedFragment.String() + `)(?:\s+in)?\s*$`)

func regexReplaceTag(first bool) sl.TagConstructor {
	return func(tagName, markup string, pc sl.ParseContextInterface) (sl.Node, error) {
		m := regexSyntax.FindStringSubmatch(markup)
		if m == nil {
			return nil, sl.NewSyntaxError("Syntax Error in " + tagName + " tag - Valid syntax: " + tagName + " pattern in")
		}
		return &regexReplace{Block: sl.NewBlock(tagName, markup, pc), first: first, pattern: pc.ParseExpression(m[1])}, nil
	}
}

func (r *regexReplace) Parse(tokenizer *sl.Tokenizer) error {
	r.subject = sl.NewBlockBody()
	body := r.subject
	for {
		var next, done bool
		var failure error
		err := body.Parse(tokenizer, r.ParseContext(), func(name, markup string) bool {
			switch {
			case name == r.BlockDelimiter():
				done = true
			case name == "with" && r.with == nil:
				next = true
			case name == "":
				failure = sl.NewSyntaxError(r.TagName() + " tag was never closed")
			default:
				failure = r.Block.UnknownTag(name, markup, tokenizer)
			}
			return false
		})
		switch {
		case err != nil:
			return err
		case failure != nil:
			return failure
		case done:
			return nil
		case !next:
			return sl.NewSyntaxError(r.TagName() + " tag was never closed")
		}
		r.with = sl.NewBlockBody()
		body = r.with
	}
}

func (r *regexReplace) Blank() bool { return false }

func (r *regexReplace) RenderToOutput(context sl.TagContext, output *sl.OutputBuffer) {
	ctx := context.Context().(*sl.Context)
	re, err := rubyre.Compile(value.ToS(toValue(ctx.Evaluate(r.pattern))), false)
	if err != nil {
		sl.Raise(sl.NewSyntaxError(err.Error()))
	}
	subject := sl.NewOutputBuffer()
	r.subject.RenderToOutput(context, subject)

	out, err := re.Replace(subject.String(), r.first, func(m *rubyre.Match) (string, error) {
		if r.with == nil {
			return "", nil
		}
		vars := map[string]any{"match": matchDrop{m, re}}
		for _, name := range re.Names() {
			if g, ok := m.Named(name); ok {
				vars[name] = g
			} else {
				vars[name] = nil
			}
		}
		buf := sl.NewOutputBuffer()
		ctx.Stack(vars, func() { r.with.RenderToOutput(context, buf) })
		return buf.String(), nil
	})
	if err != nil {
		sl.Raise(sl.NewSyntaxError(err.Error()))
	}
	output.WriteString(out)
}

// matchDrop is a Ruby MatchData inside a regex_replace block.
type matchDrop struct {
	m  *rubyre.Match
	re *rubyre.Regexp
}

func (d matchDrop) group(i int) any {
	if i < 0 {
		i += d.m.Size()
	}
	if g, ok := d.m.Group(i); ok {
		return g
	}
	return nil
}

// LiquidGet implements match[0], match.size, match.names and so on.
func (d matchDrop) LiquidGet(_ *sl.Context, key string) (any, bool, error) {
	switch key {
	case "size":
		return d.m.Size(), true, nil
	case "names":
		names := []any{}
		for _, n := range d.re.Names() {
			names = append(names, n)
		}
		return names, true, nil
	case "pre_match":
		return d.m.Pre(), true, nil
	case "post_match":
		return d.m.Post(), true, nil
	}
	var i int
	if _, err := fmt.Sscanf(key, "%d", &i); err == nil {
		return d.group(i), true, nil
	}
	if g, ok := d.m.Named(key); ok {
		return g, true, nil
	}
	return nil, false, nil
}

func (d matchDrop) String() string { s, _ := d.m.Group(0); return s }
