package value

import (
	"math/big"
	"slices"
	"strings"
)

// Stored returns v as it is after a trip through Huginn's database, which on
// MySQL keeps event payloads and agent options in JSON columns: the keys of
// every object sorted by length and then by bytes, and whole numbers that do
// not fit 64 bits turned into floats. v itself is not changed.
//
// The store calls it when it saves a payload, agent options or memory, and a
// dry run calls it on what it did not read from the store.
func Stored(v any) any {
	switch x := v.(type) {
	case *Map:
		if x == nil {
			return x
		}
		keys := slices.Clone(x.keys)
		slices.SortFunc(keys, func(a, b string) int {
			if len(a) != len(b) {
				return len(a) - len(b)
			}
			return strings.Compare(a, b)
		})
		out := &Map{keys: keys, m: make(map[string]any, len(keys))}
		for _, k := range keys {
			out.m[k] = Stored(x.m[k])
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = Stored(e)
		}
		return out
	case *big.Int:
		if x.IsInt64() || x.IsUint64() {
			return x
		}
		return Number(mysqlDouble(x))
	}
	return v
}

// StoredMap is Stored for an object.
func StoredMap(m *Map) *Map {
	out, _ := Stored(m).(*Map)
	return out
}

// mysqlDouble is the float MySQL's JSON reader makes of a whole number that is
// too big: it multiplies by ten and adds digit by digit, rounding each time.
func mysqlDouble(x *big.Int) float64 {
	digits, negative := strings.CutPrefix(x.String(), "-")
	limit := uint64(1<<64-1) / 10
	if negative {
		limit = (1 << 63) / 10
	}
	var n uint64
	i := 0
	for ; i < len(digits) && n < limit; i++ {
		n = n*10 + uint64(digits[i]-'0')
	}
	f := float64(n)
	for ; i < len(digits); i++ {
		f = float64(f*10) + float64(digits[i]-'0')
	}
	if negative {
		return -f
	}
	return f
}
