package jcs

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
)

// Marshal returns the canonical form of v. The value is first encoded with
// encoding/json/v2, so it may be built from maps, slices, strings, booleans,
// nil, json.Number, Go numbers, jsontext.Value, or structs with json tags.
//
// Marshal returns a *NumberError for a number that the canonical form would
// change. It returns another error for anything else that has no canonical
// form, such as invalid UTF-8, an unpaired surrogate, a duplicate object
// member name, or NaN.
func Marshal(v any) ([]byte, error) {
	b, err := jsonv2.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encode json: %w", err)
	}
	if err := checkNumbers(b); err != nil {
		return nil, err
	}
	value := jsontext.Value(b)
	if err := value.Canonicalize(); err != nil {
		return nil, fmt.Errorf("canonicalize json: %w", err)
	}
	return value, nil
}

// Digest returns "sha256:" followed by the lowercase hex SHA-256 of the
// canonical form of v. It fails where Marshal fails.
func Digest(v any) (string, error) {
	b, err := Marshal(v)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// checkNumbers returns a *NumberError for the first number in the JSON text b
// that the canonical form would change.
func checkNumbers(b []byte) error {
	dec := jsontext.NewDecoder(bytes.NewReader(b))
	for {
		switch dec.PeekKind() {
		case jsontext.KindNumber:
			n, err := dec.ReadValue()
			if err != nil {
				return fmt.Errorf("read json: %w", err)
			}
			if !exact(string(n)) {
				return &NumberError{Pointer: string(dec.StackPointer()), Number: string(n)}
			}
		case jsontext.KindInvalid:
			// PeekKind keeps its error, io.EOF at the end of b, for the next
			// read.
			if _, err := dec.ReadToken(); !errors.Is(err, io.EOF) {
				return fmt.Errorf("read json: %w", err)
			}
			return nil
		default:
			if _, err := dec.ReadToken(); err != nil {
				return fmt.Errorf("read json: %w", err)
			}
		}
	}
}
