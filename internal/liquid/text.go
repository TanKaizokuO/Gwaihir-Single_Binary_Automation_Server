package liquid

import (
	"strings"
	"unicode/utf8"

	sl "github.com/Notifuse/liquidgo/v5/liquid"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

// rubySpace is what Ruby's strip and split call space: no Unicode spaces.
const (
	rubySpace = " \t\n\v\f\r"
	rubyStrip = rubySpace + "\x00"
)

func isRubySpace(r rune) bool { return strings.ContainsRune(rubySpace, r) }

// rubyText are the standard filters where Go and Ruby treat text differently.
func rubyText() map[string]func(*sl.Context, any, []any) (any, error) {
	trim := func(f func(string, string) string) func(*sl.Context, any, []any) (any, error) {
		return func(_ *sl.Context, input any, _ []any) (any, error) {
			return f(sl.ToS(input, nil), rubyStrip), nil
		}
	}
	replace := func(limit int) func(*sl.Context, any, []any) (any, error) {
		return func(_ *sl.Context, input any, args []any) (any, error) {
			with := ""
			if a := arg(args, 1); a != nil {
				with = sl.ToS(a, nil)
			}
			return gsub(sl.ToS(input, nil), sl.ToS(arg(args, 0), nil), with, limit), nil
		}
	}
	return map[string]func(*sl.Context, any, []any) (any, error){
		"strip":         trim(strings.Trim),
		"lstrip":        trim(strings.TrimLeft),
		"rstrip":        trim(strings.TrimRight),
		"replace":       replace(-1),
		"replace_first": replace(1),
		"truncatewords": func(_ *sl.Context, input any, args []any) (any, error) {
			if input == nil {
				return nil, nil
			}
			text := sl.ToS(input, nil)
			limit, tail := 15, "..."
			if a := arg(args, 0); a != nil {
				limit = max(int(value.ToF(a)), 1)
			}
			if len(args) > 1 {
				tail = sl.ToS(args[1], nil)
			}
			words := strings.FieldsFunc(text, isRubySpace)
			// Ruby's split with a limit also counts trailing space as a part.
			trailing := text != "" && isRubySpace(rune(text[len(text)-1]))
			if len(words) < limit || len(words) == limit && !trailing {
				return text, nil
			}
			return strings.Join(words[:limit], " ") + tail, nil
		},
	}
}

// gsub is Ruby's gsub with a plain string to search for, which still reads
// \0, \& and friends in the replacement. A limit of -1 replaces every match.
func gsub(text, search, with string, limit int) string {
	var out strings.Builder
	done := 0 // text written so far
	for from := 0; limit != 0 && from <= len(text); limit-- {
		i := strings.Index(text[from:], search)
		if i < 0 {
			break
		}
		start := from + i
		end := start + len(search)
		out.WriteString(text[done:start])
		for j := 0; j < len(with); j++ {
			if with[j] != '\\' || j+1 == len(with) {
				out.WriteByte(with[j])
				continue
			}
			j++
			switch c := with[j]; {
			case c == '0' || c == '&':
				out.WriteString(search)
			case c == '`':
				out.WriteString(text[:start])
			case c == '\'':
				out.WriteString(text[end:])
			case c == '\\':
				out.WriteByte('\\')
			case c >= '1' && c <= '9' || c == '+':
				// a plain string has no groups
			default:
				out.WriteByte('\\')
				out.WriteByte(c)
			}
		}
		done, from = end, end
		if search == "" {
			// step over one character, or stop at the end
			_, n := utf8.DecodeRuneInString(text[start:])
			from = start + max(n, 1)
		}
	}
	out.WriteString(text[done:])
	return out.String()
}
