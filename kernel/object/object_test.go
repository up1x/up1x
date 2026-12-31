package object_test

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/value"
)

// fullObject has every envelope field, in the order Object marshals them
// with sorted map keys.
const fullObject = `{
  "apiVersion": "runtime.up1x.dev/v1alpha1",
  "kind": "Service",
  "metadata": {
    "name": "toko-web",
    "namespace": "default",
    "uid": "019b2f3a-1c2d-7e4f-8a1b-00003f9c2e7a",
    "generation": 3,
    "resourceVersion": "812",
    "labels": {"env": "prod"},
    "annotations": {"note": "free text", "up1x.dev/ownership": "observed"},
    "ownerReferences": [
      {"apiVersion": "web.example.com/v1", "kind": "WebApp", "name": "toko", "uid": "019b2f3a-77aa-7bbb-9ccc-0000deadbeef"}
    ],
    "finalizers": ["up1x.dev/children"],
    "deletionTimestamp": "2026-12-12T10:00:00Z"
  },
  "spec": {"image": "ghcr.io/budi/toko:2.0", "ratio": 0.10, "replicas": 9007199254740991},
  "status": {
    "conditions": [
      {"lastTransitionTime": "2026-12-12T10:00:00Z", "message": "running", "reason": "Converged", "status": "True", "type": "Ready"}
    ],
    "convergedGeneration": 3,
    "observedGeneration": 3,
    "outputs": {"url": "http://localhost:8080"},
    "ownership": "adopted",
    "results": {"check": {"at": "2026-12-12T10:00:00Z", "run": "019b2f3a-1c2d-7e4f-8a1b-00003f9c2e7b", "value": {"ok": true}}}
  }
}`

func TestMetadataHasOnlyFieldsOfObjectMeta(t *testing.T) {
	t.Parallel()
	of := []string{
		"name", "generateName", "namespace", "selfLink", "uid", "resourceVersion", "generation", "creationTimestamp",
		"deletionTimestamp", "deletionGracePeriodSeconds", "labels", "annotations", "ownerReferences", "finalizers", "managedFields",
	}
	for f := range reflect.TypeFor[object.Meta]().Fields() {
		if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); !slices.Contains(of, name) {
			t.Errorf("metadata.%s is no field of ObjectMeta, so Kubernetes would refuse the object", name)
		}
	}
}

func TestObjectRoundTripsEveryEnvelopeField(t *testing.T) {
	t.Parallel()
	var o object.Object
	if err := value.Unmarshal([]byte(fullObject), &o); err != nil {
		t.Fatal(err)
	}
	if !o.Metadata.Observed() || o.Metadata.Generation != 3 || o.Metadata.DeletionTimestamp == nil {
		t.Errorf("metadata = %+v", o.Metadata)
	}
	out, err := jsonv2.Marshal(&o, jsonv2.Deterministic(true))
	if err != nil {
		t.Fatal(err)
	}
	want := jsontext.Value(fullObject)
	if err := want.Compact(); err != nil {
		t.Fatal(err)
	}
	if string(out) != string(want) {
		t.Errorf("round trip changed the object:\n got %s\nwant %s", out, want)
	}
}

