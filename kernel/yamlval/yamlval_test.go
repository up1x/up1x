package yamlval_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/yamlval"
)

// parseOne parses in as the file f.yaml and returns its only document.
func parseOne(t *testing.T, in string) map[string]any {
	t.Helper()
	docs, err := yamlval.Parse("f.yaml", []byte(in))
	if err != nil {
		t.Fatalf("Parse(%q): %v", in, err)
	}
	if len(docs) != 1 {
		t.Fatalf("Parse(%q) returned %d documents, want 1", in, len(docs))
	}
	return docs[0].Value
}

// parseErrors parses in and returns its problems.
func parseErrors(t *testing.T, in string) yamlval.Errors {
	t.Helper()
	docs, err := yamlval.Parse("f.yaml", []byte(in))
	if err == nil {
		t.Fatalf("Parse(%q) = %v, want an error", in, docs)
	}
	var list yamlval.Errors
	if !errors.As(err, &list) {
		t.Fatalf("Parse(%q) error %T is not an Errors: %v", in, err, err)
	}
	return list
}

// wantError checks that in is rejected at line:column with a message that
// contains want.
func wantError(t *testing.T, in string, line, column int, want string) {
	t.Helper()
	list := parseErrors(t, in)
	for _, e := range list {
		if e.Pos.Line == line && e.Pos.Column == column && strings.Contains(e.Msg, want) {
			return
		}
	}
	t.Errorf("Parse(%q) = %v, want an error at %d:%d containing %q", in, list, line, column, want)
}

func TestPlainScalarsFollowTheCoreSchema(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in   string
		want any
	}{
		{"Null", nil},
		{"~", nil},
		{"", nil},
		{"TRUE", true},
		{"False", false},
		{"-0", json.Number("-0")},
		{"1e3", json.Number("1e3")},
		{"0.10", json.Number("0.10")},
		{"9007199254740991", json.Number("9007199254740991")},
		{"yes", "yes"},
		{"on", "on"},
		{"2026-12-12", "2026-12-12"},
		{"1_000", "1_000"},
		{"0b101", "0b101"},
		{"hello world", "hello world"},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			t.Parallel()
			got := parseOne(t, "x: "+tt.in+"\n")
			if diff := cmp.Diff(map[string]any{"x": tt.want}, got); diff != "" {
				t.Errorf("x: %s (-want +got):\n%s", tt.in, diff)
			}
		})
	}
}

func TestQuotedAndBlockScalarsAreStrings(t *testing.T) {
	t.Parallel()
	got := parseOne(t, "a: \"9007199254740993\"\nb: 'true'\nc: |\n  1\nd: >\n  ~\ne: \"\"\n")
	want := map[string]any{"a": "9007199254740993", "b": "true", "c": "1\n", "d": "~\n", "e": ""}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("(-want +got):\n%s", diff)
	}
}

func TestNumbersThatJSONCannotWriteAreRejected(t *testing.T) {
	t.Parallel()
	for _, in := range []string{"012", "0x1F", "0o17", "+1", ".5", "1.", ".inf", "-.Inf", ".nan"} {
		t.Run(in, func(t *testing.T) {
			t.Parallel()
			wantError(t, "x: "+in+"\n", 1, 4, "JSON cannot write")
		})
	}
}

func TestNumbersThatChangeInBinary64AreRejected(t *testing.T) {
	t.Parallel()
	wantError(t, "a: 1\nx: 0.10000000000000001\n", 2, 4, "write it as a string")
	wantError(t, "spec:\n  x: 9007199254740993\n", 2, 6, "write it as a string")
	if got := parseOne(t, "x: \"9007199254740993\"\n"); got["x"] != "9007199254740993" {
		t.Errorf("quoted number = %#v, want the string", got["x"])
	}
}

