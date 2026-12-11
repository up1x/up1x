package jcs_test

import (
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/jcs"
)

func TestCheckNumber(t *testing.T) {
	t.Parallel()
	tests := []struct {
		text string
		ok   bool
	}{
		{"0.1", true},
		{"0.10", true},
		{"0.10000000000000001", false},
		{"9007199254740991", true},
		{"-9007199254740991", true},
		{"9007199254740992", false},
		{"-9007199254740992", false},
		{"9007199254740993", false},
		{"1234567890123456789", false},
		{"1e400", false},
		{"-1e400", false},
		{"1e-400", false},
		{"0e400", true},
		{"0e99999999999999999999", true},
		{"1e99999999999999999999", false},
		{"-0", true},
		{"-0.0", true},
		{"1e30", false},
		{"1E15", true},
		{"5e-324", true},
		{"333333333.33333329", false},
		{"333333333.3333333", true},
	}
	for _, tt := range tests {
		err := jcs.CheckNumber(tt.text)
		if tt.ok {
			if err != nil {
				t.Errorf("CheckNumber(%s) = %v; want nil", tt.text, err)
			}
			continue
		}
		if ne, ok := errors.AsType[*jcs.NumberError](err); !ok || ne.Number != tt.text || ne.Pointer != "" {
			t.Errorf("CheckNumber(%s) = %v; want *NumberError", tt.text, err)
		}
	}
}

func TestCheckNumberRejectsNonNumbers(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"", " 1", "1 ", "01", "1.", ".5", "+1", "0x10", "NaN", `"1"`, "1e", "[1]"} {
		err := jcs.CheckNumber(text)
		if err == nil || isNumberError(err) {
			t.Errorf("CheckNumber(%q) = %v; want a non-number error", text, err)
		}
	}
}

func TestZeroIsWrittenWithoutSign(t *testing.T) {
	t.Parallel()
	for _, n := range []string{"-0", "-0.0", "0e400", "-0E-5"} {
		got, err := jcs.Marshal(json.Number(n))
		if err != nil || string(got) != "0" {
			t.Errorf("Marshal(%s) = %s, %v; want 0", n, got, err)
		}
	}
}

// jsonNumber is the JSON number grammar, written independently of the code
// under test.
var jsonNumber = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)

// FuzzCheckNumber compares CheckNumber with exact rational arithmetic: a
// number is accepted exactly when its canonical form has the same value and
// that value is within the safe integer range.
func FuzzCheckNumber(f *testing.F) {
	for _, s := range []string{
		"0", "-0", "0.1", "0.10", "0.10000000000000001", "1e400", "1e-400",
		"9007199254740991", "9007199254740992", "1E30", "5e-324", "2.4e-324",
		"1424953923781206.25", "-0.0000033333333333333333", "123.456e-7", "1.5e300",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, text string) {
		err := jcs.CheckNumber(text)
		if !jsonNumber.MatchString(text) {
			if err == nil || isNumberError(err) {
				t.Fatalf("CheckNumber(%q) = %v; want a non-number error", text, err)
			}
			return
		}
		if err != nil && !isNumberError(err) {
			t.Fatalf("CheckNumber(%q) = %v; want nil or *NumberError", text, err)
		}
		if !cheapForRat(text) {
			return
		}
		canonical := jsontext.Value(text)
		if err := canonical.Canonicalize(); err != nil {
			t.Fatalf("Canonicalize(%q): %v", text, err)
		}
		written, ok1 := new(big.Rat).SetString(text)
		kept, ok2 := new(big.Rat).SetString(string(canonical))
		if !ok1 || !ok2 {
			t.Fatalf("big.Rat cannot read %q or %q", text, canonical)
		}
		value, _ := strconv.ParseFloat(string(canonical), 64)
		want := written.Cmp(kept) == 0 && math.Abs(value) <= jcs.MaxSafeInteger
		if (err == nil) != want {
			t.Fatalf("CheckNumber(%q) = %v; canonical %s, want accepted = %v", text, err, canonical, want)
		}
		if err == nil {
			got, merr := jcs.Marshal(json.Number(text))
			if merr != nil || string(got) != string(canonical) {
				t.Fatalf("Marshal(%s) = %s, %v; want %s", text, got, merr, canonical)
			}
		}
	})
}

// cheapForRat reports whether big.Rat can read text quickly: short, with a
// small exponent.
func cheapForRat(text string) bool {
	if len(text) > 100 {
		return false
	}
	i := strings.IndexAny(text, "eE")
	if i < 0 {
		return true
	}
	e, err := strconv.Atoi(text[i+1:])
	return err == nil && e >= -1000 && e <= 1000
}

// isNumberError reports whether err carries a *jcs.NumberError.
func isNumberError(err error) bool {
	_, ok := errors.AsType[*jcs.NumberError](err)
	return ok
}
