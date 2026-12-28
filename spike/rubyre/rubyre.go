// Package rubyre runs Ruby (Onigmo) regular expressions on regexp2.
//
// The differences handled: ^ and $ always match at line ends; the m flag means
// "dot matches newline"; \d, \w and \s are ASCII; \h is a hex digit; POSIX and
// Onigmo property classes. What regexp2 cannot do (\K, \g<name>, possessive
// quantifiers) is reported as an error.
//
// Phase 0 code: throwaway.
package rubyre

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/dlclark/regexp2/v2"
)

// MatchTimeout bounds one match.
const MatchTimeout = 5 * time.Second

// Regexp is a compiled Ruby regular expression.
type Regexp struct {
	re     *regexp2.Regexp
	source string
}

var namedGroup = regexp.MustCompile(`\(\?<[A-Za-z_]`)

// Compile compiles a Ruby pattern.
func Compile(pattern string, ignoreCase bool) (*Regexp, error) {
	src, err := Translate(pattern)
	if err != nil {
		return nil, err
	}
	opts := regexp2.RegexOptions(regexp2.Multiline)
	if ignoreCase {
		opts |= regexp2.IgnoreCase
	}
	// As Ruby: once a pattern names a group, plain parentheses do not capture.
	if namedGroup.MatchString(src) {
		opts |= regexp2.ExplicitCapture
	}
	re, err := regexp2.Compile(src, opts)
	if err != nil {
		return nil, fmt.Errorf("invalid regular expression %q: %w", pattern, err)
	}
	re.MatchTimeout = MatchTimeout
	return &Regexp{re: re, source: pattern}, nil
}

type class struct {
	// ranges is the text usable inside a bracket expression.
	ranges string
}

var posix = map[string]class{
	"alpha":  {`\p{L}\p{M}`},
	"alnum":  {`\p{L}\p{M}\p{Nd}`},
	"digit":  {`\p{Nd}`},
	"xdigit": {`0-9a-fA-F`},
	"upper":  {`\p{Lu}`},
	"lower":  {`\p{Ll}`},
	"space":  {`\t\n\v\f\r \p{Z}`},
	"blank":  {`\t \p{Zs}`},
	"punct":  {`\p{P}`},
	"word":   {`\p{L}\p{M}\p{Nd}\p{Pc}`},
	"cntrl":  {`\p{Cc}`},
}

