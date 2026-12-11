package jcs

import (
	"encoding/json/jsontext"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// MaxSafeInteger is the largest magnitude a number may have: 2^53-1. Beyond
// it a 64-bit float cannot hold every integer, so receivers cannot be
// expected to read the value exactly.
const MaxSafeInteger = 1<<53 - 1

// NumberError reports a number that has to be written as a string, because
// the canonical form would change its value or its magnitude is above
// MaxSafeInteger.
type NumberError struct {
	// Pointer is the JSON Pointer (RFC 6901) to the number within the value
	// given to Marshal or Digest. It is empty for CheckNumber and for a value
	// that is itself a number.
	Pointer string

	// Number is the number as written.
	Number string
}

// Error implements the error interface.
func (e *NumberError) Error() string {
	at := ""
	if e.Pointer != "" {
		at = " at " + e.Pointer
	}
	return fmt.Sprintf("number %s%s cannot be represented exactly; write it as a string", e.Number, at)
}

// CheckNumber returns a *NumberError if the canonical form would change the
// JSON number text or its magnitude is above MaxSafeInteger. Validators that
// report their own position, such as a line in a file, use it on each
// number. It returns another error if text is not a JSON number.
func CheckNumber(text string) error {
	v := jsontext.Value(text)
	if v.Kind() != jsontext.KindNumber || !v.IsValid() || strings.Trim(text, " \t\r\n") != text {
		return fmt.Errorf("not a json number: %q", text)
	}
	if !exact(text) {
		return &NumberError{Number: text}
	}
	return nil
}

// exact reports whether the JSON number text has the same decimal value as
// its canonical form and a magnitude of at most MaxSafeInteger.
func exact(text string) bool {
	canonical := jsontext.Value(text)
	if canonical.Canonicalize() != nil {
		return false
	}
	f, err := strconv.ParseFloat(string(canonical), 64)
	if err != nil || math.Abs(f) > MaxSafeInteger {
		return false
	}
	written, ok := parseDecimal(text)
	if !ok {
		return false
	}
	kept, ok := parseDecimal(string(canonical))
	return ok && written == kept
}

// decimal is the exact value of a JSON number: digits times ten to the power
// of exp, where digits has no leading or trailing zeros. Zero has no digits
// and no sign, so 0 and -0 are equal.
type decimal struct {
	neg    bool
	digits string
	exp    int64
}

// parseDecimal returns the exact value of the JSON number text without
// arithmetic on the exponent, so a huge exponent costs nothing. It reports
// false for a nonzero value whose exponent is beyond the int32 range; such a
// value is far outside the range of a 64-bit float.
func parseDecimal(text string) (decimal, bool) {
	s, neg := strings.CutPrefix(text, "-")
	expText := ""
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		s, expText = s[:i], s[i+1:]
	}
	whole, frac, _ := strings.Cut(s, ".")
	digits := strings.TrimLeft(whole+frac, "0")
	if digits == "" {
		return decimal{}, true
	}
	exp := -int64(len(frac))
	if expText != "" {
		e, err := strconv.ParseInt(expText, 10, 32)
		if err != nil {
			return decimal{}, false
		}
		exp += e
	}
	trimmed := strings.TrimRight(digits, "0")
	exp += int64(len(digits) - len(trimmed))
	return decimal{neg: neg, digits: trimmed, exp: exp}, true
}
