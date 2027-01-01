package kinds_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/value"
)

// validate decodes the JSON text of a manifest and validates it. It returns
// the problems, or nil when the manifest is valid.
func validate(t *testing.T, manifest string) []schema.Problem {
	t.Helper()
	var obj object.Object
	if err := value.Unmarshal([]byte(manifest), &obj); err != nil {
		t.Fatalf("decode %s: %v", manifest, err)
	}
	err := kinds.Validate(obj)
	if err == nil {
		return nil
	}
	var ve *schema.ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("Validate(%s) error %T is not a ValidationError: %v", manifest, err, err)
	}
	return ve.Problems
}

// wantProblem checks that manifest is rejected with a problem at ptr whose
// message contains msg, and with no other problem at or under ptr.
func wantProblem(t *testing.T, manifest, ptr, msg string) {
	t.Helper()
	ps := validate(t, manifest)
	found := false
	for _, p := range ps {
		switch {
		case p.Pointer == ptr && strings.Contains(p.Message, msg):
			found = true
		case p.Pointer == ptr || strings.HasPrefix(p.Pointer, ptr+"/"):
			t.Errorf("%s: unexpected problem %v", manifest, p)
		}
	}
	if !found {
		t.Errorf("%s: problems %v, want one at %q containing %q", manifest, ps, ptr, msg)
	}
}

// manifest returns a manifest of kind with the name and the JSON text of the
// spec.
func manifest(kind, name, spec string) string {
	return `{"apiVersion": "up1x.dev/v1alpha1", "kind": "` + kind + `", "metadata": {"name": "` + name + `"}, "spec": ` + spec + `}`
}

// definition returns a Definition with the JSON text of one action.
func definition(action string) string {
	return manifest("Definition", "things.example.dev", `{"group": "example.dev", "names": {"kind": "Thing", "plural": "things"}, "versions": [{"name": "v1"}], "actions": [`+action+`]}`)
}

// step returns a Definition whose action has one step with more.
func step(more string) string {
	return definition(`{"name": "a", "steps": [{"target": "host/local", "action": "exec", ` + more + `}]}`)
}