func TestObjectOmitsUnsetFields(t *testing.T) {
	t.Parallel()
	o := object.Object{APIVersion: "up1x.dev/v1alpha1", Kind: "Secret", Metadata: object.Meta{Name: "tg-token"}}
	out, err := jsonv2.Marshal(&o)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"apiVersion":"up1x.dev/v1alpha1","kind":"Secret","metadata":{"name":"tg-token"}}`; string(out) != want {
		t.Errorf("Marshal = %s; want %s", out, want)
	}
}

func TestObjectRejectsUnknownMetadata(t *testing.T) {
	t.Parallel()
	for _, member := range []string{"creationTimestamp", "managedFields", "deletionRequested", "Name"} {
		in := `{"apiVersion":"up1x.dev/v1alpha1","kind":"Secret","metadata":{"name":"a","` + member + `":1}}`
		var o object.Object
		if err := value.Unmarshal([]byte(in), &o); err == nil {
			t.Errorf("metadata.%s accepted", member)
		}
	}
}

func TestKeyReadsEmptyNamespaceAsDefault(t *testing.T) {
	t.Parallel()
	a := object.Object{APIVersion: "up1x.dev/v1alpha1", Kind: "Secret", Metadata: object.Meta{Name: "a"}}
	b := a
	b.Metadata.Namespace = object.DefaultNamespace
	b.Metadata.UID = "019b2f3a-1c2d-7e4f-8a1b-00003f9c2e7a"
	if a.Key() != b.Key() {
		t.Errorf("keys differ: %+v and %+v", a.Key(), b.Key())
	}
}

func TestCheckName(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"toko-web", "a", "0", "a1-b2", strings.Repeat("a", 63)} {
		if err := object.CheckName(s); err != nil {
			t.Errorf("CheckName(%q): %v", s, err)
		}
	}
	for _, s := range []string{"Toko", "-a", "a-", "a_b", "a.b", strings.Repeat("a", 64), "", "é", "a b"} {
		if err := object.CheckName(s); err == nil {
			t.Errorf("CheckName(%q) accepted", s)
		}
	}
}

func TestCheckSubdomain(t *testing.T) {
	t.Parallel()
	ok := []string{"services.runtime.up1x.dev", "up1x.dev", "a", strings.Repeat(strings.Repeat("a", 63)+".", 3) + strings.Repeat("a", 61)}
	for _, s := range ok {
		if err := object.CheckSubdomain(s); err != nil {
			t.Errorf("CheckSubdomain(%q): %v", s, err)
		}
	}
	bad := []string{
		strings.Repeat("a", 64) + ".dev", strings.Repeat(strings.Repeat("a", 63)+".", 3) + strings.Repeat("a", 62),
		"a..b", ".a", "a.", "", "A.dev", "a_b.dev",
	}
	for _, s := range bad {
		if err := object.CheckSubdomain(s); err == nil {
			t.Errorf("CheckSubdomain(%q) accepted", s)
		}
	}
}

func TestParseAPIVersion(t *testing.T) {
	t.Parallel()
	tests := map[string][2]string{
		"up1x.dev/v1alpha1":   {"up1x.dev", "v1alpha1"},
		"runtime.up1x.dev/v1": {"runtime.up1x.dev", "v1"},
		"example.com/v2beta3": {"example.com", "v2beta3"},
		"example.com/v10":     {"example.com", "v10"},
	}
	for in, want := range tests {
		group, version, err := object.ParseAPIVersion(in)
		if err != nil || group != want[0] || version != want[1] {
			t.Errorf("ParseAPIVersion(%q) = %q, %q, %v; want %q, %q", in, group, version, err, want[0], want[1])
		}
	}
	for _, s := range []string{
		"v1", "/v1", "up1x.dev/", "up1x.dev/V1", "up1x.dev/v0", "up1x.dev/v1gamma1", "up1x.dev/v1alpha0",
		"up1x.dev/v01", "Up1x.dev/v1", "up1x.dev/v1/x", "", "up1x.dev/v1alpha",
	} {
		if g, v, err := object.ParseAPIVersion(s); err == nil {
			t.Errorf("ParseAPIVersion(%q) = %q, %q; want error", s, g, v)
		}
	}
}

func TestCheckKind(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"Service", "HttpApi", "A", "V1Thing"} {
		if err := object.CheckKind(s); err != nil {
			t.Errorf("CheckKind(%q): %v", s, err)
		}
	}
	for _, s := range []string{"service", "", "Http-Api", "Http_Api", "1Thing", "Thé"} {
		if err := object.CheckKind(s); err == nil {
			t.Errorf("CheckKind(%q) accepted", s)
		}
	}
}

func TestCheckNamespace(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"", "default"} {
		if err := object.CheckNamespace(s); err != nil {
			t.Errorf("CheckNamespace(%q): %v", s, err)
		}
	}
	for _, s := range []string{"prod", "Default", "kube-system"} {
		if err := object.CheckNamespace(s); err == nil {
			t.Errorf("CheckNamespace(%q) accepted", s)
		}
	}
}

func TestConditionAndResultDecode(t *testing.T) {
	t.Parallel()
	var c object.Condition
	in := `{"type":"Ready","status":"False","reason":"RefsNotReady","message":"waiting","lastTransitionTime":"2026-12-12T10:00:00Z"}`
	if err := value.Unmarshal([]byte(in), &c); err != nil {
		t.Fatal(err)
	}
	if c.Type != "Ready" || c.Status != object.ConditionFalse || c.Reason != "RefsNotReady" || c.LastTransitionTime.IsZero() {
		t.Errorf("Condition = %+v", c)
	}
	var r object.Result
	in = `{"value":{"n":9007199254740993},"at":"2026-12-12T10:00:00Z","run":"019b2f3a-1c2d-7e4f-8a1b-00003f9c2e7b"}`
	if err := value.Unmarshal([]byte(in), &r); err != nil {
		t.Fatal(err)
	}
	if r.Value["n"] != json.Number("9007199254740993") || r.Run == "" || r.At.IsZero() {
		t.Errorf("Result = %+v", r)
	}
}
