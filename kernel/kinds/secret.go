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

// DefaultSecretKey is the one key of a Secret that declares no keys.
const DefaultSecretKey = "value"

// MaxSecretKey is the length in characters of the longest key of a Secret.
const MaxSecretKey = 253

// ValueKeys returns the keys the Secret has a value for: its keys, or
// DefaultSecretKey alone when it declares none.
func (s SecretSpec) ValueKeys() []string {
	if len(s.Keys) == 0 {
		return []string{DefaultSecretKey}
	}
	return s.Keys
}

// FromStore reports whether the store keeps the values of the Secret.
func (s SecretSpec) FromStore() bool { return s.Source == nil || s.Source.Ref == "" }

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