func TestClosedEnumsAndShapesAreChecked(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, manifest, ptr, msg string
	}{
		{"surface", manifest("Policy", "p", `{"decision": "deny", "match": {"surfaces": ["ssh"]}}`), "/spec/match/surfaces/0", "must be one of"},
		{"decision", manifest("Policy", "p", `{"decision": "maybe"}`), "/spec/decision", "must be one of"},
		{"verb", manifest("Role", "r", `{"rules": [{"kinds": ["example.dev/Thing"], "verbs": ["write"]}]}`), "/spec/rules/0/verbs/0", "must be one of"},
		{"verb update", manifest("Role", "r", `{"rules": [{"kinds": ["example.dev/Thing"], "verbs": ["get", "update"]}]}`), "/spec/rules/0/verbs/1", "must be one of"},
		{"effect", definition(`{"name": "a", "traits": {"effect": "delete"}}`), "/spec/actions/0/traits/effect", "must be one of"},
		{"concurrency", definition(`{"name": "a", "concurrency": "global"}`), "/spec/actions/0/concurrency", "must be one of"},
		{"profile", manifest("Project", "p", `{"profile": "strict"}`), "/spec/profile", "must be one of"},
		{"package object profile", manifest("Package", "p", `{"objects": [{"path": "o.yaml", "profiles": ["cloud"]}]}`), "/spec/objects/0/profiles/0", "must be one of"},
		{"timeout in days", definition(`{"name": "a", "timeout": "7d"}`), "/spec/actions/0/timeout", "does not match pattern"},
		{"timeout without unit", definition(`{"name": "a", "timeout": "10"}`), "/spec/actions/0/timeout", "does not match pattern"},
		{"zero timeout", definition(`{"name": "a", "timeout": "0m"}`), "/spec/actions/0/timeout", "does not match pattern"},
		{"expiry in days", manifest("Policy", "p", `{"decision": "require", "require": {"input": {"type": "approval", "expiresIn": "1d"}}}`), "/spec/require/input/expiresIn", "does not match pattern"},
		{"timeout too long", definition(`{"name": "a", "timeout": "9999999999h"}`), "/spec/actions/0/timeout", "invalid duration"},
		{"maxTimeout in days", definition(`{"name": "a", "maxTimeout": "7d"}`), "/spec/actions/0/maxTimeout", "does not match pattern"},
		{"maxTimeout too long", definition(`{"name": "a", "maxTimeout": "9999999999h"}`), "/spec/actions/0/maxTimeout", "invalid duration"},
		{"maxTimeout shorter than the timeout", definition(`{"name": "a", "timeout": "1h30m", "maxTimeout": "1h"}`), "/spec/actions/0/maxTimeout", "maxTimeout 1h is shorter than the timeout of action a, 1h30m"},
		{"maxTimeout shorter than the default timeout", definition(`{"name": "a", "maxTimeout": "1m"}`), "/spec/actions/0/maxTimeout", "shorter than the timeout of action a, 5m"},
		{"step without a target", definition(`{"name": "a", "steps": [{"action": "b"}]}`), "/spec/actions/0/steps/0", `missing required field "target"`},
		{"step without an action", definition(`{"name": "a", "finally": [{"target": "host/local"}]}`), "/spec/actions/0/finally/0", `missing required field "action"`},
		{"no steps", definition(`{"name": "a", "steps": []}`), "/spec/actions/0/steps", "minItems"},
		{"step with if", step(`"if": "true"`), "/spec/actions/0/steps/0/if", "unknown field"},
		{"parallel beside a target", definition(`{"name": "a", "steps": [{"name": "b", "needs": [], "continueOnError": true, "parallel": [{"target": "host/local", "action": "exec"}]}]}`), "/spec/actions/0/steps/0/needs", "an item with parallel has no needs of its own"},
		{"parallel within parallel", definition(`{"name": "a", "finally": [{"parallel": [{"parallel": [{"target": "host/local", "action": "exec"}]}]}]}`), "/spec/actions/0/finally/0/parallel/0/parallel", "unknown field"},
		{"parallel of none", definition(`{"name": "a", "steps": [{"parallel": []}]}`), "/spec/actions/0/steps/0/parallel", "minItems"},
		{"step of parallel without a target", definition(`{"name": "a", "steps": [{"parallel": [{"action": "exec"}]}]}`), "/spec/actions/0/steps/0/parallel/0", `missing required field "target"`},
		{"retry without max", step(`"retry": {"backoff": "30s"}`), "/spec/actions/0/steps/0/retry", `missing required field "max"`},
		{"retry too often", step(`"retry": {"max": 11}`), "/spec/actions/0/steps/0/retry/max", "maximum"},
		{"retry never", step(`"retry": {"max": 0}`), "/spec/actions/0/steps/0/retry/max", "minimum"},
		{"backoff in days", step(`"retry": {"max": 1, "backoff": "1d"}`), "/spec/actions/0/steps/0/retry/backoff", "does not match pattern"},
		{"backoff too long", definition(`{"name": "a", "steps": [{"parallel": [{"target": "host/local", "action": "exec", "retry": {"max": 1, "backoff": "9999999999h"}}]}]}`), "/spec/actions/0/steps/0/parallel/0/retry/backoff", "invalid duration"},
		{"step with a number as when", step(`"when": 1`), "/spec/actions/0/steps/0/when", "want"},
		{"step with an empty when", step(`"when": ""`), "/spec/actions/0/steps/0/when", "minLength"},
		{"step timeout in days", step(`"timeout": "7d"`), "/spec/actions/0/steps/0/timeout", "does not match pattern"},
		{"step timeout too long", step(`"timeout": "9999999999h"`), "/spec/actions/0/steps/0/timeout", "invalid duration"},
		{"calls", definition(`{"name": "a", "calls": [{"id": "b", "child": "c"}]}`), "/spec/actions/0/calls", "unknown field"},
		{"steps from nowhere", definition(`{"name": "a", "stepsFrom": {}}`), "/spec/actions/0/stepsFrom", `missing required field "path"`},
		{"ask in a kind", step(`"ask": {"type": "text", "prompt": "Why?"}`), "/spec/actions/0/steps/0/ask", "not supported yet"},
		{"unknown field", manifest("Secret", "s", `{"keys": ["a"], "value": "hunter2"}`), "/spec/value", "unknown field"},
		{"traitsWhen without its condition", definition(`{"name": "a", "traitsWhen": [{"if": "true", "set": {"privilege": "root"}}]}`), "/spec/actions/0/traitsWhen/0/if", "unknown field"},
		{"missing field", manifest("RoleBinding", "b", `{"role": "r"}`), "/spec", `missing required field "subjects"`},
		{"policy item not an object", manifest("Project", "p", `{"policies": ["deny all"]}`), "/spec/policies/0", "want object"},
		{"project name in spec", manifest("Project", "p", `{"name": "shop"}`), "/spec/name", "not allowed"},
		{"shorthand item name", manifest("Project", "p", `{"webapps": {"Shop": {}}}`), "/spec/webapps/Shop", "field name"},
		{"shorthand item ownership", manifest("Project", "p", `{"webapps": {"shop": {"metadata": {"annotations": {"up1x.dev/ownership": "adopted"}}}}}`), "/spec/webapps/shop/metadata/annotations/up1x.dev~1ownership", "must be one of"},
		{"shorthand item ownership outside the annotations", manifest("Project", "p", `{"webapps": {"shop": {"metadata": {"ownership": "observed"}}}}`), "/spec/webapps/shop/metadata/ownership", `unknown field "ownership"`},
		{"package nested under spec", manifest("Package", "p", `{"package": {"version": "1.0.0"}}`), "/spec/package", "unknown field"},
		{"package without version", manifest("Package", "p", `{"license": "MIT"}`), "/spec", `missing required field "version"`},
		{"package version with v", manifest("Package", "p", `{"version": "v1.0.0"}`), "/spec/version", "v1.0.0"},
		{"package version not semver", manifest("Package", "p", `{"version": "1.0"}`), "/spec/version", "1.0"},
		{"quorum of zero", manifest("Policy", "p", `{"decision": "require", "require": {"input": {"type": "approval", "quorum": 0}}}`), "/spec/require/input/quorum", "minimum"},
		{"overlay with name and selector", manifest("Overlay", "o", `{"target": {"kind": "WebApp", "name": "a", "labelSelector": {}}, "patch": {}}`), "/spec/target", "exactly one of name and labelSelector"},
		{"overlay without name or selector", manifest("Overlay", "o", `{"target": {"kind": "WebApp"}, "patch": {}}`), "/spec/target", "exactly one of name and labelSelector"},
		{"overlay patching the name", manifest("Overlay", "o", `{"target": {"kind": "WebApp", "name": "a"}, "patch": {"metadata": {"name": "b"}}}`), "/spec/patch/metadata/name", "unknown field"},
		{"overlay patching the status", manifest("Overlay", "o", `{"target": {"kind": "WebApp", "name": "a"}, "patch": {"status": {}}}`), "/spec/patch/status", "unknown field"},
		{"overlay removing a label", manifest("Overlay", "o", `{"target": {"kind": "WebApp", "name": "a"}, "patch": {"metadata": {"labels": {"env": null}}}}`), "/spec/patch/metadata/labels/env", `null would remove label "env"`},
		{"overlay label of the kernel", manifest("Overlay", "o", `{"target": {"kind": "WebApp", "name": "a"}, "patch": {"metadata": {"labels": {"up1x.dev/parent": "x"}}}}`), "/spec/patch/metadata/labels/up1x.dev~1parent", "no Overlay writes"},
		{"overlay annotation of the kernel", manifest("Overlay", "o", `{"target": {"kind": "WebApp", "name": "a"}, "patch": {"metadata": {"annotations": {"up1x.dev/note": null}}}}`), "/spec/patch/metadata/annotations/up1x.dev~1note", "no Overlay writes"},
		{"overlay ownership", manifest("Overlay", "o", `{"target": {"kind": "WebApp", "name": "a"}, "patch": {"metadata": {"annotations": {"up1x.dev/ownership": "managed"}}}}`), "/spec/patch/metadata/annotations/up1x.dev~1ownership", "no Overlay writes"},
		{"overlay taking the ownership away", manifest("Overlay", "o", `{"target": {"kind": "WebApp", "name": "a"}, "patch": {"metadata": {"annotations": {"up1x.dev/ownership": null}}}}`), "/spec/patch/metadata/annotations/up1x.dev~1ownership", "no Overlay writes"},
		{"overlay label that is not a string", manifest("Overlay", "o", `{"target": {"kind": "WebApp", "name": "a"}, "patch": {"metadata": {"labels": {"replicas": 3}}}}`), "/spec/patch/metadata/labels/replicas", "want"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			wantProblem(t, tt.manifest, tt.ptr, tt.msg)
		})
	}
}

