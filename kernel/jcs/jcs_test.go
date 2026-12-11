package jcs_test

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"math"
	"testing"

	"github.com/up1x/up1x/kernel/jcs"
)

// TestMarshalMatchesRFC8785NumberSamples feeds the 64-bit floats of the
// RFC 8785 number samples and expects their canonical text, or a rejection
// for samples whose magnitude is above the safe integer range.
func TestMarshalMatchesRFC8785NumberSamples(t *testing.T) {
	t.Parallel()
	tests := []struct {
		bits uint64
		want string // empty means rejected
	}{
		{0x0000000000000000, "0"},
		{0x8000000000000000, "0"},
		{0x0000000000000001, "5e-324"},
		{0x8000000000000001, "-5e-324"},
		{0x7fefffffffffffff, ""},
		{0xffefffffffffffff, ""},
		{0x4340000000000000, ""},
		{0xc340000000000000, ""},
		{0x4430000000000000, ""},
		{0x44b52d02c7e14af5, ""},
		{0x44b52d02c7e14af6, ""},
		{0x44b52d02c7e14af7, ""},
		{0x444b1ae4d6e2ef4e, ""},
		{0x444b1ae4d6e2ef4f, ""},
		{0x444b1ae4d6e2ef50, ""},
		{0x3eb0c6f7a0b5ed8c, "9.999999999999997e-7"},
		{0x3eb0c6f7a0b5ed8d, "0.000001"},
		{0x41b3de4355555553, "333333333.3333332"},
		{0x41b3de4355555554, "333333333.33333325"},
		{0x41b3de4355555555, "333333333.3333333"},
		{0x41b3de4355555556, "333333333.3333334"},
		{0x41b3de4355555557, "333333333.33333343"},
		{0xbecbf647612f3696, "-0.0000033333333333333333"},
		{0x43143ff3c1cb0959, "1424953923781206.2"},
	}
	for _, tt := range tests {
		f := math.Float64frombits(tt.bits)
		got, err := jcs.Marshal(f)
		if tt.want == "" {
			if !isNumberError(err) {
				t.Errorf("Marshal(%016x) = %s, %v; want *NumberError", tt.bits, got, err)
			}
			continue
		}
		if err != nil || string(got) != tt.want {
			t.Errorf("Marshal(%016x) = %s, %v; want %s", tt.bits, got, err, tt.want)
		}
	}
}

func TestMarshalRejectsNaNAndInfinity(t *testing.T) {
	t.Parallel()
	for _, f := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		if got, err := jcs.Marshal(f); err == nil {
			t.Errorf("Marshal(%v) = %s; want error", f, got)
		}
	}
}

func TestMarshalSortsMembersByUTF16CodeUnits(t *testing.T) {
	t.Parallel()
	in := map[string]any{
		"\u20ac":     "Euro Sign",
		"\r":         "Carriage Return",
		"\ufb33":     "Hebrew Letter Dalet With Dagesh",
		"1":          "One",
		"\U0001F600": "Emoji: Grinning Face",
		"\u0080":     "Control",
		"\u00f6":     "Latin Small Letter O With Diaeresis",
	}
	want := `{"\r":"Carriage Return","1":"One","` + "\u0080" + `":"Control",` +
		`"` + "\u00f6" + `":"Latin Small Letter O With Diaeresis",` +
		`"` + "\u20ac" + `":"Euro Sign",` +
		`"` + "\U0001F600" + `":"Emoji: Grinning Face",` +
		`"` + "\ufb33" + `":"Hebrew Letter Dalet With Dagesh"}`
	got, err := jcs.Marshal(in)
	if err != nil || string(got) != want {
		t.Errorf("Marshal = %s, %v; want %s", got, err, want)
	}
}

func TestMarshalCanonicalizesRFC8785Example(t *testing.T) {
	t.Parallel()
	in := jsontext.Value("{\n" +
		`  "numbers": [4.50, 2e-3, 0.000000000000000000000000001],` + "\n" +
		`  "string": "\u20ac$\u000F\u000aA'\u0042\u0022\u005c\\\"\/",` + "\n" +
		`  "literals": [null, true, false]` + "\n}")
	want := `{"literals":[null,true,false],"numbers":[4.5,0.002,1e-27],` +
		`"string":"` + "\u20ac" + `$\u000f\nA'B\"\\\\\"/"}`
	got, err := jcs.Marshal(in)
	if err != nil || string(got) != want {
		t.Errorf("Marshal = %s, %v; want %s", got, err, want)
	}
}

func TestMarshalWritesStringsWithMinimalEscapes(t *testing.T) {
	t.Parallel()
	in := "\u000f\u007f\u2028\u2029<>&/\x00"
	want := `"\u000f` + "\u007f\u2028\u2029" + `<>&/\u0000"`
	got, err := jcs.Marshal(in)
	if err != nil || string(got) != want {
		t.Errorf("Marshal = %q, %v; want %q", got, err, want)
	}
}

