// Package value holds the JSON data model of Gwaihir.
//
// Huginn's results depend on two things encoding/json throws away: the order
// of the keys of an object (Ruby hashes keep it, and Liquid prints it) and the
// difference between 10 and 10.0. A value is nil, bool, string, int,
// *big.Int, Float, float64, []any or *Map.
package value

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Notifuse/liquidgo/v5/liquid"
)

// Map is an object that remembers the order its keys were added in.
type Map struct {
	keys []string
	m    map[string]any
}

// NewMap builds a Map from alternating keys and values.
func NewMap(pairs ...any) *Map {
	m := &Map{m: map[string]any{}}
	for i := 0; i+1 < len(pairs); i += 2 {
		m.Set(pairs[i].(string), pairs[i+1])
	}
	return m
}

// Len returns the number of keys.
func (m *Map) Len() int {
	if m == nil {
		return 0
	}
	return len(m.keys)
}

// Keys returns the keys in order.
func (m *Map) Keys() []string {
	if m == nil {
		return nil
	}
	return m.keys
}

// Lookup returns the value of key.
func (m *Map) Lookup(key string) (any, bool) {
	if m == nil {
		return nil, false
	}
	v, ok := m.m[key]
	return v, ok
}

// Get returns the value of key, or nil.
func (m *Map) Get(key string) any {
	v, _ := m.Lookup(key)
	return v
}

// Set adds or replaces key.
func (m *Map) Set(key string, v any) {
	if m.m == nil {
		m.m = map[string]any{}
	}
	if _, ok := m.m[key]; !ok {
		m.keys = append(m.keys, key)
	}
	m.m[key] = v
}

// Delete removes key.
func (m *Map) Delete(key string) {
	if _, ok := m.Lookup(key); !ok {
		return
	}
	delete(m.m, key)
	for i, k := range m.keys {
		if k == key {
			m.keys = append(m.keys[:i:i], m.keys[i+1:]...)
			break
		}
	}
}

// Clone returns a shallow copy.
func (m *Map) Clone() *Map {
	out := NewMap()
	for _, k := range m.Keys() {
		out.Set(k, m.m[k])
	}
	return out
}

// Merge returns a copy of m with the keys of other set on it, as Ruby's
// Hash#merge.
func (m *Map) Merge(other *Map) *Map {
	out := m.Clone()
	for _, k := range other.Keys() {
		out.Set(k, other.m[k])
	}
	return out
}

// MarshalJSON writes the keys in order.
func (m *Map) MarshalJSON() ([]byte, error) { return []byte(Dump(m)), nil }

// UnmarshalJSON keeps the order of the keys.
func (m *Map) UnmarshalJSON(b []byte) error {
	v, err := Decode(b)
	if err != nil {
		return err
	}
	o, ok := v.(*Map)
	if !ok {
		return errors.New("value: not a JSON object")
	}
	*m = *o
	return nil
}

// LiquidGet lets a template read a key, with Ruby's size, first and last.
func (m *Map) LiquidGet(_ *liquid.Context, key string) (any, bool, error) {
	if v, ok := m.Lookup(key); ok {
		return v, true, nil
	}
	switch key {
	case "size":
		return m.Len(), true, nil
	case "first":
		if m.Len() > 0 {
			return []any{m.keys[0], m.m[m.keys[0]]}, true, nil
		}
	}
	return nil, false, nil
}

// Each yields [key, value] pairs, as Ruby's Hash#each.
func (m *Map) Each(fn func(any)) {
	for _, k := range m.Keys() {
		fn([]any{k, m.m[k]})
	}
}

// Count returns the number of keys, for Liquid.
func (m *Map) Count() int { return m.Len() }

// String is what Ruby's Liquid prints for a hash.
func (m *Map) String() string { return Inspect(m) }

// Float is a whole-valued or arithmetic float. Ruby writes 2.0 as "2.0".
type Float float64

// ToNumber lets Liquid do arithmetic with a Float.
func (f Float) ToNumber() any { return float64(f) }

// String writes the float as Ruby's Float#to_s.
func (f Float) String() string { return FormatFloat(float64(f)) }

// MarshalJSON keeps the ".0".
func (f Float) MarshalJSON() ([]byte, error) { return []byte(jsonFloat(float64(f))), nil }

