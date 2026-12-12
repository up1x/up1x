package value

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"math"
	"strconv"

	"github.com/up1x/up1x/kernel/jcs"
)

// options make every destination of type any receive the value model, make
// Go integers accept integer-valued numbers, and reject object members that
// the destination does not declare. Member names match case-sensitively.
var options = jsonv2.JoinOptions(
	jsonv2.WithUnmarshalers(jsonv2.JoinUnmarshalers(
		jsonv2.UnmarshalFromFunc(func(dec *jsontext.Decoder, v *any) error {
			x, err := read(dec)
			if err != nil {
				return err
			}
			*v = x
			return nil
		}),
		jsonv2.UnmarshalFromFunc(func(dec *jsontext.Decoder, v *int) error {
			n, err := readInteger(dec, math.MinInt, math.MaxInt)
			*v = int(n)
			return err
		}),
		jsonv2.UnmarshalFromFunc(func(dec *jsontext.Decoder, v *int64) error {
			n, err := readInteger(dec, math.MinInt64, math.MaxInt64)
			*v = n
			return err
		}),
	)),
	jsonv2.RejectUnknownMembers(true),
)

// Decode parses data as a single JSON value in the value model.
func Decode(data []byte) (any, error) {
	var v any
	if err := Unmarshal(data, &v); err != nil {
		return nil, err
	}
	return v, nil
}

// Unmarshal decodes data, a single JSON value, into v, usually a pointer to
// a struct. Every destination of type any, including the elements of
// map[string]any and []any, receives the value model. An object member that
// matches no field is rejected; the error wraps a *json.SemanticError whose
// Err is json.ErrUnknownName and whose JSONPointer names the member.
func Unmarshal(data []byte, v any) error {
	if err := jsonv2.Unmarshal(data, v, options); err != nil {
		return fmt.Errorf("decode json: %w", err)
	}
	return nil
}

// UnmarshalValue decodes v, a value in the value model, into dst with the
// rules of Unmarshal. It is how a free-form part of an object, such as a
// spec, becomes a typed struct. Members are decoded in sorted order, so of
// several problems the same one is always reported.
func UnmarshalValue(v, dst any) error {
	data, err := jsonv2.Marshal(v, jsonv2.Deterministic(true))
	if err != nil {
		return fmt.Errorf("encode value: %w", err)
	}
	return Unmarshal(data, dst)
}

// ErrNotInteger is wrapped by the error for a number that a Go integer field
// cannot hold.
var ErrNotInteger = errors.New("not an integer")

// readInteger reads a JSON number whose value is an integer in [lo, hi].
// Like the JSON Schema integer type, it judges the value, not the text, so
// 1.0 and 1e3 are integers. A number that the canonical form would change,
// or whose magnitude is above jcs.MaxSafeInteger, is rejected.
func readInteger(dec *jsontext.Decoder, lo, hi int64) (int64, error) {
	if k := dec.PeekKind(); k != jsontext.KindNumber {
		return 0, fmt.Errorf("JSON %v: %w", k, ErrNotInteger)
	}
	tok, err := dec.ReadToken()
	if err != nil {
		return 0, err
	}
	text := tok.String()
	if err := jcs.CheckNumber(text); err != nil {
		return 0, err
	}
	// CheckNumber guarantees that the text equals its float64 value and that
	// the value is within 2^53-1, so the float holds the number exactly.
	f, err := strconv.ParseFloat(text, 64)
	if err != nil || f != math.Trunc(f) || f < float64(lo) || f > float64(hi) {
		return 0, fmt.Errorf("number %s: %w", text, ErrNotInteger)
	}
	return int64(f), nil
}

// read reads one JSON value from dec in the value model.
func read(dec *jsontext.Decoder) (any, error) {
	tok, err := dec.ReadToken()
	if err != nil {
		return nil, err
	}
	switch tok.Kind() {
	case jsontext.KindNull:
		return nil, nil
	case jsontext.KindTrue:
		return true, nil
	case jsontext.KindFalse:
		return false, nil
	case jsontext.KindString:
		return tok.String(), nil
	case jsontext.KindNumber:
		// For a number, String returns the text as written.
		return json.Number(tok.String()), nil
	case jsontext.KindBeginObject:
		return readObject(dec)
	case jsontext.KindBeginArray:
		return readArray(dec)
	default:
		return nil, fmt.Errorf("unexpected json token %v", tok.Kind())
	}
}

func readObject(dec *jsontext.Decoder) (map[string]any, error) {
	m := map[string]any{}
	for dec.PeekKind() != jsontext.KindEndObject {
		tok, err := dec.ReadToken()
		if err != nil {
			return nil, err
		}
		// The token is only valid until the next read, so copy the name
		// first.
		name := tok.String()
		v, err := read(dec)
		if err != nil {
			return nil, err
		}
		m[name] = v
	}
	if _, err := dec.ReadToken(); err != nil {
		return nil, err
	}
	return m, nil
}

func readArray(dec *jsontext.Decoder) ([]any, error) {
	a := []any{}
	for dec.PeekKind() != jsontext.KindEndArray {
		v, err := read(dec)
		if err != nil {
			return nil, err
		}
		a = append(a, v)
	}
	if _, err := dec.ReadToken(); err != nil {
		return nil, err
	}
	return a, nil
}

// Clone returns a deep copy of v, a value in the value model: its maps and
// slices share nothing with those of v.
func Clone(v any) any {
	switch val := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, e := range val {
			out[k] = Clone(e)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, e := range val {
			out[i] = Clone(e)
		}
		return out
	}
	return v
}