func TestDurationsOfWholeUnitsAreAccepted(t *testing.T) {
	t.Parallel()
	for _, d := range []string{"10m", "24h", "1h30m", "90s", "1h1m1s"} {
		if ps := validate(t, definition(`{"name": "a", "timeout": "`+d+`", "timeoutFrom": {"path": "spec.timeout", "max": "`+d+`"}, "maxTimeout": "`+d+`"}`)); ps != nil {
			t.Errorf("timeout %s: %v", d, ps)
		}
	}
}

func TestMetadataAManifestMayNotWrite(t *testing.T) {
	t.Parallel()
	secret := func(meta string) string {
		return `{"apiVersion": "up1x.dev/v1alpha1", "kind": "Secret", "metadata": ` + meta + `, "spec": {}}`
	}
	tests := []struct {
		name, manifest, ptr, msg string
	}{
		{"uid", secret(`{"name": "s", "uid": "0190a7e4-8f3c-7d2a-9b1e-3f9c2e7a1b2c"}`), "/metadata/uid", "written by the kernel"},
		{"generation", secret(`{"name": "s", "generation": 3}`), "/metadata/generation", "written by the kernel"},
		{"resource version", secret(`{"name": "s", "resourceVersion": "7"}`), "/metadata/resourceVersion", "written by the kernel"},
		{"owner references", secret(`{"name": "s", "ownerReferences": []}`), "/metadata/ownerReferences", "written by the kernel"},
		{"finalizers", secret(`{"name": "s", "finalizers": ["x"]}`), "/metadata/finalizers", "written by the kernel"},
		{"deletion timestamp", secret(`{"name": "s", "deletionTimestamp": "2026-12-12T00:00:00Z"}`), "/metadata/deletionTimestamp", "written by the kernel"},
		{"adopted", secret(`{"name": "s", "annotations": {"up1x.dev/ownership": "adopted"}}`), "/metadata/annotations/up1x.dev~1ownership", `must be "managed" or "observed"`},
		{"namespace", secret(`{"name": "s", "namespace": "prod"}`), "/metadata/namespace", "not supported"},
		{"uppercase name", secret(`{"name": "Shop"}`), "/metadata/name", "lowercase"},
		{"dotted name", secret(`{"name": "a.b"}`), "/metadata/name", "lowercase"},
		{"no name", secret(`{}`), "/metadata", `missing required field "name"`},
		{"status", `{"apiVersion": "up1x.dev/v1alpha1", "kind": "Secret", "metadata": {"name": "s"}, "status": {"ready": true}}`, "/status", "owner of the kind"},
		{"definition name", manifest("Definition", "Things", `{"group": "example.dev", "names": {"kind": "Thing", "plural": "things"}, "versions": [{"name": "v1"}]}`), "/metadata/name", "lowercase"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			wantProblem(t, tt.manifest, tt.ptr, tt.msg)
		})
	}
	valid := []string{
		secret(`{"name": "s", "namespace": "default", "labels": {"env": "prod"}, "annotations": {"note": "x", "up1x.dev/ownership": "observed"}}`),
		secret(`{"name": "s", "annotations": {"up1x.dev/ownership": "managed"}}`),
		manifest("Definition", "things.example.dev", `{"group": "example.dev", "names": {"kind": "Thing", "plural": "things"}, "versions": [{"name": "v1"}]}`),
		manifest("Package", "p", `{"version": "0.1.0-alpha.1+build.5", "plugin": {"type": "exec", "entry": "bin/p"}}`),
	}
	for _, m := range valid {
		if ps := validate(t, m); ps != nil {
			t.Errorf("%s: %v", m, ps)
		}
	}
}

