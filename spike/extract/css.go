package extract

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// CSSToXPath translates a selector to XPath the way Nokogiri does, so that
// jQuery-style positions (:first, :eq, :gt, :lt) mean what they mean there:
// a position among the matches under one parent.
//
// defaultNS is the prefix put on element names that have none, for XML
// documents that keep a default namespace.
func CSSToXPath(selector, defaultNS string) (string, error) {
	p := &cssParser{s: strings.TrimSpace(selector), ns: defaultNS}
	var all []string
	for {
		one, err := p.complex("//")
		if err != nil {
			return "", err
		}
		all = append(all, one)
		p.space()
		if p.i == len(p.s) {
			return strings.Join(all, " | "), nil
		}
		if p.s[p.i] != ',' {
			return "", p.fail()
		}
		p.i++
		p.space()
	}
}

type cssParser struct {
	s     string
	i     int
	ns    string
	depth int
}

func (p *cssParser) fail() error {
	return fmt.Errorf("css: cannot read %q at byte %d", p.s, p.i)
}

func (p *cssParser) space() bool {
	start := p.i
	for p.i < len(p.s) && strings.IndexByte(" \t\r\n\f", p.s[p.i]) >= 0 {
		p.i++
	}
	return p.i > start
}

// complex reads compound selectors joined by combinators.
func (p *cssParser) complex(first string) (string, error) {
	var b strings.Builder
	b.WriteString(first)
	step, err := p.compound()
	if err != nil {
		return "", err
	}
	b.WriteString(step)
	for {
		spaced := p.space()
		if p.i == len(p.s) || p.s[p.i] == ',' || p.s[p.i] == ')' {
			return b.String(), nil
		}
		join := "//"
		switch p.s[p.i] {
		case '>':
			join = "/"
			p.i++
		case '~':
			join = "/following-sibling::"
			p.i++
		case '+':
			join = "/following-sibling::*[1]/self::"
			p.i++
		default:
			if !spaced {
				return "", p.fail()
			}
		}
		p.space()
		step, err := p.compound()
		if err != nil {
			return "", err
		}
		b.WriteString(join + step)
	}
}

var cssName = regexp.MustCompile(`^(?:[A-Za-z0-9_\x{80}-\x{10FFFF}-]|\\.)+`)

