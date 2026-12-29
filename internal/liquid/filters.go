package liquid

import (
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"html"
	"math"
	"math/big"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	sl "github.com/Notifuse/liquidgo/v5/liquid"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/extract"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/rubyre"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

type filter = func(ctx *sl.Context, input any, args []any) (any, error)

func arg(args []any, i int) any {
	if i < len(args) {
		return args[i]
	}
	return nil
}

func text(v any) string { return value.ToS(toValue(v)) }

// of adapts a filter that only reads strings.
func of(fn func(s string) any) filter {
	return func(_ *sl.Context, input any, _ []any) (any, error) { return fn(text(input)), nil }
}

func digest(h func() hash.Hash) filter {
	return func(_ *sl.Context, input any, args []any) (any, error) {
		var w hash.Hash
		if len(args) > 0 {
			w = hmac.New(h, []byte(text(args[0])))
		} else {
			w = h()
		}
		w.Write([]byte(text(input)))
		return hex.EncodeToString(w.Sum(nil)), nil
	}
}

func filterDefs() []sl.FilterDef {
	std := &sl.StandardFilters{}
	all := map[string]filter{
		"md5":         digest(md5.New),
		"sha1":        digest(sha1.New),
		"sha256":      digest(sha256.New),
		"hmac_sha1":   digest(sha1.New),
		"hmac_sha256": digest(sha256.New),
		"hex_encode":  of(func(s string) any { return hex.EncodeToString([]byte(s)) }),
		"hex_decode": of(func(s string) any {
			if len(s)%2 == 1 {
				s += "0"
			}
			b, err := hex.DecodeString(s)
			if err != nil {
				return ""
			}
			return string(b)
		}),
		"liquid_escape": of(func(s string) any {
			return strings.NewReplacer("{{", "{{ '{{' }}", "{%", "{{ '{%' }}").Replace(s)
		}),
		"unescape": of(func(s string) any { return unescapeHTML(s) }),
		// Ruby's case mapping is the full one: "ß".upcase is "SS".
		"upcase": of(func(s string) any { return cases.Upper(language.Und).String(s) }),
		"sort": func(_ *sl.Context, input any, args []any) (any, error) {
			if err := comparable_(toValue(input), arg(args, 0)); err != nil {
				return nil, err
			}
			return std.Sort(input, arg(args, 0))
		},
		"to_xpath": of(func(s string) any { return toXPath(s) }),
		"uri_escape": func(_ *sl.Context, input any, _ []any) (any, error) {
			switch v := input.(type) {
			case nil:
				return nil, nil
			case string:
				return url.QueryEscape(v), nil
			}
			return input, nil
		},
		"to_uri": func(_ *sl.Context, input any, args []any) (any, error) {
			return toURI(text(input), text(arg(args, 0))), nil
		},
		"uri_expand": func(ctx *sl.Context, input any, _ []any) (any, error) {
			s := stateOf(ctx)
			if s.scope.Expand == nil {
				return text(input), nil
			}
			return s.scope.Expand(s.goCtx, text(input)), nil
		},
		"rebase_hrefs": func(_ *sl.Context, input any, args []any) (any, error) {
			return extract.RebaseHrefs(text(input), text(arg(args, 0))), nil
		},
		"regex_extract": func(_ *sl.Context, input any, args []any) (any, error) {
			re, err := rubyre.Compile(text(arg(args, 0)), false)
			if err != nil {
				return nil, sl.NewArgumentError(err.Error())
			}
			index := arg(args, 1)
			if index == nil {
				index = 0
			}
			m, err := re.Find(text(input))
			if err != nil || m == nil {
				return nil, err
			}
			v, err := m.Index(toValue(index))
			if err != nil {
				return nil, nil // Huginn rescues IndexError
			}
			return v, nil
		},
		"regex_replace":       regexFilter(false),
		"regex_replace_first": regexFilter(true),
		"json": func(_ *sl.Context, input any, _ []any) (any, error) {
			return value.Dump(toValue(input)), nil
		},
		"fromjson": func(_ *sl.Context, input any, _ []any) (any, error) {
			v, err := value.Decode([]byte(text(input)))
			if err != nil {
				return nil, nil
			}
			return v, nil
		},
		"as_object": func(ctx *sl.Context, input any, _ []any) (any, error) {
			s := stateOf(ctx)
			s.object, s.thrown = toValue(input), true
			return nil, errThrown
		},
		"group_by": func(_ *sl.Context, input any, args []any) (any, error) {
			list, ok := toValue(input).([]any)
			if !ok {
				return input, nil
			}
			var groups []any
			for _, item := range list {
				key := property(item, text(arg(args, 0)))
				var group *value.Map
				for _, g := range groups {
					if value.Equal(g.(*value.Map).Get("name"), key) {
						group = g.(*value.Map)
					}
				}
				if group == nil {
					group = value.NewMap("name", key, "items", []any{})
					groups = append(groups, group)
				}
				group.Set("items", append(group.Get("items").([]any), item))
			}
			return groups, nil
		},
		"date": func(ctx *sl.Context, input any, args []any) (any, error) {
			format := text(arg(args, 0))
			if format == "" {
				return input, nil
			}
			t, ok := toTime(input, stateOf(ctx).now())
			if !ok {
				return input, nil
			}
			// A time known only by its offset has no zone name in Ruby.
			if name, _ := t.Zone(); name == "" {
				format = zoneName.ReplaceAllStringFunc(format, func(m string) string {
					if m == "%%" {
						return m
					}
					return ""
				})
				if format == "" {
					return "", nil
				}
			}
			return std.Date(t, format), nil
		},
		"size": func(_ *sl.Context, input any, _ []any) (any, error) {
			switch v := input.(type) {
			case *value.Map:
				return v.Len(), nil
			case string:
				return utf8.RuneCountInString(v), nil
			case []any:
				return len(v), nil
			case int:
				return 8, nil // Ruby's Integer#size, in bytes
			}
			return std.Size(input), nil
		},

		// Ruby keeps a float a float, so 10 | times: 1.0 is "10.0".
		"plus": func(_ *sl.Context, input any, args []any) (any, error) {
			return float(std.Plus(input, arg(args, 0))), nil
		},
		"minus": func(_ *sl.Context, input any, args []any) (any, error) {
			return float(std.Minus(input, arg(args, 0))), nil
		},
		"times": func(_ *sl.Context, input any, args []any) (any, error) {
			return float(std.Times(input, arg(args, 0))), nil
		},
		"divided_by": func(_ *sl.Context, input any, args []any) (any, error) {
			v, err := std.DividedBy(input, arg(args, 0))
			return float(v), err
		},
		"modulo": func(_ *sl.Context, input any, args []any) (any, error) {
			v, err := std.Modulo(input, arg(args, 0))
			return float(v), err
		},
		"abs": func(_ *sl.Context, input any, _ []any) (any, error) { return float(std.Abs(input)), nil },
		"at_least": func(_ *sl.Context, input any, args []any) (any, error) {
			return float(std.AtLeast(input, arg(args, 0))), nil
		},
		"at_most": func(_ *sl.Context, input any, args []any) (any, error) {
			return float(std.AtMost(input, arg(args, 0))), nil
		},
		"round": func(_ *sl.Context, input any, args []any) (any, error) {
			n := arg(args, 0)
			if n == nil {
				n = 0
			}
			v, err := std.Round(input, n)
			// Ruby rounds to tens and above with a whole number.
			if places, ok := v.(float64); ok && value.ToF(n) < 0 {
				return int(places), err
			}
			return float(v), err
		},
		"sum": func(_ *sl.Context, input any, args []any) (any, error) {
			v, err := std.Sum(input, arg(args, 0))
			return float(v), err
		},
	}
	for name, fn := range rubyText() {
		all[name] = fn
	}
	for name, select_ := range selectors {
		all[name] = selection(select_)
	}
	defs := make([]sl.FilterDef, 0, len(all))
	for name, fn := range all {
		defs = append(defs, sl.Filter(name, func(ctx *sl.Context, input any, args ...any) (any, error) {
			return fn(ctx, input, args)
		}))
	}
	return defs
}

func float(v any) any {
	if f, ok := v.(float64); ok {
		return value.Number(f)
	}
	return v
}

func property(item any, name string) any {
	if m, ok := item.(*value.Map); ok {
		return m.Get(name)
	}
	return nil
}

// selectors are where, reject, has, find and find_index, with Ruby's == and
// truthiness: liquidgo counts "" and [] as false and "10" as equal to 10.
var selectors = map[string]func(list []any, match []bool) any{
	"where":  func(l []any, m []bool) any { return keep(l, m, true) },
	"reject": func(l []any, m []bool) any { return keep(l, m, false) },
	"has": func(_ []any, m []bool) any {
		for _, ok := range m {
			if ok {
				return true
			}
		}
		return false
	},
	"find": func(l []any, m []bool) any {
		for i, ok := range m {
			if ok {
				return l[i]
			}
		}
		return nil
	},
	"find_index": func(_ []any, m []bool) any {
		for i, ok := range m {
			if ok {
				return i
			}
		}
		return nil
	},
}

func keep(list []any, match []bool, want bool) any {
	out := []any{}
	for i, v := range list {
		if match[i] == want {
			out = append(out, v)
		}
	}
	return out
}

func selection(choose func([]any, []bool) any) filter {
	return func(_ *sl.Context, input any, args []any) (any, error) {
		var list []any
		switch v := toValue(input).(type) {
		case []any:
			list = v
		case nil:
		default:
			list = []any{v}
		}
		name := text(arg(args, 0))
		target := toValue(arg(args, 1))
		match := make([]bool, len(list))
		for i, item := range list {
			v := property(item, name)
			if target == nil {
				match[i] = v != nil && v != false
			} else {
				match[i] = value.Equal(v, target)
			}
		}
		return choose(list, match), nil
	}
}

var replacementEscape = regexp.MustCompile(`(?s)\\(?:([0-9+&` + "`" + `'\\]|k<[\p{L}\p{N}_]+>)|u\{([0-9A-Fa-f]+)\}|x([0-9A-Fa-f]{2})|(.))`)

// unescapeReplacement is Huginn's unescape_replacement.
func unescapeReplacement(s string) string {
	return replacementEscape.ReplaceAllStringFunc(s, func(m string) string {
		g := replacementEscape.FindStringSubmatch(m)
		var c string
		switch {
		case g[1] != "":
			return m
		case g[2] != "" || g[3] != "":
			n, err := strconv.ParseUint(g[2]+g[3], 16, 32)
			if err != nil || n > math.MaxInt32 {
				return ""
			}
			c = string(rune(n))
		default:
			switch g[4] {
			case "a":
				return "\a"
			case "b":
				return "\b"
			case "e":
				return "\x1b"
			case "f":
				return "\f"
			case "n":
				return "\n"
			case "r":
				return "\r"
			case "s":
				return " "
			case "t":
				return "\t"
			case "v":
				return "\v"
			}
			return g[4]
		}
		if c == `\` {
			return `\\`
		}
		return c
	})
}

func regexFilter(first bool) filter {
	return func(_ *sl.Context, input any, args []any) (any, error) {
		re, err := rubyre.Compile(text(arg(args, 0)), false)
		if err != nil {
			return nil, sl.NewArgumentError(err.Error())
		}
		replacement := unescapeReplacement(text(arg(args, 1)))
		return re.Replace(text(input), first, func(m *rubyre.Match) (string, error) {
			return m.Expand(replacement), nil
		})
	}
}

func toXPath(s string) string {
	var parts []string
	for len(s) > 0 {
		// Ruby's scan takes a run without " first, else a run without '.
		stop := byte('"')
		if s[0] == '"' {
			stop = '\''
		}
		n := strings.IndexByte(s, stop)
		if n < 0 {
			n = len(s)
		}
		part := s[:n]
		s = s[n:]
		if strings.Contains(part, `"`) {
			parts = append(parts, "'"+part+"'")
		} else {
			parts = append(parts, `"`+part+`"`)
		}
	}
	switch len(parts) {
	case 0:
		return `""`
	case 1:
		return parts[0]
	}
	return "concat(" + strings.Join(parts, ", ") + ")"
}

// uriValue is what to_uri returns: it prints as the address and gives its parts.
type uriValue struct{ u *url.URL }

func (v uriValue) String() string { return v.u.String() }

// LiquidGet gives the parts, as Huginn's URI drop.
func (v uriValue) LiquidGet(_ *sl.Context, key string) (any, bool, error) {
	some := func(s string) (any, bool, error) {
		if s == "" {
			return nil, true, nil
		}
		return s, true, nil
	}
	u := v.u
	switch key {
	case "scheme":
		return some(u.Scheme)
	case "userinfo":
		return some(u.User.String())
	case "host":
		return some(u.Hostname())
	case "port":
		if p, err := strconv.Atoi(u.Port()); err == nil {
			return p, true, nil
		}
		if p, ok := defaultPorts[u.Scheme]; ok {
			return p, true, nil
		}
		return nil, true, nil
	case "path":
		if u.Opaque != "" {
			return nil, true, nil
		}
		return u.EscapedPath(), true, nil
	case "opaque":
		return some(u.Opaque)
	case "query":
		return some(u.RawQuery)
	case "fragment":
		return some(u.EscapedFragment())
	}
	return nil, false, nil
}

var (
	defaultPorts = map[string]int{"http": 80, "https": 443, "ftp": 21, "ws": 80, "wss": 443}
	uriUnsafe    = regexp.MustCompile(`[^\-_.!~*'()a-zA-Z0-9;/?:@&=+$,\[\]#%]+`)
)

// parseURI is Huginn's normalize_uri: characters a URI cannot hold are
// percent-encoded first.
func parseURI(s string) (*url.URL, error) {
	escaped := uriUnsafe.ReplaceAllStringFunc(s, func(m string) string {
		var b strings.Builder
		for _, c := range []byte(m) {
			fmt.Fprintf(&b, "%%%02X", c)
		}
		return b.String()
	})
	u, err := url.Parse(escaped)
	if err != nil {
		return nil, err
	}
	if p := u.Port(); p != "" && strconv.Itoa(defaultPorts[u.Scheme]) == p {
		u.Host = strings.TrimSuffix(u.Host, ":"+p)
	}
	if strings.ContainsAny(u.Host, "[]") && !strings.HasPrefix(u.Host, "[") {
		return nil, errors.New("bad host")
	}
	return u, nil
}

func toURI(s, base string) any {
	u, err := parseURI(s)
	if err != nil {
		return nil
	}
	if base != "" {
		b, err := parseURI(base)
		if err != nil || !b.IsAbs() {
			return nil
		}
		u = b.ResolveReference(u)
	}
	return uriValue{u}
}

var timeLayouts = []string{
	time.RFC3339Nano, "2006-01-02T15:04:05.999999999Z0700", "2006-01-02 15:04:05.999999999 -0700",
	"2006-01-02 15:04:05.999999999 -07:00", "2006-01-02 15:04:05.999999999 MST",
	"2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05.999999999", "2006-01-02T15:04", "2006-01-02 15:04",
	"2006-01-02", "2006/01/02 15:04:05", "2006/01/02", "20060102",
	time.RFC1123Z, time.RFC1123, time.RFC850, time.ANSIC, time.UnixDate,
	"2 January 2006 15:04:05", "2 January 2006 15:04", "2 January 2006", "2 Jan 2006",
	"January 2, 2006 15:04:05", "January 2, 2006 15:04", "January 2, 2006", "Jan 2, 2006", "January 2 2006", "Jan 2 2006",
	"Mon, 2 Jan 2006 15:04:05 -0700", "Mon, 2 Jan 2006 15:04:05 MST",
}

var zoneName = regexp.MustCompile(`%%|%[-_0^#]*[0-9]*Z`)

// zones are the names Ruby's Time.parse knows that Go does not, in seconds
// east of UTC.
var zones = map[string]int{
	"EST": -5 * 3600, "EDT": -4 * 3600, "CST": -6 * 3600, "CDT": -5 * 3600,
	"MST": -7 * 3600, "MDT": -6 * 3600, "PST": -8 * 3600, "PDT": -7 * 3600,
	"BST": 3600, "CET": 3600, "CEST": 2 * 3600, "IST": 19800, "JST": 9 * 3600,
}

// asRuby mends the zone of a parsed time: GMT is UTC, and Go gives a zone name
// it does not know the offset 0.
func asRuby(t time.Time, zone *time.Location) time.Time {
	name, offset := t.Zone()
	if offset != 0 || t.Location() == time.UTC {
		return t
	}
	if name == "GMT" || name == "UT" {
		return t.UTC()
	}
	east, known := zones[name]
	if !known {
		return t
	}
	real := time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.FixedZone("", east))
	if _, local := real.In(zone).Zone(); local == east {
		return real.In(zone)
	}
	return real
}