// jsonFloat is how Ruby's JSON.dump writes a float, which is not how to_s
// writes it: 1e+22 and 0.00001, not 1.0e+22 and 1.0e-05.
func jsonFloat(f float64) string {
	if math.IsInf(f, 0) || math.IsNaN(f) {
		return FormatFloat(f) // Ruby raises; this keeps the value visible
	}
	s := strconv.FormatFloat(f, 'e', -1, 64)
	sign := ""
	if s[0] == '-' {
		sign, s = "-", s[1:]
	}
	mant, e, _ := strings.Cut(s, "e")
	exp, _ := strconv.Atoi(e)
	digits := strings.Replace(mant, ".", "", 1)
	k := exp - (len(digits) - 1) // the value is digits * 10^k
	abs := max(exp, -exp)
	switch {
	case k >= 0 && abs < 15:
		return sign + digits + strings.Repeat("0", k) + ".0"
	case k < 0 && (k > -7 || abs < 10):
		if at := len(digits) + k; at > 0 {
			return sign + digits[:at] + "." + digits[at:]
		} else {
			return sign + "0." + strings.Repeat("0", -at) + digits
		}
	}
	if len(digits) > 1 {
		digits = digits[:1] + "." + digits[1:]
	}
	if exp < 0 {
		return sign + digits + "e-" + strconv.Itoa(-exp)
	}
	return sign + digits + "e+" + strconv.Itoa(exp)
}

// FormatFloat is Ruby's Float#to_s.
func FormatFloat(f float64) string {
	switch {
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	case math.IsNaN(f):
		return "NaN"
	}
	if a := math.Abs(f); a != 0 && (a >= 1e16 || a < 1e-4) {
		s := strconv.FormatFloat(f, 'e', -1, 64)
		mant, exp, _ := strings.Cut(s, "e")
		if !strings.Contains(mant, ".") {
			mant += ".0"
		}
		return mant + "e" + exp
	}
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

// Number turns a float into the value that prints as Ruby would print it.
func Number(f float64) any {
	if f == math.Trunc(f) || math.IsNaN(f) || math.Abs(f) < 1e-4 {
		return Float(f)
	}
	return f
}

// Decode reads one JSON document.
func Decode(b []byte) (any, error) {
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.UseNumber()
	v, err := decodeValue(dec, 0)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("value: unexpected text after the JSON document")
	}
	return v, nil
}

const maxDepth = 200

func decodeValue(dec *json.Decoder, depth int) (any, error) {
	if depth > maxDepth {
		return nil, errors.New("value: JSON nested too deep")
	}
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			m := NewMap()
			for dec.More() {
				k, err := dec.Token()
				if err != nil {
					return nil, err
				}
				key, ok := k.(string)
				if !ok {
					return nil, errors.New("value: object key is not a string")
				}
				v, err := decodeValue(dec, depth+1)
				if err != nil {
					return nil, err
				}
				m.Set(key, v)
			}
			_, err := dec.Token()
			return m, err
		case '[':
			a := []any{}
			for dec.More() {
				v, err := decodeValue(dec, depth+1)
				if err != nil {
					return nil, err
				}
				a = append(a, v)
			}
			_, err := dec.Token()
			return a, err
		}
		return nil, fmt.Errorf("value: unexpected %q", t)
	case json.Number:
		s := t.String()
		if !strings.ContainsAny(s, ".eE") {
			if i, err := strconv.Atoi(s); err == nil {
				return i, nil
			}
			// Ruby keeps every digit of a large integer.
			if i, ok := new(big.Int).SetString(s, 10); ok && len(s) <= 1000 {
				return i, nil
			}
		}
		f, err := t.Float64()
		if err != nil {
			return nil, err
		}
		return Number(f), nil
	}
	return tok, nil
}

// Dump writes JSON as Ruby's JSON.dump: compact, keys in order, no HTML
// escaping.
func Dump(v any) string {
	var b strings.Builder
	dump(&b, v)
	return b.String()
}

func dump(b *strings.Builder, v any) {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		b.WriteString(strconv.FormatBool(x))
	case string:
		dumpString(b, x)
	case int:
		b.WriteString(strconv.Itoa(x))
	case *big.Int:
		b.WriteString(x.String())
	case Float:
		b.WriteString(jsonFloat(float64(x)))
	case float64:
		b.WriteString(jsonFloat(x))
	case []any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			dump(b, e)
		}
		b.WriteByte(']')
	case []string:
		a := make([]any, len(x))
		for i, s := range x {
			a[i] = s
		}
		dump(b, a)
	case *Map:
		b.WriteByte('{')
		for i, k := range x.Keys() {
			if i > 0 {
				b.WriteByte(',')
			}
			dumpString(b, k)
			b.WriteByte(':')
			dump(b, x.m[k])
		}
		b.WriteByte('}')
	case map[string]any:
		dump(b, FromPlain(x))
	default:
		j, err := json.Marshal(x)
		if err != nil {
			dumpString(b, fmt.Sprint(x))
			return
		}
		b.Write(j)
	}
}

