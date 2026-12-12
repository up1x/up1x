package value_test

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/value"
)

func TestDecodeKeepsNumberText(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"9007199254740993", "0.10000000000000001", "1e400", "-0", "1.0E-1", "0.10"} {
		v, err := value.Decode([]byte(s))
		if err != nil {
			t.Errorf("Decode(%s): %v", s, err)
			continue
		}
		if v != json.Number(s) {
			t.Errorf("Decode(%s) = %#v; want json.Number(%q)", s, v, s)
		}
	}
}

func TestDecodeBuildsValueModel(t *testing.T) {
	t.Parallel()
	got, err := value.Decode([]byte(`{"a":[1,"x",true,false,null,{}],"b":{"c":[]},"d":""}`))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"a": []any{json.Number("1"), "x", true, false, nil, map[string]any{}},
		"b": map[string]any{"c": []any{}},
		"d": "",
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Decode mismatch (-want +got):\n%s", diff)
	}
}

func TestDecodeRejectsMalformedInput(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		"duplicate name":       `{"a":1,"a":2}`,
		"invalid utf-8":        "\"\xff\"",
		"unpaired surrogate":   `"\ud800"`,
		"two values":           `{} {}`,
		"trailing garbage":     `[1] x`,
		"empty":                ``,
		"too deep":             strings.Repeat("[", 10001) + strings.Repeat("]", 10001),
		"nested duplicate":     `{"a":{"b":1,"b":1}}`,
		"invalid number":       `01`,
		"unterminated object":  `{"a":1`,
		"single quoted string": `'a'`,
	}
	for name, s := range tests {
		if v, err := value.Decode([]byte(s)); err == nil {
			t.Errorf("%s: Decode = %#v; want error", name, v)
		}
	}
	if _, err := value.Decode([]byte(strings.Repeat("[", 10000) + strings.Repeat("]", 10000))); err != nil {
		t.Errorf("depth 10000: %v", err)
	}
}

func TestDecodedValueHasTheCanonicalForm(t *testing.T) {
	t.Parallel()
	for _, s := range []string{
		`{"b":[0.10,1e-1,-0],"a":{"z":"€","é":null}}`,
		`[9007199254740991,-9007199254740991,1E2,"\u000f"]`,
		`{"é":1,"é":2}`,
	} {
		v, err := value.Decode([]byte(s))
		if err != nil {
			t.Fatal(err)
		}
		got, err := jcs.Marshal(v)
		if err != nil {
			t.Fatalf("Marshal(Decode(%s)): %v", s, err)
		}
		want := jsontext.Value(s)
		if err := want.Canonicalize(); err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			t.Errorf("Marshal(Decode(%s)) = %s; want %s", s, got, want)
		}
	}
}

type sample struct {
	A   any            `json:"a"`
	M   map[string]any `json:"m"`
	L   []any          `json:"l"`
	Sub *sample        `json:"sub,omitzero"`
}

func TestUnmarshalFillsAnyWithValueModel(t *testing.T) {
	t.Parallel()
	var got sample
	in := `{"a":9007199254740993,"m":{"x":1e400,"y":[2.50]},"l":[0.10000000000000001,{"q":-0}],"sub":{"a":{"k":7}}}`
	if err := value.Unmarshal([]byte(in), &got); err != nil {
		t.Fatal(err)
	}
	want := sample{
		A:   json.Number("9007199254740993"),
		M:   map[string]any{"x": json.Number("1e400"), "y": []any{json.Number("2.50")}},
		L:   []any{json.Number("0.10000000000000001"), map[string]any{"q": json.Number("-0")}},
		Sub: &sample{A: map[string]any{"k": json.Number("7")}},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Unmarshal mismatch (-want +got):\n%s", diff)
	}
}

func TestUnmarshalRejectsUnknownMembers(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		in, member, pointer string
	}{
		"top level":     {`{"a":1,"typo":2}`, "typo", "/typo"},
		"nested":        {`{"sub":{"a":1,"zz":2}}`, "zz", "/sub/zz"},
		"case mismatch": {`{"A":1}`, "A", "/A"},
	}
	for name, tt := range tests {
		var s sample
		err := value.Unmarshal([]byte(tt.in), &s)
		var se *jsonv2.SemanticError
		if !errors.As(err, &se) || !errors.Is(err, jsonv2.ErrUnknownName) {
			t.Errorf("%s: Unmarshal = %v; want unknown name error", name, err)
			continue
		}
		if string(se.JSONPointer) != tt.pointer {
			t.Errorf("%s: pointer = %q; want %q", name, se.JSONPointer, tt.pointer)
		}
		if !strings.Contains(err.Error(), tt.member) {
			t.Errorf("%s: message %q does not name %q", name, err, tt.member)
		}
	}
}

