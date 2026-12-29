package extract

import (
	"github.com/theory/jsonpath"
	"github.com/theory/jsonpath/spec"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

// JSONPath returns the values path selects, in document order. The path is read
// by theory/jsonpath; it is walked here because that library visits object
// members in Go's random map order.
func JSONPath(doc any, path string) ([]any, error) {
	p, err := jsonpath.Parse(path)
	if err != nil {
		return nil, err
	}
	nodes := []any{doc}
	for _, segment := range p.Query().Segments() {
		var next []any
		for _, n := range nodes {
			next = apply(next, n, doc, segment, 0)
			if len(next) > maxNodes {
				return nil, errTooMany
			}
		}
		nodes = next
	}
	if nodes == nil {
		nodes = []any{}
	}
	return nodes, nil
}

func apply(out []any, node, root any, segment *spec.Segment, depth int) []any {
	if len(out) > maxNodes || depth > 200 {
		return out
	}
	for _, selector := range segment.Selectors() {
		out = choose(out, node, root, selector)
	}
	if segment.IsDescendant() {
		switch x := node.(type) {
		case *value.Map:
			for _, k := range x.Keys() {
				out = apply(out, x.Get(k), root, segment, depth+1)
			}
		case []any:
			for _, e := range x {
				out = apply(out, e, root, segment, depth+1)
			}
		}
	}
	return out
}

func choose(out []any, node, root any, selector spec.Selector) []any {
	array, _ := node.([]any)
	object, _ := node.(*value.Map)
	var children []any
	if array != nil {
		children = array
	} else if object != nil {
		for _, k := range object.Keys() {
			children = append(children, object.Get(k))
		}
	}
	switch s := selector.(type) {
	case spec.Name:
		if v, ok := object.Lookup(string(s)); ok {
			out = append(out, v)
		}
	case spec.Index:
		i := int(s)
		if i < 0 {
			i += len(array)
		}
		if i >= 0 && i < len(array) {
			out = append(out, array[i])
		}
	case spec.WildcardSelector:
		out = append(out, children...)
	case spec.SliceSelector:
		lower, upper := s.Bounds(len(array))
		switch step := s.Step(); {
		case step > 0:
			for i := lower; i < upper; i += step {
				out = append(out, array[i])
			}
		case step < 0:
			for i := upper; lower < i; i += step {
				out = append(out, array[i])
			}
		}
	case *spec.FilterSelector:
		plainRoot := value.Plain(root)
		for _, c := range children {
			if s.Eval(value.Plain(c), plainRoot) {
				out = append(out, c)
			}
		}
	}
	return out
}

// CheckJSONPath reports whether a path is valid RFC 9535.
func CheckJSONPath(path string) error {
	_, err := jsonpath.Parse(path)
	return err
}
