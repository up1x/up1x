package kinds_test

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/value"
)

// newSpec returns a pointer to the spec type of kind.
func newSpec(t *testing.T, kind string) any {
	t.Helper()
	switch kind {
	case "Definition":
		return new(kinds.DefinitionSpec)
	case "Project":
		return new(kinds.ProjectSpec)
	case "Package":
		return new(kinds.PackageSpec)
	case "Policy":
		return new(kinds.PolicySpec)
	case "Role":
		return new(kinds.RoleSpec)
	case "RoleBinding":
		return new(kinds.RoleBindingSpec)
	case "Secret":
		return new(kinds.SecretSpec)
	case "Overlay":
		return new(kinds.OverlaySpec)
	}
	t.Fatalf("no spec type for kind %s", kind)
	return nil
}

// roundTrip decodes v into dst and returns dst encoded back in the value
// model.
func roundTrip(t *testing.T, v, dst any) any {
	t.Helper()
	if err := value.UnmarshalValue(v, dst); err != nil {
		t.Fatalf("decode: %v", err)
	}
	data, err := jsonv2.Marshal(dst)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	got, err := value.Decode(data)
	if err != nil {
		t.Fatalf("decode encoded: %v", err)
	}
	return got
}

func TestSpecsRoundTripTheDesignExamples(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("testdata/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no testdata: %v", err)
	}
	for _, file := range files {
		t.Run(filepath.Base(file), func(t *testing.T) {
			t.Parallel()
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			var obj object.Object
			if err := value.Unmarshal(data, &obj); err != nil {
				t.Fatal(err)
			}
			got := roundTrip(t, obj.Spec, newSpec(t, obj.Kind))
			if diff := cmp.Diff(any(obj.Spec), got); diff != "" {
				t.Errorf("spec round trip (-want +got):\n%s", diff)
			}
			if obj.Kind == "Definition" && obj.Status != nil {
				var st kinds.DefinitionStatus
				got := roundTrip(t, obj.Status, &st)
				if diff := cmp.Diff(any(obj.Status), got); diff != "" {
					t.Errorf("status round trip (-want +got):\n%s", diff)
				}
			}
		})
	}
}

// decodeSpec decodes the JSON text of a spec into dst.
func decodeSpec(in string, dst any) error {
	return value.Unmarshal([]byte(in), dst)
}

func TestUnknownMembersAreRejectedAtEveryLevel(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		kind, in, pointer string
	}{
		{"Definition", `{"group":"g","names":{"kind":"K","plural":"ks"},"versions":[{"name":"v1","schmea":{}}]}`, "/versions/0/schmea"},
		{"Definition", `{"group":"g","names":{"kind":"K","plural":"ks"},"versions":[],"actions":[{"name":"a","traits":{"privilege2":"user"}}]}`, "/actions/0/traits/privilege2"},
		{"Definition", `{"group":"g","names":{"kind":"K","plural":"ks","plurl":"x"},"versions":[]}`, "/names/plurl"},
		{"Definition", `{"group":"g","names":{"kind":"K","plural":"ks"},"versions":[],"compose":[{"id":"c","template":{"apiVersion":"a/v1","kind":"K","metadata":{"annotations":{}}}}]}`, "/compose/0/template/metadata/annotations"},
		{"Package", `{"plugin":{"type":"exec","roles":{"kind":["X"]}}}`, "/plugin/roles/kind"},
		{"Policy", `{"decision":"deny","match":{"kind":["a/B"]}}`, "/match/kind"},
		{"Policy", `{"decision":"require","require":{"input":{"type":"approval","quorm":2}}}`, "/require/input/quorm"},
		{"Role", `{"rules":[{"kinds":[],"verbs":[],"verb":"get"}]}`, "/rules/0/verb"},
		{"RoleBinding", `{"role":"r","subjects":[],"subject":"x"}`, "/subject"},
		{"Secret", `{"keys":[],"value":"hunter2"}`, "/value"},
		{"Overlay", `{"target":{"kind":"K","names":"x"},"patch":{}}`, "/target/names"},
		{"Project", `{"traits":[{"kind":"K","action":"a","set":{"agentc":true}}]}`, "/traits/0/set/agentc"},
	} {
		err := decodeSpec(tt.in, newSpec(t, tt.kind))
		var se *jsonv2.SemanticError
		if !errors.Is(err, jsonv2.ErrUnknownName) || !errors.As(err, &se) {
			t.Errorf("%s %s: err = %v; want ErrUnknownName", tt.kind, tt.in, err)
			continue
		}
		if string(se.JSONPointer) != tt.pointer {
			t.Errorf("%s %s: pointer = %q; want %q", tt.kind, tt.in, se.JSONPointer, tt.pointer)
		}
	}
}