func TestKeysMustReadAsStrings(t *testing.T) {
	t.Parallel()
	rejected := []struct {
		in, want     string
		line, column int
	}{
		{"yes: 1\n", "quote the key", 1, 1},
		{"Off: 1\n", "quote the key", 1, 1},
		{"on: 1\n", "quote the key", 1, 1},
		{"y: 1\n", "quote the key", 1, 1},
		{"true: 1\n", "quote the key", 1, 1},
		{"1: a\n", "quote the key", 1, 1},
		{"1.5: a\n", "quote the key", 1, 1},
		{"0x1F: a\n", "quote the key", 1, 1},
		{"~: 1\n", "quote the key", 1, 1},
		{"null: 1\n", "quote the key", 1, 1},
		{": 1\n", "quote the key", 1, 1},
		{"? [a, b]\n: 1\n", "cannot be keys", 1, 3},
		{"? {a: 1}\n: 1\n", "cannot be keys", 1, 3},
	}
	for _, tt := range rejected {
		t.Run(tt.in, func(t *testing.T) {
			t.Parallel()
			wantError(t, tt.in, tt.line, tt.column, tt.want)
		})
	}
	got := parseOne(t, "\"yes\": 1\n'1': 2\n\"on\": 3\nyesterday: 4\n\"\": 5\n")
	want := map[string]any{"yes": json.Number("1"), "1": json.Number("2"), "on": json.Number("3"), "yesterday": json.Number("4"), "": json.Number("5")}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("quoted keys (-want +got):\n%s", diff)
	}
}

func TestDuplicateKeysAreRejectedWithBothPositions(t *testing.T) {
	t.Parallel()
	wantError(t, "a: 1\n\"a\": 2\n", 2, 1, "first at line 1, column 1")
	wantError(t, "m:\n  k: 1\n  'k': 2\n", 3, 3, "first at line 2, column 3")
	got := parseOne(t, "a: {k: 1}\nb: {k: 2}\n")
	if len(got) != 2 {
		t.Errorf("same key in different mappings: got %v", got)
	}
}

func TestYAMLFeaturesOutsideJSONAreRejected(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, in     string
		line, column int
		want         string
	}{
		{"anchor and alias", "a: &x 1\nb: *x\n", 1, 4, "anchors (&x) are not supported"},
		{"alias", "a: &x 1\nb: *x\n", 2, 4, "aliases (*x) are not supported"},
		{"merge key", "a: {x: 1}\nb:\n  <<: {y: 2}\n", 3, 3, "merge keys"},
		{"standard tag", "a: !!str x\n", 1, 4, "tags (!!str) are not supported; quote"},
		{"local tag", "a: !foo x\n", 1, 4, "tags (!foo) are not supported"},
		{"non-specific tag", "a: ! x\n", 1, 4, "tags (!) are not supported"},
		{"tagged mapping", "a: !!map {x: 1}\n", 1, 4, "tags (!!map) are not supported"},
		{"tagged key", "!!str 1: a\n", 1, 1, "tags (!!str) are not supported"},
		{"YAML directive", "%YAML 1.1\n---\na: 1\n", 1, 1, "directives"},
		{"TAG directive", "%TAG !e! tag:example.com:\n---\na: 1\n", 1, 1, "directives"},
		{"unpaired surrogate escape", "a: \"\\" + "ud800\"\n", 1, 7, "escape"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			wantError(t, tt.in, tt.line, tt.column, tt.want)
		})
	}
}

func TestDocuments(t *testing.T) {
	t.Parallel()
	docs, err := yamlval.Parse("f.yaml", []byte("a: 1\n---\n# only a comment\n---\nb: 2\n"))
	if err != nil {
		t.Fatal(err)
	}
	var got []map[string]any
	for _, d := range docs {
		got = append(got, d.Value)
	}
	want := []map[string]any{{"a": json.Number("1")}, {"b": json.Number("2")}}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("(-want +got):\n%s", diff)
	}
	for _, in := range []string{"", "# nothing\n", "---\n---\n"} {
		docs, err := yamlval.Parse("f.yaml", []byte(in))
		if err != nil || len(docs) != 0 {
			t.Errorf("Parse(%q) = %v, %v; want no documents", in, docs, err)
		}
	}
	wantError(t, "- a\n- b\n", 1, 1, "must be a mapping")
	wantError(t, "a: 1\n---\nhello\n", 3, 1, "must be a mapping")
	wantError(t, "--- ~\n", 1, 5, "must be a mapping")
}

