package scenario

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/extract"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

// methodNames are what Huginn's old JSONPath calls as a method, not a key.
var methodNames = []string{"downcase", "upcase", "strip", "length", "size", "empty?", "present?", "blank?", "first", "last"}

var (
	pathName    = regexp.MustCompile(`^[\p{L}\p{N}_:@-]+`)
	identifier  = regexp.MustCompile(`^[\p{L}_][\p{L}\p{N}_]*$`)
	pathIndex   = regexp.MustCompile(`^-?(0|[1-9][0-9]*)$`)
	pathFromEnd = regexp.MustCompile(`^\(\s*@\.length\s*-\s*([1-9][0-9]*)\s*\)$`)
	allDigits   = regexp.MustCompile(`^[0-9]+$`)
	quotedName  = regexp.MustCompile(`^(?:'([^'"\\\[\],\x00-\x1f]*)'|"([^'"\\\[\],\x00-\x1f]*)")$`)
)

// RewritePath returns the RFC 9535 form of a JSONPath. A valid path comes back
// as it is. The error says why an old-style path cannot be rewritten without
// guessing what it meant.
func RewritePath(path string) (string, error) {
	rest, escaped := strings.CutPrefix(path, "escape ")
	prefix := ""
	if escaped {
		prefix = "escape "
	}
	if extract.CheckJSONPath(rest) == nil {
		return path, nil
	}
	if rest == "." {
		return prefix + "$", nil
	}
	out := strings.Builder{}
	out.WriteString("$")
	name := func(n string) error {
		switch {
		case slices.Contains(methodNames, n):
			return fmt.Errorf("%q may mean a method in the old syntax", n)
		case allDigits.MatchString(n):
			return fmt.Errorf("%q may be a list position or a key: write [%s] or ['%s']", n, n, n)
		case identifier.MatchString(n):
			out.WriteString("." + n)
		default:
			out.WriteString("[" + value.Dump(n) + "]")
		}
		return nil
	}
	i := 0
	if strings.HasPrefix(rest, "$") {
		i = 1
	} else if n := pathName.FindString(rest); n != "" {
		if err := name(n); err != nil {
			return "", err
		}
		i = len(n)
	}
	for i < len(rest) {
		switch {
		case strings.HasPrefix(rest[i:], ".."):
			return "", errors.New("'..' needs checking by hand")
		case rest[i] == '.':
			i++
			switch {
			case i < len(rest) && rest[i] == '[':
			case i < len(rest) && rest[i] == '*':
				out.WriteString(".*")
				i++
			default:
				n := pathName.FindString(rest[i:])
				if n == "" {
					return "", errors.New("there is no name after a dot")
				}
				if err := name(n); err != nil {
					return "", err
				}
				i += len(n)
			}
		case rest[i] == '[':
			end := closingBracket(rest, i)
			if end < 0 {
				return "", errors.New("a '[' is not closed")
			}
			body := strings.TrimFunc(rest[i+1:end], unicode.IsSpace)
			i = end + 1
			switch {
			case body == "*":
				out.WriteString("[*]")
			case pathIndex.MatchString(body):
				if n, err := strconv.ParseInt(body, 10, 64); err != nil || n > 1<<53-1 || n < -(1<<53-1) {
					return "", errors.New("a list position is too large")
				}
				out.WriteString("[" + body + "]")
			case pathFromEnd.MatchString(body):
				out.WriteString("[-" + pathFromEnd.FindStringSubmatch(body)[1] + "]")
			case quotedName.MatchString(body):
				m := quotedName.FindStringSubmatch(body)
				if err := name(m[1] + m[2]); err != nil {
					return "", err
				}
			default:
				return "", fmt.Errorf("[%s] is a filter, a script or a selection that may mean something else in RFC 9535", body)
			}
		default:
			return "", fmt.Errorf("cannot read it from %q on", rest[i:])
		}
	}
	if err := extract.CheckJSONPath(out.String()); err != nil {
		return "", errors.New("it is not a JSONPath that can be read")
	}
	return prefix + out.String(), nil
}

func closingBracket(s string, open int) int {
	depth, quote := 0, byte(0)
	for i := open; i < len(s); i++ {
		switch c := s[i]; {
		case quote != 0:
			if c == '\\' {
				i++
			} else if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '[':
			depth++
		case c == ']':
			if depth--; depth == 0 {
				return i
			}
		}
	}
	return -1
}

var oldMethod = regexp.MustCompile(`(?:\.|\[['"])(downcase|upcase|strip|length|size|empty\?|present\?|blank\?|first|last)\b`)

// legacyDoubt says why a valid path may have meant something else to Huginn's
// old JSONPath, or "".
func legacyDoubt(path string) string {
	switch {
	case strings.Contains(path, "[?"):
		return "a filter can compare differently in the old syntax"
	case oldMethod.MatchString(path):
		return fmt.Sprintf("the old syntax may read %q as a method; here it is a key", oldMethod.FindStringSubmatch(path)[1])
	}
	return ""
}