func TestSchemaNumbersKeepTheirText(t *testing.T) {
	t.Parallel()
	var d kinds.DefinitionSpec
	in := `{"group":"g","names":{"kind":"K","plural":"ks"},"versions":[{"name":"v1","schema":{"spec":{"properties":{"n":{"maximum":9007199254740991,"multipleOf":0.1}}}}}]}`
	if err := decodeSpec(in, &d); err != nil {
		t.Fatal(err)
	}
	n := d.Versions[0].Schema.Spec["properties"].(map[string]any)["n"].(map[string]any)
	if n["maximum"] != json.Number("9007199254740991") || n["multipleOf"] != json.Number("0.1") {
		t.Errorf("schema numbers = %#v", n)
	}
}

func TestTraitsAbsentEmptyAndPartialAreDistinct(t *testing.T) {
	t.Parallel()
	var d kinds.DefinitionSpec
	in := `{"group":"g","names":{"kind":"K","plural":"ks"},"versions":[],"actions":[{"name":"absent"},{"name":"empty","traits":{}},{"name":"partial","traits":{"effect":"read"}}]}`
	if err := decodeSpec(in, &d); err != nil {
		t.Fatal(err)
	}
	absent, empty, partial := d.Actions[0].Traits, d.Actions[1].Traits, d.Actions[2].Traits
	if absent != nil {
		t.Errorf("absent traits = %+v; want nil", absent)
	}
	if empty == nil || *empty != (kinds.Traits{}) {
		t.Errorf("empty traits = %+v; want written and empty", empty)
	}
	if partial == nil || partial.Effect != kinds.EffectRead || partial.Privilege != "" {
		t.Errorf("partial traits = %+v", partial)
	}

	worst := kinds.Traits{Effect: kinds.EffectWrite, Reversibility: kinds.Irreversible, Idempotent: new(false), DryRun: new(false), Privilege: kinds.PrivilegeRoot}
	for name, tr := range map[string]*kinds.Traits{"absent": absent, "empty": empty} {
		if diff := cmp.Diff(worst, tr.Complete()); diff != "" {
			t.Errorf("%s Complete (-want +got):\n%s", name, diff)
		}
	}
	wantPartial := worst
	wantPartial.Effect = kinds.EffectRead
	if diff := cmp.Diff(wantPartial, partial.Complete()); diff != "" {
		t.Errorf("partial Complete keeps root when privilege is not written (-want +got):\n%s", diff)
	}
}

func TestOverrideBooleansCanBeUnset(t *testing.T) {
	t.Parallel()
	var p kinds.ProjectSpec
	if err := decodeSpec(`{"traits":[{"kind":"K","action":"a","set":{"effect":"write"}},{"kind":"K","action":"b","set":{"idempotent":false,"dryRun":false,"agentic":true}}]}`, &p); err != nil {
		t.Fatal(err)
	}
	unset, set := p.Traits[0].Set, p.Traits[1].Set
	if unset.Idempotent != nil || unset.DryRun != nil || unset.Agentic != nil {
		t.Errorf("unset booleans = %+v", unset)
	}
	if set.Idempotent == nil || *set.Idempotent || set.DryRun == nil || *set.DryRun || set.Agentic == nil || !*set.Agentic {
		t.Errorf("set booleans = %+v", set)
	}
}

func TestSecretSource(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		in   string
		want *kinds.SecretSource
	}{
		{`{}`, nil},
		{`{"source":"store"}`, &kinds.SecretSource{}},
		{`{"source":{"ref":"vaultsource/main"}}`, &kinds.SecretSource{Ref: "vaultsource/main"}},
	} {
		var s kinds.SecretSpec
		if err := decodeSpec(tt.in, &s); err != nil {
			t.Errorf("%s: %v", tt.in, err)
			continue
		}
		if diff := cmp.Diff(tt.want, s.Source); diff != "" {
			t.Errorf("%s (-want +got):\n%s", tt.in, diff)
		}
	}
	for _, in := range []string{
		`{"source":"vault"}`,
		`{"source":1}`,
		`{"source":["store"]}`,
		`{"source":{"ref":"vaultsource/main","key":"x"}}`,
		`{"source":{"ref":""}}`,
		`{"source":{}}`,
	} {
		var s kinds.SecretSpec
		if err := decodeSpec(in, &s); err == nil {
			t.Errorf("%s: decoded %+v; want error", in, s.Source)
		}
	}
}

