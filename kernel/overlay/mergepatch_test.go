package overlay_test

import (
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/overlay"
	"github.com/up1x/up1x/kernel/value"
)

func decode(t *testing.T, text string) any {
	t.Helper()
	v, err := value.Decode([]byte(text))
	if err != nil {
		t.Fatalf("decode %s: %v", text, err)
	}
	return v
}

// TestMergePatchExamplesOfTheRFC runs every example of Appendix A of
// RFC 7396.
func TestMergePatchExamplesOfTheRFC(t *testing.T) {
	t.Parallel()
	tests := []struct{ target, patch, want string }{
		{`{"a":"b"}`, `{"a":"c"}`, `{"a":"c"}`},
		{`{"a":"b"}`, `{"b":"c"}`, `{"a":"b","b":"c"}`},
		{`{"a":"b"}`, `{"a":null}`, `{}`},
		{`{"a":"b","b":"c"}`, `{"a":null}`, `{"b":"c"}`},
		{`{"a":["b"]}`, `{"a":"c"}`, `{"a":"c"}`},
		{`{"a":"c"}`, `{"a":["b"]}`, `{"a":["b"]}`},
		{`{"a":{"b":"c"}}`, `{"a":{"b":"d","c":null}}`, `{"a":{"b":"d"}}`},
		{`{"a":[{"b":"c"}]}`, `{"a":[1]}`, `{"a":[1]}`},
		{`["a","b"]`, `["c","d"]`, `["c","d"]`},
		{`{"a":"b"}`, `["c"]`, `["c"]`},
		{`{"a":"foo"}`, `null`, `null`},
		{`{"a":"foo"}`, `"bar"`, `"bar"`},
		{`{"e":null}`, `{"a":1}`, `{"e":null,"a":1}`},
		{`[1,2]`, `{"a":"b","c":null}`, `{"a":"b"}`},
		{`{}`, `{"a":{"bb":{"ccc":null}}}`, `{"a":{"bb":{}}}`},
	}
	for _, tt := range tests {
		got := overlay.MergePatch(decode(t, tt.target), decode(t, tt.patch))
		if diff := cmp.Diff(decode(t, tt.want), got); diff != "" {
			t.Errorf("MergePatch(%s, %s) (-want +got):\n%s", tt.target, tt.patch, diff)
		}
	}
}

func TestMergePatchChangesNeitherValue(t *testing.T) {
	t.Parallel()
	target := decode(t, `{"a":{"b":[1,2]},"c":"d"}`)
	patch := decode(t, `{"a":{"e":{"f":1}},"c":null}`)
	got := overlay.MergePatch(target, patch).(map[string]any)
	got["a"].(map[string]any)["b"].([]any)[0] = "changed"
	got["a"].(map[string]any)["e"].(map[string]any)["f"] = "changed"
	if diff := cmp.Diff(decode(t, `{"a":{"b":[1,2]},"c":"d"}`), target); diff != "" {
		t.Errorf("target changed (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(decode(t, `{"a":{"e":{"f":1}},"c":null}`), patch); diff != "" {
		t.Errorf("patch changed (-want +got):\n%s", diff)
	}
}
