package expr

import (
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"

	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/common/types/traits"

	"github.com/up1x/up1x/kernel/jcs"
)

// UnknownKey is the one member of the value that stands for a value not
// known yet, such as a value that an output of a child of a Composition
// gives before the child has written it. Its value lists the attributes the
// value depends on, sorted, such as "db.status.outputs".
const UnknownKey = "up1x.dev/unknown"

// unknownValue returns the value that stands for a value that depends on
// the attributes attrs and is not known yet.
func unknownValue(attrs []string) map[string]any {
	slices.Sort(attrs)
	attrs = slices.Compact(attrs)
	list := make([]any, len(attrs))
	for i, a := range attrs {
		list[i] = a
	}
	return map[string]any{UnknownKey: list}
}

// Unknown returns the attributes that v depends on when v stands for a
// value not known yet, and false for any other value.
func Unknown(v any) ([]string, bool) {
	m, ok := v.(map[string]any)
	if !ok || len(m) != 1 {
		return nil, false
	}
	list, ok := m[UnknownKey].([]any)
	if !ok {
		return nil, false
	}
	attrs := make([]string, 0, len(list))
	for _, a := range list {
		s, ok := a.(string)
		if !ok {
			return nil, false
		}
		attrs = append(attrs, s)
	}
	return attrs, true
}

// native converts v, a value in the value model, to the form that CEL
// reads, as the type t says: a number is an int64 where t is int and a
// float64 where t is double. Where t is dyn, a number written without a
// fraction or an exponent is an int64, and any other a float64.
func (p *provider) native(v any, t *types.Type) (any, error) {
	switch x := v.(type) {
	case nil, bool, string:
		return x, nil
	case json.Number:
		return nativeNumber(x, t)
	case []any:
		elem := types.DynType
		if t != nil && t.Kind() == types.ListKind {
			elem = t.Parameters()[0]
		}
		out := make([]any, len(x))
		for i, e := range x {
			n, err := p.native(e, elem)
			if err != nil {
				return nil, err
			}
			out[i] = n
		}
		return out, nil
	case map[string]any:
		fields := p.fields(t)
		elem := types.DynType
		if t != nil && t.Kind() == types.MapKind {
			elem = t.Parameters()[1]
		}
		out := make(map[string]any, len(x))
		for k, e := range x {
			et := elem
			if ft, ok := fields[k]; ok {
				et = ft
			}
			n, err := p.native(e, et)
			if err != nil {
				return nil, err
			}
			out[k] = n
		}
		return out, nil
	}
	return nil, fmt.Errorf("%T is not a value of the value model", v)
}

func nativeNumber(n json.Number, t *types.Type) (any, error) {
	// Every number of the value model is exact in a 64-bit float, and an
	// integer within ±(2^53−1).
	if err := jcs.CheckNumber(string(n)); err != nil {
		return nil, err
	}
	kind := types.DynKind
	if t != nil {
		// A nullable type has the kind of the type it wraps.
		kind = t.Kind()
	}
	switch kind {
	case types.IntKind:
		if i, err := strconv.ParseInt(string(n), 10, 64); err == nil {
			return i, nil
		}
		f, err := strconv.ParseFloat(string(n), 64)
		if err != nil || f != math.Trunc(f) || math.Abs(f) > jcs.MaxSafeInteger {
			return nil, fmt.Errorf("number %s is not an integer", n)
		}
		return int64(f), nil
	case types.DoubleKind:
		return strconv.ParseFloat(string(n), 64)
	default:
		if isIntegerText(string(n)) {
			if i, err := strconv.ParseInt(string(n), 10, 64); err == nil {
				return i, nil
			}
		}
		return strconv.ParseFloat(string(n), 64)
	}
}

// errReservedKey reports a member named UnknownKey in a value that the
// kernel did not make, which would pass for a value not known yet.
var errReservedKey = fmt.Errorf("the member name %s is kept for values not known yet", UnknownKey)