func TestOnlyDeclaredKernelKindsAreValidated(t *testing.T) {
	t.Parallel()
	wantProblem(t, manifest("Run", "r", `{}`), "/kind", "written by the kernel")
	wantProblem(t, manifest("Input", "i", `{}`), "/kind", "written by the kernel")
	wantProblem(t, manifest("Plugin", "p", `{}`), "/kind", "written by the kernel")
	wantProblem(t, manifest("Service", "s", `{}`), "/kind", "not a kernel kind")
	wantProblem(t, `{"apiVersion": "up1x.dev/v1", "kind": "Secret", "metadata": {"name": "s"}}`, "/apiVersion", "up1x.dev/v1alpha1")
}

func TestDeferredFeaturesAreNotSupportedYet(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, manifest, ptr string
	}{
		{"second version", manifest("Definition", "things.example.dev", `{"group": "example.dev", "names": {"kind": "Thing", "plural": "things"}, "versions": [{"name": "v1alpha1"}, {"name": "v1"}]}`), "/spec/versions/1"},
		{"docker plugin", manifest("Package", "p", `{"plugin": {"type": "docker"}}`), "/spec/plugin/type"},
		{"wasm plugin", manifest("Package", "p", `{"plugin": {"type": "wasm"}}`), "/spec/plugin/type"},
		{"values", manifest("Package", "p", `{"values": {"port": 80}}`), "/spec/values"},
		{"interactive action", definition(`{"name": "a", "interactive": true}`), "/spec/actions/0/interactive"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			wantProblem(t, tt.manifest, tt.ptr, "not supported yet")
		})
	}
	if ps := validate(t, definition(`{"name": "a", "interactive": false}`)); ps != nil {
		t.Errorf("interactive false: %v", ps)
	}
}

func TestProblemsOfOtherPartsAreStillReported(t *testing.T) {
	t.Parallel()
	ps := validate(t, manifest("Package", "p", `{"values": {}, "plugin": {"type": "exec", "entri": "bin/x"}}`))
	want := map[string]bool{"/spec/plugin/entri": false, "/spec/values": false}
	for _, p := range ps {
		if _, ok := want[p.Pointer]; ok {
			want[p.Pointer] = true
		}
	}
	for ptr, found := range want {
		if !found {
			t.Errorf("problems %v, want one at %s", ps, ptr)
		}
	}
}