// Translate rewrites a Ruby pattern into regexp2 syntax.
func Translate(p string) (string, error) {
	var b strings.Builder
	inClass := 0
	quantified := false // the last thing written was a quantifier
	// atom is where the last thing a quantifier can repeat starts.
	var atom int
	var groups []int
	alternation := false
	for i := 0; i < len(p); i++ {
		c := p[i]
		wasQuantified := quantified
		quantified = false
		if inClass == 0 {
			switch {
			case c == ')' && len(groups) > 0:
				atom, groups = groups[len(groups)-1], groups[:len(groups)-1]
			case c == '(':
				groups = append(groups, b.Len())
			case c == '|' && len(groups) == 0:
				alternation = true
			case c != '*' && c != '+' && c != '?' && c != '{' && c&0xC0 != 0x80:
				atom = b.Len()
			}
		}
		switch {
		case c == '\\':
			if i+1 >= len(p) {
				b.WriteByte(c)
				continue
			}
			i++
			n := p[i]
			switch n {
			case 'd', 'w', 's', 'h':
				r := map[byte]string{'d': `0-9`, 'w': `0-9A-Za-z_`, 's': ` \t\r\n\f\v`, 'h': `0-9a-fA-F`}[n]
				if inClass > 0 {
					b.WriteString(r)
				} else {
					b.WriteString("[" + r + "]")
				}
			case 'D', 'W', 'S', 'H':
				r := map[byte]string{'D': `0-9`, 'W': `0-9A-Za-z_`, 'S': ` \t\r\n\f\v`, 'H': `0-9a-fA-F`}[n]
				if inClass > 0 {
					if n == 'H' {
						return "", fmt.Errorf(`\H inside a character class is not supported`)
					}
					b.WriteByte('\\')
					b.WriteByte(n) // Unicode meaning, as the closest there is
				} else {
					b.WriteString("[^" + r + "]")
				}
			case 'K':
				// Everything so far must be there but is not part of the match.
				if inClass > 0 || len(groups) > 0 || alternation {
					return "", fmt.Errorf(`\K is only supported outside groups`)
				}
				head := b.String()
				b.Reset()
				b.WriteString("(?<=" + head + ")")
			case 'R':
				b.WriteString(`(?>\r\n|[\n\v\f\r\x85\u2028\u2029])`)
			case 'g':
				return "", fmt.Errorf(`\g<name> (subexpression calls) is not supported`)
			case 'p', 'P':
				if i+1 < len(p) && p[i+1] == '{' {
					end := strings.IndexByte(p[i+1:], '}')
					if end > 0 {
						name := p[i+2 : i+1+end]
						neg := n == 'P'
						if strings.HasPrefix(name, "^") {
							neg, name = !neg, name[1:]
						}
						if cl, ok := posix[strings.ToLower(name)]; ok {
							switch {
							case inClass > 0 && neg:
								return "", fmt.Errorf("negated property %q inside a character class is not supported", name)
							case inClass > 0:
								b.WriteString(cl.ranges)
							case neg:
								b.WriteString("[^" + cl.ranges + "]")
							default:
								b.WriteString("[" + cl.ranges + "]")
							}
							i += 1 + end
							continue
						}
					}
				}
				b.WriteByte('\\')
				b.WriteByte(n)
			default:
				b.WriteByte('\\')
				b.WriteByte(n)
			}
		case inClass > 0 && c == '[' && strings.HasPrefix(p[i:], "[:"):
			end := strings.Index(p[i+2:], ":]")
			if end < 0 {
				return "", fmt.Errorf("unterminated POSIX class")
			}
			name := p[i+2 : i+2+end]
			cl, ok := posix[name]
			if !ok {
				return "", fmt.Errorf("POSIX class [:%s:] is not supported", name)
			}
			b.WriteString(cl.ranges)
			i += 3 + end
		case c == '[':
			if inClass > 0 {
				return "", fmt.Errorf("nested character classes are not supported")
			}
			inClass++
			b.WriteByte(c)
			if i+1 < len(p) && p[i+1] == '^' {
				b.WriteByte('^')
				i++
			}
			if i+1 < len(p) && p[i+1] == ']' {
				b.WriteString(`\]`)
				i++
			}
		case c == ']' && inClass > 0:
			inClass--
			b.WriteByte(c)
		case inClass > 0:
			b.WriteByte(c)
		case c == '(' && strings.HasPrefix(p[i:], "(?"):
			// Inline flags: Ruby's m is regexp2's s.
			j := i + 2
			for j < len(p) && strings.IndexByte("imx-", p[j]) >= 0 {
				j++
			}
			if j > i+2 && j < len(p) && (p[j] == ')' || p[j] == ':') {
				b.WriteString("(?" + strings.ReplaceAll(p[i+2:j], "m", "s") + p[j:j+1])
				i = j
				continue
			}
			b.WriteString("(?")
			i++
		case c == '*' || c == '+' || c == '?':
			if wasQuantified {
				if c == '+' { // possessive: the same as an atomic group
					out := b.String()
					b.Reset()
					b.WriteString(out[:atom] + "(?>" + out[atom:] + ")")
					continue
				}
				b.WriteByte(c) // lazy
				continue
			}
			b.WriteByte(c)
			quantified = c != '?' || (i > 0 && p[i-1] != '(')
		case c == '{':
			end := strings.IndexByte(p[i:], '}')
			if end > 1 && isRepeat(p[i+1:i+end]) {
				body := p[i+1 : i+end]
				if strings.HasPrefix(body, ",") {
					body = "0" + body
				}
				b.WriteString("{" + body + "}")
				i += end
				quantified = true
				continue
			}
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	return b.String(), nil
}

func isRepeat(s string) bool {
	lo, hi, comma := strings.Cut(s, ",")
	num := func(t string) bool {
		_, err := strconv.Atoi(t)
		return err == nil
	}
	if !comma {
		return num(lo)
	}
	return (lo == "" || num(lo)) && (hi == "" || num(hi)) && lo+hi != ""
}

// Match is one match, with offsets in runes.
type Match struct {
	m     *regexp2.Match
	re    *Regexp
	input []rune
}

// Find returns the first match, or nil.
func (r *Regexp) Find(s string) (*Match, error) {
	in := []rune(s)
	m, err := r.re.FindRunesMatch(in)
	if err != nil || m == nil {
		return nil, err
	}
	return &Match{m: m, re: r, input: in}, nil
}

// All returns every match, as Ruby's String#scan walks them.
func (r *Regexp) All(s string) ([]*Match, error) {
	in := []rune(s)
	var out []*Match
	m, err := r.re.FindRunesMatch(in)
	for {
		if err != nil {
			return nil, err
		}
		if m == nil {
			return out, nil
		}
		out = append(out, &Match{m: m, re: r, input: in})
		m, err = r.re.FindNextMatch(m)
	}
}

// Test reports whether s matches.
func (r *Regexp) Test(s string) (bool, error) {
	m, err := r.Find(s)
	return m != nil, err
}

// Names returns the named capture groups.
func (r *Regexp) Names() []string {
	var out []string
	for _, n := range r.re.GetGroupNames() {
		if _, err := strconv.Atoi(n); err != nil {
			out = append(out, n)
		}
	}
	return out
}

// Size is the number of groups plus the whole match.
func (m *Match) Size() int { return len(m.re.re.GetGroupNumbers()) }

// Group returns group i, and false when it did not take part.
func (m *Match) Group(i int) (string, bool) {
	if i < 0 {
		i += m.Size()
	}
	g := m.m.GroupByNumber(i)
	if g == nil || len(g.Captures) == 0 {
		return "", false
	}
	return g.String(), true
}

// Named returns the named group.
func (m *Match) Named(name string) (string, bool) {
	g := m.m.GroupByName(name)
	if g == nil || len(g.Captures) == 0 {
		return "", false
	}
	return g.String(), true
}

// Index is Ruby's MatchData#[] with a number or a name; nil when absent.
func (m *Match) Index(key any) (any, error) {
	switch k := key.(type) {
	case int:
		if s, ok := m.Group(k); ok {
			return s, nil
		}
		return nil, nil
	case string:
		for _, n := range m.re.Names() {
			if n == k {
				if s, ok := m.Named(k); ok {
					return s, nil
				}
				return nil, nil
			}
		}
		return nil, fmt.Errorf("undefined group name reference: %s", k)
	}
	return nil, fmt.Errorf("bad capture index %v", key)
}

// Pre is the text before the match.
func (m *Match) Pre() string { return string(m.input[:m.m.RuneIndex]) }

// Post is the text after the match.
func (m *Match) Post() string { return string(m.input[m.m.RuneIndex+m.m.RuneLength:]) }

// Replace substitutes each match (or only the first) with what repl returns.
func (r *Regexp) Replace(s string, first bool, repl func(*Match) (string, error)) (string, error) {
	matches, err := r.All(s)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	in := []rune(s)
	last := 0
	for _, m := range matches {
		start, end := m.m.RuneIndex, m.m.RuneIndex+m.m.RuneLength
		if start < last {
			continue
		}
		b.WriteString(string(in[last:start]))
		out, err := repl(m)
		if err != nil {
			return "", err
		}
		b.WriteString(out)
		last = end
		if first {
			break
		}
	}
	b.WriteString(string(in[last:]))
	return b.String(), nil
}

// Expand expands a Ruby replacement string: \1, \&, \0, \k<name>, \`, \', \+.
func (m *Match) Expand(repl string) string {
	var b strings.Builder
	for i := 0; i < len(repl); i++ {
		c := repl[i]
		if c != '\\' || i+1 >= len(repl) {
			b.WriteByte(c)
			continue
		}
		i++
		n := repl[i]
		switch {
		case n >= '1' && n <= '9':
			s, _ := m.Group(int(n - '0'))
			if int(n-'0') < m.Size() {
				b.WriteString(s)
			}
		case n == '&' || n == '0':
			s, _ := m.Group(0)
			b.WriteString(s)
		case n == '`':
			b.WriteString(m.Pre())
		case n == '\'':
			b.WriteString(m.Post())
		case n == '+':
			for g := m.Size() - 1; g > 0; g-- {
				if s, ok := m.Group(g); ok {
					b.WriteString(s)
					break
				}
			}
		case n == '\\':
			b.WriteByte('\\')
		case n == 'k' && i+1 < len(repl) && repl[i+1] == '<':
			end := strings.IndexByte(repl[i+2:], '>')
			if end < 0 {
				b.WriteString(`\k`)
				continue
			}
			s, _ := m.Named(repl[i+2 : i+2+end])
			b.WriteString(s)
			i += 2 + end
		default:
			b.WriteByte('\\')
			b.WriteByte(n)
		}
	}
	return b.String()
}