// ReservedKeys returns the JSON Pointers, within v at ptr, of the objects
// inside v that have a member named UnknownKey. Only the kernel writes that
// member, for values not known yet, so a value from elsewhere that has it
// is rejected.
func ReservedKeys(v any, ptr string) []string {
	var out []string
	switch val := v.(type) {
	case map[string]any:
		if _, ok := val[UnknownKey]; ok {
			out = append(out, ptr)
		}
		for _, k := range sortedKeys(val) {
			if k != UnknownKey {
				out = append(out, ReservedKeys(val[k], string(jsontext.Pointer(ptr).AppendToken(k)))...)
			}
		}
	case []any:
		for i, item := range val {
			out = append(out, ReservedKeys(item, string(jsontext.Pointer(ptr).AppendToken(strconv.Itoa(i))))...)
		}
	}
	return out
}

// ContainsUnknown reports whether v, a value in the value model, is or holds
// a value not known yet.
func ContainsUnknown(v any) bool {
	if _, ok := Unknown(v); ok {
		return true
	}
	switch val := v.(type) {
	case map[string]any:
		for _, item := range val {
			if ContainsUnknown(item) {
				return true
			}
		}
	case []any:
		if slices.ContainsFunc(val, ContainsUnknown) {
			return true
		}
	}
	return false
}

// UnknownPaths returns the JSON Pointers of the values within v that stand for
// a value not known yet, sorted.
func UnknownPaths(v any) []string {
	var out []string
	var walk func(v any, ptr jsontext.Pointer)
	walk = func(v any, ptr jsontext.Pointer) {
		if _, ok := Unknown(v); ok {
			out = append(out, string(ptr))
			return
		}
		switch val := v.(type) {
		case map[string]any:
			for k, e := range val {
				walk(e, ptr.AppendToken(k))
			}
		case []any:
			for i, e := range val {
				walk(e, ptr.AppendToken(strconv.Itoa(i)))
			}
		}
	}
	walk(v, "")
	slices.Sort(out)
	return out
}

// errUnknown is returned by fromCEL for a value that is not known yet.
var errUnknown = errors.New("value not known yet")

// fromCEL converts v, a result of CEL, to the value model. A number obeys
// the rules for numbers of the value model: an integer beyond ±(2^53−1)
// and a number a 64-bit float does not hold exactly are errors. A value
// that JSON cannot hold, such as a timestamp, is an error.
func fromCEL(v ref.Val) (any, error) {
	switch x := v.(type) {
	case types.Null:
		return nil, nil
	case types.Bool:
		return bool(x), nil
	case types.String:
		return string(x), nil
	case types.Int:
		return number(strconv.FormatInt(int64(x), 10))
	case types.Uint:
		return number(strconv.FormatUint(uint64(x), 10))
	case types.Double:
		f := float64(x)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, fmt.Errorf("%v is not a number JSON can hold", f)
		}
		return number(strconv.FormatFloat(f, 'g', -1, 64))
	case *types.Err:
		return nil, x
	case *types.Unknown:
		return nil, errUnknown
	case *types.Optional:
		if !x.HasValue() {
			return nil, errors.New("the optional value is empty; give a default with orValue")
		}
		return fromCEL(x.GetValue())
	case traits.Mapper:
		return mapFromCEL(x)
	case traits.Lister:
		return listFromCEL(x)
	}
	return nil, fmt.Errorf("a value of type %s is not JSON; convert it to a string, a number, a bool, a list or a map", v.Type().TypeName())
}

func number(text string) (any, error) {
	if err := jcs.CheckNumber(text); err != nil {
		return nil, err
	}
	return json.Number(text), nil
}

func listFromCEL(l traits.Lister) (any, error) {
	size, ok := l.Size().(types.Int)
	if !ok {
		return nil, errors.New("list has no size")
	}
	out := make([]any, 0, int(size))
	for i := range size {
		e, err := fromCEL(l.Get(i))
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, nil
}

func mapFromCEL(m traits.Mapper) (any, error) {
	out := map[string]any{}
	it := m.Iterator()
	for it.HasNext() == types.True {
		k := it.Next()
		key, ok := k.(types.String)
		if !ok {
			return nil, fmt.Errorf("map key %v is not a string, as the keys of JSON objects are", k)
		}
		if string(key) == UnknownKey {
			return nil, errReservedKey
		}
		v, err := fromCEL(m.Get(k))
		if err != nil {
			return nil, err
		}
		out[string(key)] = v
	}
	return out, nil
}

// sortedKeys returns the keys of m, sorted.
func sortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}
