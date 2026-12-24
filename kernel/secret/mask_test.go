package secret_test

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/secret"
)

func masker(secrets ...string) *secret.Masker {
	m := secret.NewMasker()
	for _, s := range secrets {
		m.Add(s)
	}
	return m
}

// Masking works on decoded strings, so a secret with a quote is masked
// where it stands, not where its JSON text would.
func TestASecretWithAQuoteIsMaskedInTheDecodedString(t *testing.T) {
	t.Parallel()
	m := masker(`pa"ss-word`)
	got := m.Value(map[string]any{"debug": `connect with pa"ss-word now`})
	want := map[string]any{"debug": "connect with *** now"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("(-want +got):\n%s", diff)
	}
	// Escaped as in a JSON string, as a plugin may log it.
	if got := m.Text(`{"password":"pa\"ss-word"}`); got != `{"password":"***"}` {
		t.Errorf("Text = %q", got)
	}
}

func TestAOneLetterSecretDoesNotMaskOtherText(t *testing.T) {
	t.Parallel()
	m := masker("e")
	in := map[string]any{"image": "ghcr.io/x:2.0", "exact": "e"}
	want := map[string]any{"image": "ghcr.io/x:2.0", "exact": secret.Marker}
	if diff := cmp.Diff(want, m.Value(in)); diff != "" {
		t.Errorf("(-want +got):\n%s", diff)
	}
}

func TestEncodedFormsOfASecretAreMasked(t *testing.T) {
	t.Parallel()
	const v = "secret-123/+?&="
	m := masker(v)
	for _, form := range []string{
		v,
		base64.StdEncoding.EncodeToString([]byte(v)),
		base64.RawStdEncoding.EncodeToString([]byte(v)),
		base64.URLEncoding.EncodeToString([]byte(v)),
		base64.RawURLEncoding.EncodeToString([]byte(v)),
		url.QueryEscape(v),
		url.PathEscape(v),
		"secret-123~1+?&=",
	} {
		if got := m.String("auth: " + form + ";"); got != "auth: ***;" {
			t.Errorf("String with %q = %q", form, got)
		}
	}
}

func TestADerivedValueIsMaskedOnceRegistered(t *testing.T) {
	t.Parallel()
	m := masker("rahasia123")
	derived := base64.StdEncoding.EncodeToString([]byte("user:rahasia123"))
	in := map[string]any{"auth": "Basic " + derived}
	if got := m.Value(in).(map[string]any)["auth"]; got != "Basic "+derived {
		t.Fatalf("a derived value was masked before it was registered: %v", got)
	}
	m.Add(derived)
	if got := m.Value(in).(map[string]any)["auth"]; got != "Basic ***" {
		t.Errorf("auth = %v", got)
	}
}

// A value that is masked by itself, such as a checkpoint, keeps the names of
// its members: only what knows its schema can tell which are data.
func TestTheMaskerLeavesTheNamesOfMembers(t *testing.T) {
	t.Parallel()
	m := masker("tok-0123456789")
	in := map[string]any{"tok-0123456789": []any{"tok-0123456789", map[string]any{"tok-0123456789": 1}}}
	want := map[string]any{"tok-0123456789": []any{secret.Marker, map[string]any{"tok-0123456789": 1}}}
	if diff := cmp.Diff(want, m.Value(in)); diff != "" {
		t.Errorf("(-want +got):\n%s", diff)
	}
}

func TestOnlyANumberWrittenAsALongSecretIsMasked(t *testing.T) {
	t.Parallel()
	m := masker("123456789", "8080", "1.50e+10")
	in := []any{
		json.Number("123456789"), json.Number("1234567890"), json.Number("123456789.0"), json.Number("8080"),
		json.Number("1.50e+10"), json.Number("15000000000"),
	}
	want := []any{
		secret.Marker, json.Number("1234567890"), json.Number("123456789.0"), json.Number("8080"),
		secret.Marker, json.Number("15000000000"),
	}
	if diff := cmp.Diff(want, m.Value(in)); diff != "" {
		t.Errorf("(-want +got):\n%s", diff)
	}
}

func TestAShortSecretIsMaskedOnlyWhereItIsAWholeLine(t *testing.T) {
	t.Parallel()
	m := masker("pass")
	if got := m.Text("compass\npass\r\npassword pass\n"); got != "compass\n***\r\npassword pass\n" {
		t.Errorf("Text = %q", got)
	}
	if got := m.String("pass"); got != secret.Marker {
		t.Errorf("String = %q", got)
	}
	if got := m.String("a pass"); got != "a pass" {
		t.Errorf("String = %q", got)
	}
}

func TestTheLongestFormWins(t *testing.T) {
	t.Parallel()
	// The padded base64 form starts where the form without padding does;
	// no padding may be left behind.
	m := masker("abcdefgh")
	b64 := base64.StdEncoding.EncodeToString([]byte("abcdefgh"))
	if got := m.String(b64); got != secret.Marker {
		t.Errorf("String(%q) = %q", b64, got)
	}
}

func TestANilMaskerMasksNothing(t *testing.T) {
	t.Parallel()
	var m *secret.Masker
	m.Add("x")
	if m.String("x") != "x" || m.Text("x") != "x" || m.Map(map[string]any{"a": "x"})["a"] != "x" {
		t.Error("a nil Masker masked")
	}
}

// A plugin may write a secret with every character beyond ASCII escaped,
// in upper or lower case hex digits, or percent-encoded in lower case.
func TestASecretBeyondASCIIIsMaskedInItsEscapedForms(t *testing.T) {
	t.Parallel()
	const v = "pässwörd-😀"
	m := masker(v)
	for _, in := range []string{
		`pässwörd-😀`,
		`pässwörd-😀`,
		url.QueryEscape(v),
		"p%c3%a4ssw%c3%b6rd-%f0%9f%98%80",
		url.PathEscape(v),
	} {
		if got := m.Text("say " + in + " now"); got != "say *** now" {
			t.Errorf("Text(%q) = %q", in, got)
		}
	}
}

func TestACutNeverFallsInsideASecret(t *testing.T) {
	t.Parallel()
	const v = "tok-0123456789"
	m := masker(v)
	text := "before " + v + " after"
	start := len("before ")
	for limit := start + 1; limit < start+len(v); limit++ {
		if got := m.Cut(text, limit); got != start {
			t.Errorf("Cut at %d = %d, want %d", limit, got, start)
		}
	}
	if got := m.Cut(text, start+len(v)); got != start+len(v) {
		t.Errorf("Cut right after the secret = %d", got)
	}
	if m.Hold() < len(v)-1 {
		t.Errorf("Hold = %d, want at least %d", m.Hold(), len(v)-1)
	}
	if (*secret.Masker)(nil).Hold() != 0 {
		t.Error("a nil Masker holds bytes back")
	}
}
