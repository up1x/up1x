package value

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
)

// options make every destination of type any receive the value model and
// reject object members that the destination does not declare. Member names
// match case-sensitively.
var options = jsonv2.JoinOptions(
	jsonv2.WithUnmarshalers(jsonv2.UnmarshalFromFunc(func(dec *jsontext.Decoder, v *any) error {
		x, err := read(dec)
		if err != nil {
			return err
		}
		*v = x
		return nil
	})),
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
