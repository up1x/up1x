package kinds

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
)

// sourceStore is the JSON text of a Secret whose value the store keeps.
const sourceStore = "store"

// SecretSpec declares a Secret. Its value is never part of the spec.
type SecretSpec struct {
	// Source is nil when the spec does not name one, which means the store.
	Source *SecretSource `json:"source,omitzero"`
	Keys   []string      `json:"keys,omitzero"`
}

// SecretSource says where a Secret's value lives: in the store, written
// "store", or in an object implementing a secret source Interface, written
// {ref: <kind>/<name>}.
type SecretSource struct {
	// Ref is empty for the store.
	Ref string
}

// secretRef is the object form of a SecretSource.
type secretRef struct {
	Ref string `json:"ref"`
}

// UnmarshalJSONFrom decodes "store" or {ref: <kind>/<name>}.
func (s *SecretSource) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	switch k := dec.PeekKind(); k {
	case jsontext.KindString:
		tok, err := dec.ReadToken()
		if err != nil {
			return err
		}
		if tok.String() != sourceStore {
			return fmt.Errorf("secret source %q: want %q or an object with ref", tok.String(), sourceStore)
		}
		*s = SecretSource{}
		return nil
	case jsontext.KindBeginObject:
		var r secretRef
		if err := jsonv2.UnmarshalDecode(dec, &r); err != nil {
			return err
		}
		if r.Ref == "" {
			return errors.New("secret source: ref is empty")
		}
		*s = SecretSource(r)
		return nil
	default:
		return fmt.Errorf("secret source: JSON %v: want %q or an object with ref", k, sourceStore)
	}
}

// MarshalJSONTo encodes the store as "store" and an object as {ref}.
func (s SecretSource) MarshalJSONTo(enc *jsontext.Encoder) error {
	if s.Ref == "" {
		return enc.WriteToken(jsontext.String(sourceStore))
	}
	return jsonv2.MarshalEncode(enc, secretRef(s))
}