func TestProjectShorthandsAreKeptAndReservedKeysRejected(t *testing.T) {
	t.Parallel()
	var p kinds.ProjectSpec
	in := `{"timezone":"UTC","webapps":{"shop-web":{"image":"x","port":9007199254740991}},"commands":{"clean":{"argv":["true"]}}}`
	if err := decodeSpec(in, &p); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"webapps":  map[string]any{"shop-web": map[string]any{"image": "x", "port": json.Number("9007199254740991")}},
		"commands": map[string]any{"clean": map[string]any{"argv": []any{"true"}}},
	}
	if diff := cmp.Diff(want, p.Shorthands); diff != "" {
		t.Errorf("Shorthands (-want +got):\n%s", diff)
	}
	for _, key := range []string{"name", "apiVersion", "kind", "metadata", "spec", "status", "up1x", "project"} {
		var p kinds.ProjectSpec
		err := decodeSpec(`{"`+key+`":{}}`, &p)
		if err == nil || !strings.Contains(err.Error(), "reserved") {
			t.Errorf("member %q: err = %v; want a reserved key error", key, err)
		}
	}
	for _, key := range []string{"name", "description", "groups", "apiVersion", "status"} {
		if !kinds.IsReservedKey(key) {
			t.Errorf("IsReservedKey(%q) = false", key)
		}
	}
	if kinds.IsReservedKey("webapps") {
		t.Error("IsReservedKey(webapps) = true")
	}
}

func TestPolicyQuorumIsAnInteger(t *testing.T) {
	t.Parallel()
	var p kinds.PolicySpec
	if err := decodeSpec(`{"decision":"require","require":{"input":{"type":"approval","quorum":2.0}}}`, &p); err != nil || p.Require.Input.Quorum != 2 {
		t.Errorf("quorum 2.0 = %+v, %v; want 2", p.Require, err)
	}
	if err := decodeSpec(`{"decision":"require","require":{"input":{"type":"approval","quorum":1.5}}}`, &p); err == nil {
		t.Error("quorum 1.5 decoded; want error")
	}
}

func TestDecodeDoesNotFillDefaults(t *testing.T) {
	t.Parallel()
	var p kinds.ProjectSpec
	got := roundTrip(t, map[string]any{"description": "x"}, &p)
	if diff := cmp.Diff(any(map[string]any{"description": "x"}), got); diff != "" {
		t.Errorf("round trip added fields (-want +got):\n%s", diff)
	}
	if p.TimezoneOrDefault() != "UTC" || p.ProfileOrDefault() != kinds.ProfileLocal {
		t.Errorf("defaults = %q, %q", p.TimezoneOrDefault(), p.ProfileOrDefault())
	}
	p = kinds.ProjectSpec{Timezone: "Asia/Makassar", Profile: kinds.ProfileServe}
	if p.TimezoneOrDefault() != "Asia/Makassar" || p.ProfileOrDefault() != kinds.ProfileServe {
		t.Errorf("written values = %q, %q", p.TimezoneOrDefault(), p.ProfileOrDefault())
	}

	var a kinds.Action
	got = roundTrip(t, map[string]any{"name": "deploy"}, &a)
	if diff := cmp.Diff(any(map[string]any{"name": "deploy"}), got); diff != "" {
		t.Errorf("action round trip added fields (-want +got):\n%s", diff)
	}
	if d, err := a.TimeoutOrDefault(); err != nil || d != kinds.DefaultTimeout {
		t.Errorf("TimeoutOrDefault = %v, %v", d, err)
	}
	if a.ConcurrencyOrDefault() != kinds.ConcurrencyObject || a.LogsOrDefault() != kinds.LogsStored {
		t.Errorf("defaults = %q, %q", a.ConcurrencyOrDefault(), a.LogsOrDefault())
	}
	a.Timeout = "1h30m"
	if d, err := a.TimeoutOrDefault(); err != nil || d.Minutes() != 90 {
		t.Errorf("TimeoutOrDefault(1h30m) = %v, %v", d, err)
	}
	for _, bad := range []string{"5", "0s", "-1m", "1d"} {
		a.Timeout = bad
		if _, err := a.TimeoutOrDefault(); err == nil {
			t.Errorf("TimeoutOrDefault(%q) = nil error", bad)
		}
	}
}