func (p *cssParser) name() (string, bool) {
	m := cssName.FindString(p.s[p.i:])
	p.i += len(m)
	return strings.ReplaceAll(m, `\`, ""), m != ""
}

func (p *cssParser) peek(c byte) bool { return p.i < len(p.s) && p.s[p.i] == c }

// compound reads one element selector with its conditions.
func (p *cssParser) compound() (string, error) {
	element, explicit := "*", false
	if p.peek('*') {
		p.i++
		explicit = true
	} else if n, ok := p.name(); ok {
		element, explicit = n, true
		if p.ns != "" {
			element = p.ns + ":" + n
		}
	}
	if p.peek('|') && !strings.HasPrefix(p.s[p.i:], "|=") {
		p.i++
		n, ok := p.name()
		if !ok {
			return "", p.fail()
		}
		prefix := strings.TrimPrefix(element, p.ns+":")
		element, explicit = prefix+":"+n, true
	}
	var conditions []string
	for p.i < len(p.s) {
		var c string
		var err error
		switch p.s[p.i] {
		case '.':
			p.i++
			n, ok := p.name()
			if !ok {
				return "", p.fail()
			}
			c = wordIn("@class", n)
		case '#':
			p.i++
			n, ok := p.name()
			if !ok {
				return "", p.fail()
			}
			c = "@id=" + xpathString(n)
		case '[':
			c, err = p.attribute()
		case ':':
			c, err = p.pseudo(element)
		default:
			return p.step(element, explicit, conditions)
		}
		if err != nil {
			return "", err
		}
		conditions = append(conditions, c)
	}
	return p.step(element, explicit, conditions)
}

func (p *cssParser) step(element string, explicit bool, conditions []string) (string, error) {
	if !explicit && len(conditions) == 0 {
		return "", p.fail()
	}
	if len(conditions) == 0 {
		return element, nil
	}
	return element + "[" + strings.Join(conditions, " and ") + "]", nil
}

func wordIn(attr, word string) string {
	return "contains(concat(' ', normalize-space(" + attr + "), ' '), " + xpathString(" "+word+" ") + ")"
}

func xpathString(s string) string {
	if !strings.Contains(s, "'") {
		return "'" + s + "'"
	}
	return `"` + strings.ReplaceAll(s, `"`, "") + `"`
}

var cssAttribute = regexp.MustCompile(`^\[\s*((?:[A-Za-z0-9_-]+\|)?[A-Za-z0-9_:-]+)\s*(?:([~|^$*]?=)\s*(?:"([^"]*)"|'([^']*)'|([^\]\s]+))\s*)?\]`)

func (p *cssParser) attribute() (string, error) {
	m := cssAttribute.FindStringSubmatch(p.s[p.i:])
	if m == nil {
		return "", p.fail()
	}
	p.i += len(m[0])
	attr, op := "@"+strings.Replace(m[1], "|", ":", 1), m[2]
	v := xpathString(m[3] + m[4] + m[5])
	switch op {
	case "":
		return attr, nil
	case "=":
		return attr + "=" + v, nil
	case "~=":
		return wordIn(attr, m[3]+m[4]+m[5]), nil
	case "|=":
		return "(" + attr + "=" + v + " or starts-with(" + attr + ", concat(" + v + ", '-')))", nil
	case "^=":
		return "starts-with(" + attr + ", " + v + ")", nil
	case "$=":
		return "substring(" + attr + ", string-length(" + attr + ") - string-length(" + v + ") + 1) = " + v, nil
	}
	return "contains(" + attr + ", " + v + ")", nil
}

var nthSyntax = regexp.MustCompile(`^\s*(?:(odd)|(even)|([+-]?\d*)n\s*(?:([+-])\s*(\d+))?|([+-]?\d+))\s*$`)

// nth writes the test for position pos (an XPath expression, counting from 1)
// being a*n+b.
func nth(arg, pos string) (string, error) {
	m := nthSyntax.FindStringSubmatch(arg)
	if m == nil {
		return "", errors.New("css: cannot read the argument of an nth selector: " + arg)
	}
	var a, b int
	switch {
	case m[1] != "":
		a, b = 2, 1
	case m[2] != "":
		a, b = 2, 0
	case m[6] != "":
		b, _ = strconv.Atoi(m[6])
		return fmt.Sprintf("%s = %d", pos, b), nil
	default:
		switch m[3] {
		case "", "+":
			a = 1
		case "-":
			a = -1
		default:
			a, _ = strconv.Atoi(m[3])
		}
		if m[5] != "" {
			b, _ = strconv.Atoi(m[4] + m[5])
		}
	}
	if a == 0 {
		return fmt.Sprintf("%s = %d", pos, b), nil
	}
	abs := a
	if abs < 0 {
		abs = -abs
	}
	test := fmt.Sprintf("(%s - %d) mod %d = 0", pos, b, abs)
	if a > 0 {
		return fmt.Sprintf("(%s >= %d and %s)", pos, b, test), nil
	}
	return fmt.Sprintf("(%s <= %d and %s)", pos, b, test), nil
}

func (p *cssParser) argument() (string, error) {
	if !p.peek('(') {
		return "", p.fail()
	}
	depth, quote := 0, byte(0)
	for start := p.i; p.i < len(p.s); p.i++ {
		c := p.s[p.i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '(':
			depth++
		case c == ')':
			if depth--; depth == 0 {
				p.i++
				return p.s[start+1 : p.i-1], nil
			}
		}
	}
	return "", p.fail()
}

func (p *cssParser) pseudo(element string) (string, error) {
	p.i++
	if p.peek(':') {
		return "", p.fail()
	}
	name, ok := p.name()
	if !ok {
		return "", p.fail()
	}
	before, after := "count(preceding-sibling::*) + 1", "count(following-sibling::*) + 1"
	switch name {
	case "first", "first-of-type":
		return "position() = 1", nil
	case "last", "last-of-type":
		return "position() = last()", nil
	case "first-child":
		return "count(preceding-sibling::*) = 0", nil
	case "last-child":
		return "count(following-sibling::*) = 0", nil
	case "only-child":
		return "count(preceding-sibling::*) = 0 and count(following-sibling::*) = 0", nil
	case "empty":
		return "not(node())", nil
	case "root":
		return "not(parent::*)", nil
	}
	arg, err := p.argument()
	if err != nil {
		return "", err
	}
	switch name {
	case "nth-child":
		return nth(arg, "("+before+")")
	case "nth-last-child":
		return nth(arg, "("+after+")")
	case "nth-of-type":
		return nth(arg, "position()")
	case "eq", "nth", "gt", "lt":
		n, err := strconv.Atoi(strings.TrimSpace(arg))
		if err != nil {
			return "", p.fail()
		}
		op := map[string]string{"eq": "=", "nth": "=", "gt": ">", "lt": "<"}[name]
		return fmt.Sprintf("position() %s %d", op, n), nil
	case "contains":
		return "contains(., " + xpathString(strings.Trim(strings.TrimSpace(arg), `"'`)) + ")", nil
	case "not", "has":
		if p.depth > 3 {
			return "", p.fail()
		}
		var parts []string
		for _, one := range strings.Split(arg, ",") {
			sub := &cssParser{s: strings.TrimSpace(one), ns: p.ns, depth: p.depth + 1}
			if name == "has" {
				prefix := ".//"
				if rest, ok := strings.CutPrefix(sub.s, ">"); ok {
					prefix, sub.s = "./", strings.TrimSpace(rest)
				}
				x, err := sub.complex(prefix)
				if err != nil || sub.i != len(sub.s) {
					return "", p.fail()
				}
				parts = append(parts, x)
				continue
			}
			x, err := sub.compound()
			if err != nil || sub.i != len(sub.s) {
				return "", p.fail()
			}
			parts = append(parts, "self::"+x)
		}
		if name == "has" {
			return "(" + strings.Join(parts, " or ") + ")", nil
		}
		return "not(" + strings.Join(parts, " or ") + ")", nil
	}
	return "", fmt.Errorf("css: the pseudo-class :%s is not supported", name)
}