func TestEquivalentNumbersShareCanonicalFormAndDigest(t *testing.T) {
	t.Parallel()
	want, err := jcs.Digest(map[string]any{"n": json.Number("0.1")})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"0.10", "1e-1", "1.0E-1", "0.010e1", "0.1"} {
		got, err := jcs.Digest(map[string]any{"n": json.Number(n)})
		if err != nil || got != want {
			t.Errorf("Digest(%s) = %s, %v; want %s", n, got, err, want)
		}
	}
	other, err := jcs.Digest(map[string]any{"n": json.Number("0.2")})
	if err != nil || other == want {
		t.Errorf("Digest(0.2) = %s, %v; want a different digest", other, err)
	}
}

// TestDigestRejectsLargeIntegersInsteadOfColliding covers two ids that a
// 64-bit float cannot tell apart. Hashing them as floats would give both the
// same digest.
func TestDigestRejectsLargeIntegersInsteadOfColliding(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"1234567890123456789", "1234567890123456788"} {
		got, err := jcs.Digest(map[string]any{"channelId": json.Number(id)})
		if ne, ok := errors.AsType[*jcs.NumberError](err); !ok || ne.Pointer != "/channelId" || ne.Number != id {
			t.Errorf("Digest(%s) = %s, %v; want *NumberError at /channelId", id, got, err)
		}
	}
}

func TestNumberErrorPointsAtNestedNumber(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   any
		want string
	}{
		{"root", json.Number("1e400"), ""},
		{
			"array in object",
			map[string]any{"spec": map[string]any{"ports": []any{map[string]any{"port": json.Number("1e400")}}}},
			"/spec/ports/0/port",
		},
		{"escaped name", map[string]any{"a~b/c": json.Number("0.10000000000000001")}, "/a~0b~1c"},
		{"go integer", map[string]any{"n": int64(1) << 60}, "/n"},
		{"raw value", jsontext.Value(`{"x":[1, 9007199254740992]}`), "/x/1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := jcs.Marshal(tt.in)
			if ne, ok := errors.AsType[*jcs.NumberError](err); !ok || ne.Pointer != tt.want {
				t.Errorf("Marshal error = %v; want *NumberError at %q", err, tt.want)
			}
		})
	}
}

func TestMarshalRejectsValuesWithoutCanonicalForm(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   any
	}{
		{"invalid utf-8 string", "a\xffb"},
		{"invalid utf-8 name", map[string]any{"k\xff": 1}},
		{"encoded surrogate", "\xed\xa0\x80"},
		{"unpaired surrogate escape", jsontext.Value(`"\ud800"`)},
		{"duplicate names", jsontext.Value(`{"a":1,"a":2}`)},
		{"duplicate names after unescape", jsontext.Value(`{"a":1,"a":2}`)},
		{"number with space", json.Number(" 1")},
		{"not a number", json.Number("abc")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := jcs.Marshal(tt.in)
			if err == nil || isNumberError(err) {
				t.Errorf("Marshal = %q, %v; want a non-number error", got, err)
			}
		})
	}
}

func TestMarshalAcceptsStructs(t *testing.T) {
	t.Parallel()
	type payload struct {
		Target string         `json:"target"`
		Action string         `json:"action"`
		Inputs map[string]any `json:"inputs"`
	}
	in := payload{Target: "019b2f3a-1c2d-7e4f-8a1b-00003f9c2e7a", Action: "converge", Inputs: map[string]any{"n": json.Number("2.50")}}
	want := `{"action":"converge","inputs":{"n":2.5},"target":"019b2f3a-1c2d-7e4f-8a1b-00003f9c2e7a"}`
	got, err := jcs.Marshal(in)
	if err != nil || string(got) != want {
		t.Errorf("Marshal = %s, %v; want %s", got, err, want)
	}
}

func TestDigestFormat(t *testing.T) {
	t.Parallel()
	got, err := jcs.Digest(map[string]any{"b": json.Number("1"), "a": "x"})
	// SHA-256 of {"a":"x","b":1}.
	want := "sha256:cdab067e9f3beb32d1252cfd63e492592fecbf591b0d08cadb24bb17f3864246"
	if err != nil || got != want {
		t.Errorf("Digest = %s, %v; want %s", got, err, want)
	}
}

func FuzzMarshalIsIdempotent(f *testing.F) {
	for _, s := range []string{
		`{"a":[1,2.5,"x"],"b":null}`,
		`"\ud83d\ude00"`,
		`[1e400]`,
		`{"a":0.10000000000000001}`,
		`{"\u20ac":1,"\r":true,"\ufb33":false}`,
		`[-0, 0e5, 1E-7, 9007199254740991]`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		got, err := jcs.Marshal(jsontext.Value(data))
		if err != nil {
			return
		}
		want := jsontext.Value(bytes.Clone(data))
		if err := want.Canonicalize(); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("Marshal(%q) = %q; canonical form is %q, %v", data, got, want, err)
		}
		again, err := jcs.Marshal(jsontext.Value(got))
		if err != nil || !bytes.Equal(again, got) {
			t.Fatalf("Marshal(%q) = %q, %v; want %q", got, again, err, got)
		}
	})
}