func TestEncodingMustBeUTF8(t *testing.T) {
	t.Parallel()
	got := parseOne(t, "\xef\xbb\xbfa: 1\n")
	if diff := cmp.Diff(map[string]any{"a": json.Number("1")}, got); diff != "" {
		t.Errorf("UTF-8 with BOM (-want +got):\n%s", diff)
	}
	wantError(t, "\xff\xfea\x00:\x00 \x001\x00\n\x00", 1, 1, "not valid UTF-8")
	wantError(t, "a: 1\nb: caf\xe9\n", 2, 7, "not valid UTF-8")
	wantError(t, "a: \xed\xa0\x80\n", 1, 4, "not valid UTF-8")
}

func TestPositionsOfPointers(t *testing.T) {
	t.Parallel()
	in := "kind: A\nspec:\n  ports:\n    - 80\n    - 443\n  \"a/b\": {\"c~d\": 1}\n---\nspec:\n  ports: [1, 2]\n"
	docs, err := yamlval.Parse("f.yaml", []byte(in))
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		doc          int
		ptr          string
		line, column int
	}{
		{0, "", 1, 1},
		{0, "/spec", 2, 1},
		{0, "/spec/ports", 3, 3},
		{0, "/spec/ports/1", 5, 7},
		{0, "/spec/a~1b/c~0d", 6, 11},
		{0, "/spec/missing", 2, 1},
		{0, "/spec/ports/2", 3, 3},
		{0, "/spec/ports/01", 3, 3},
		{1, "/spec/ports/1", 9, 14},
	}
	for _, tt := range tests {
		got := docs[tt.doc].Position(tt.ptr)
		want := yamlval.Position{File: "f.yaml", Line: tt.line, Column: tt.column}
		if got != want {
			t.Errorf("document %d Position(%q) = %v, want %v", tt.doc, tt.ptr, got, want)
		}
	}
	if got := docs[0].ErrorAt("/spec/ports/1", "bad port").Error(); got != "f.yaml:5:7: bad port" {
		t.Errorf("ErrorAt = %q", got)
	}
}

func TestColumnsCountCharacters(t *testing.T) {
	t.Parallel()
	wantError(t, "\"日本\": 0x1\n", 1, 7, "JSON cannot write")
}

func TestErrorsAreSortedAndAllReported(t *testing.T) {
	t.Parallel()
	list := parseErrors(t, "b: 0x1\na: !!str x\nyes: 1\n")
	var got []string
	for _, e := range list {
		got = append(got, e.Pos.String())
	}
	want := []string{"f.yaml:1:4", "f.yaml:2:4", "f.yaml:3:1"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("(-want +got):\n%s", diff)
	}
}

func TestNestingIsLimited(t *testing.T) {
	t.Parallel()
	ok := "a: " + strings.Repeat("[", 9999) + strings.Repeat("]", 9999) + "\n"
	if _, err := yamlval.Parse("f.yaml", []byte(ok)); err != nil {
		t.Errorf("depth 10000: %v", err)
	}
	// Block and flow nesting together go past the limit of each one alone.
	deep := "a:\n  b: " + strings.Repeat("[", 9999) + strings.Repeat("]", 9999) + "\n"
	list := parseErrors(t, deep)
	if !strings.Contains(list.Error(), "deeper than 10000") {
		t.Errorf("depth 10001: %v", list)
	}
}

func TestSyntaxErrorsHaveAPosition(t *testing.T) {
	t.Parallel()
	list := parseErrors(t, "a: [1, 2\nb: 3\n")
	if len(list) != 1 || list[0].Pos.Line == 0 {
		t.Errorf("got %v, want one error with a position", list)
	}
}

func FuzzParse(f *testing.F) {
	for _, s := range []string{
		"a: 1\n",
		"a: [1, {b: c}]\n---\nd: \"e\"\n",
		"x: 0.10000000000000001\n",
		"on: 1\n",
		"a: &x 1\nb: *x\n",
		"%YAML 1.1\n---\na: 1\n",
		"? [a]\n: 1\n",
		"a: |\n  text\n",
		"\xef\xbb\xbfa: \"\\x80\"\n",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		docs, err := yamlval.Parse("f.yaml", data)
		if err != nil {
			return
		}
		for _, d := range docs {
			if _, err := jcs.Marshal(d.Value); err != nil {
				t.Fatalf("accepted %q but jcs.Marshal fails: %v", data, err)
			}
			_ = d.Position("/a/0/b")
		}
	})
}