func dumpString(b *strings.Builder, s string) {
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				fmt.Fprintf(b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
}

// Inspect writes a value as Liquid 5 writes it inside a hash or an array.
func Inspect(v any) string {
	var b strings.Builder
	inspect(&b, v, "=>")
	return b.String()
}

// RubyToS is Ruby's own to_s, which since 3.4 writes {"a" => 1}; Liquid still
// writes {"a"=>1}.
func RubyToS(v any) string {
	switch v.(type) {
	case []any, *Map:
		var b strings.Builder
		inspect(&b, v, " => ")
		return b.String()
	}
	return ToS(v)
}

func inspect(b *strings.Builder, v any, arrow string) {
	switch x := v.(type) {
	case nil:
		b.WriteString("nil")
	case string:
		inspectString(b, x)
	case []any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteString(", ")
			}
			inspect(b, e, arrow)
		}
		b.WriteByte(']')
	case *Map:
		b.WriteByte('{')
		for i, k := range x.Keys() {
			if i > 0 {
				b.WriteString(", ")
			}
			inspectString(b, k)
			b.WriteString(arrow)
			inspect(b, x.m[k], arrow)
		}
		b.WriteByte('}')
	case float64:
		b.WriteString(FormatFloat(x))
	default:
		fmt.Fprint(b, x)
	}
}

func inspectString(b *strings.Builder, s string) {
	b.WriteByte('"')
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		i += n
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case 0x1b:
			b.WriteString(`\e`)
		case '#':
			if i < len(s) && (s[i] == '{' || s[i] == '$' || s[i] == '@') {
				b.WriteByte('\\')
			}
			b.WriteByte('#')
		default:
			if unicode.IsPrint(r) {
				b.WriteRune(r)
			} else {
				fmt.Fprintf(b, `\u%04X`, r)
			}
		}
	}
	b.WriteByte('"')
}

// Plain converts to the types encoding/json produces, for libraries that only
// read map[string]any. Key order is lost.
func Plain(v any) any {
	switch x := v.(type) {
	case *Map:
		out := make(map[string]any, x.Len())
		for _, k := range x.Keys() {
			out[k] = Plain(x.m[k])
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = Plain(e)
		}
		return out
	case Float:
		return float64(x)
	case *big.Int:
		f, _ := x.Float64()
		return f
	}
	return v
}

// FromPlain converts maps with no order to Maps with sorted keys.
func FromPlain(v any) any {
	switch x := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		m := NewMap()
		for _, k := range keys {
			m.Set(k, FromPlain(x[k]))
		}
		return m
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = FromPlain(e)
		}
		return out
	case float64:
		return Number(x)
	}
	return v
}

// Equal is Ruby's ==: key order does not matter and 1 == 1.0.
func Equal(a, b any) bool {
	switch x := a.(type) {
	case *Map:
		y, ok := b.(*Map)
		if !ok || x.Len() != y.Len() {
			return false
		}
		for _, k := range x.Keys() {
			v, ok := y.Lookup(k)
			if !ok || !Equal(x.m[k], v) {
				return false
			}
		}
		return true
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !Equal(x[i], y[i]) {
				return false
			}
		}
		return true
	case int, *big.Int, Float, float64:
		xf, _ := asFloat(a)
		yf, ok := asFloat(b)
		return ok && xf == yf
	}
	return a == b
}

func asFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case Float:
		return float64(x), true
	case float64:
		return x, true
	case *big.Int:
		f, _ := x.Float64()
		return f, true
	}
	return 0, false
}

// ToS is Ruby's to_s for a JSON value.
func ToS(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		return FormatFloat(x)
	case []any, *Map:
		return Inspect(x)
	}
	return fmt.Sprint(v)
}

// ToF is Ruby's to_f: the leading number of a string, 0 when there is none.
func ToF(v any) float64 {
	if f, ok := asFloat(v); ok {
		return f
	}
	s := strings.TrimLeft(ToS(v), " \t\r\n\f\v")
	end, seenDigit, seenDot, seenExp := 0, false, false, false
scan:
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= '9':
			seenDigit = true
			end = i + 1
		case (c == '+' || c == '-') && (i == 0 || s[i-1] == 'e' || s[i-1] == 'E'):
		case c == '_' && i > 0 && s[i-1] >= '0' && s[i-1] <= '9':
		case c == '.' && !seenDot && !seenExp && seenDigit && i+1 < len(s) && s[i+1] >= '0' && s[i+1] <= '9':
			seenDot = true
		case (c == 'e' || c == 'E') && !seenExp && seenDigit:
			seenExp = true
		default:
			break scan
		}
	}
	f, err := strconv.ParseFloat(strings.ReplaceAll(s[:end], "_", ""), 64)
	if err != nil {
		return 0
	}
	return f
}