// toTime is Liquid's to_date, with the common forms Ruby's Time.parse reads.
func toTime(v any, now time.Time) (time.Time, bool) {
	zone := now.Location()
	switch x := v.(type) {
	case time.Time:
		return x, true
	case int:
		return time.Unix(int64(x), 0).In(zone), true
	case float64:
		return time.Unix(int64(x), 0).In(zone), true
	case value.Float:
		return time.Unix(int64(x), 0).In(zone), true
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return time.Time{}, false
		}
		if l := strings.ToLower(s); l == "now" || l == "today" {
			return now, true
		}
		if n, err := strconv.ParseInt(s, 10, 64); err == nil && len(s) != 8 {
			return time.Unix(n, 0).In(zone), true
		}
		for _, layout := range timeLayouts {
			if t, err := time.ParseInLocation(layout, s, zone); err == nil {
				return asRuby(t, zone), true
			}
		}
		for _, layout := range []string{"15:04:05", "15:04"} {
			if t, err := time.ParseInLocation(layout, s, zone); err == nil {
				y, m, d := now.Date()
				return time.Date(y, m, d, t.Hour(), t.Minute(), t.Second(), 0, zone), true
			}
		}
	}
	return time.Time{}, false
}

var entity = regexp.MustCompile(`&(apos|amp|quot|gt|lt|#[0-9]+|#[xX][0-9A-Fa-f]+);`)

// unescapeHTML is Ruby's CGI.unescapeHTML, which knows five names and the
// numbers.
func unescapeHTML(s string) string {
	return entity.ReplaceAllStringFunc(s, html.UnescapeString)
}

// comparable_ raises where Ruby's sort does: for values it cannot compare.
func comparable_(input, name any) error {
	list, ok := input.([]any)
	if !ok {
		return nil
	}
	kinds := map[string]bool{}
	for _, item := range list {
		v := item
		if name != nil {
			v = property(item, text(name))
		}
		switch v.(type) {
		case nil:
		case string:
			kinds["string"] = true
		case int, *big.Int, value.Float, float64:
			kinds["number"] = true
		default:
			kinds[fmt.Sprintf("%T", v)] = true
		}
	}
	if len(kinds) > 1 {
		return sl.NewArgumentError("cannot sort values of incompatible types")
	}
	return nil
}