func TestUnmarshalRejectsMalformedInput(t *testing.T) {
	t.Parallel()
	for _, s := range []string{`{"a":1,"a":2}`, "{\"a\":\"\xff\"}", `{} {}`, `{"m":{"x":1,"x":2}}`} {
		var v sample
		if err := value.Unmarshal([]byte(s), &v); err == nil {
			t.Errorf("Unmarshal(%s) succeeded; want error", s)
		}
	}
}

func FuzzDecode(f *testing.F) {
	for _, s := range []string{`{"a":[1,"x",true,null]}`, `9007199254740993`, `[1e400,-0,{"b":{}}]`, `"é"`, `{"a":1,"a":2}`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		v, err := value.Decode(data)
		if err != nil {
			return
		}
		out, err := jsonv2.Marshal(v)
		if err != nil {
			t.Fatalf("Marshal(Decode(%q)): %v", data, err)
		}
		again, err := value.Decode(out)
		if err != nil {
			t.Fatalf("Decode(%q): %v", out, err)
		}
		if diff := cmp.Diff(v, again); diff != "" {
			t.Fatalf("round trip of %q changed the value (-first +second):\n%s", data, diff)
		}
	})
}

func TestUnmarshalIntegerJudgesTheValue(t *testing.T) {
	t.Parallel()
	type target struct {
		N int   `json:"n"`
		M int64 `json:"m,omitzero"`
	}
	for _, tt := range []struct {
		in   string
		want int
	}{
		{`{"n":3}`, 3},
		{`{"n":1.0}`, 1},
		{`{"n":1e3}`, 1000},
		{`{"n":-0}`, 0},
		{`{"n":9007199254740991}`, 9007199254740991},
	} {
		var got target
		if err := value.Unmarshal([]byte(tt.in), &got); err != nil || got.N != tt.want {
			t.Errorf("Unmarshal(%s) = %d, %v; want %d", tt.in, got.N, err, tt.want)
		}
	}
	for _, in := range []string{
		`{"n":1.5}`,
		`{"n":"3"}`,
		`{"n":true}`,
		`{"n":9007199254740993}`,
		`{"n":0.10000000000000001}`,
		`{"n":1e400}`,
		`{"m":1.25}`,
	} {
		var got target
		err := value.Unmarshal([]byte(in), &got)
		if err == nil {
			t.Errorf("Unmarshal(%s) = %+v; want error", in, got)
			continue
		}
		var se *jsonv2.SemanticError
		if !errors.As(err, &se) || se.JSONPointer == "" {
			t.Errorf("Unmarshal(%s) error %v does not name the member", in, err)
		}
	}
}

func TestUnmarshalValueKeepsNumbers(t *testing.T) {
	t.Parallel()
	v, err := value.Decode([]byte(`{"a":9007199254740993,"b":[0.10],"c":{"d":1e400}}`))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		A any            `json:"a"`
		B []any          `json:"b"`
		C map[string]any `json:"c"`
	}
	if err := value.UnmarshalValue(v, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"d": json.Number("1e400")}
	if got.A != json.Number("9007199254740993") || got.B[0] != json.Number("0.10") || !cmp.Equal(got.C, want) {
		t.Errorf("UnmarshalValue = %+v", got)
	}
	var strict struct {
		A any `json:"a"`
	}
	if err := value.UnmarshalValue(v, &strict); !errors.Is(err, jsonv2.ErrUnknownName) {
		t.Errorf("UnmarshalValue into a struct without b and c: err = %v; want ErrUnknownName", err)
	}
}

func TestUnmarshalValueReportsTheSameProblemEveryTime(t *testing.T) {
	t.Parallel()
	type target struct {
		A string `json:"a"`
	}
	v := map[string]any{"a": "x"}
	for i := range 20 {
		v[string(rune('b'+i))] = true
	}
	for range 20 {
		var dst target
		err := value.UnmarshalValue(v, &dst)
		var se *jsonv2.SemanticError
		if !errors.As(err, &se) || se.JSONPointer != "/b" {
			t.Fatalf("UnmarshalValue = %v, want the unknown member /b", err)
		}
	}
}

func TestCloneSharesNothing(t *testing.T) {
	t.Parallel()
	orig := map[string]any{"a": []any{map[string]any{"b": json.Number("1")}}, "c": "x"}
	c := value.Clone(orig).(map[string]any)
	if diff := cmp.Diff(orig, c); diff != "" {
		t.Fatalf("clone differs (-orig +clone):\n%s", diff)
	}
	c["a"].([]any)[0].(map[string]any)["b"] = json.Number("2")
	c["c"] = "y"
	if got := orig["a"].([]any)[0].(map[string]any)["b"]; got != json.Number("1") {
		t.Fatalf("changing the clone changed the original: %v", got)
	}
}
