package apply_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/spec"
)

// boxFiles are a workspace with the data kind Box, whose Definition says with password what
// its passwords are.
func boxFiles(password string) map[string]string {
	return map[string]string{
		"up1x.yaml":                  "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/box]\n",
		"pkgs/box/up1x-package.yaml": "package: { name: box, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n",
		"pkgs/box/defs/box.yaml": "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: boxes.box.example.com }\nspec:\n" +
			"  group: box.example.com\n  names: { kind: Box, plural: boxes, singular: box }\n  shorthand: boxes\n  owner: { data: true }\n" +
			"  versions:\n    - name: v1\n      served: true\n      storage: true\n      schema:\n        spec:\n          type: object\n          properties:\n" +
			"            size: { type: integer }\n            password: " + password + "\n" +
			"            login: { type: object, properties: { name: { type: string }, password: " + password + " } }\n" +
			"            users: { type: array, items: { type: object, properties: { name: { type: string }, password: " + password + " } } }\n",
	}
}

// Of a password that is not marked anything fits, and of one that is a reference to a Secret.
const (
	openPassword = "{}"
	keptPassword = "{ type: object, x-up1x-ref: { kind: up1x.dev/Secret }, x-up1x-sensitive: true }"
)

// redefine makes e use the kinds of files from here on.
func (e *env) redefine(files map[string]string) {
	e.t.Helper()
	e.cat = kerneltest.Install(e.t, files).Catalog
	e.applier.Catalog = e.cat
}

func newBoxEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	e.redefine(boxFiles(openPassword))
	return e
}

func TestADiffTellsWhatAValueWas(t *testing.T) {
	t.Parallel()
	e := newBoxEnv(t)
	e.apply("cli", upik, e.object("Box", "a", `{"size": 1, "login": {"name": "x", "password": "old"}, "users": [{"name": "u"}]}`))
	res := e.apply("cli", upik, e.object("Box", "a", `{"size": 2, "login": {"name": "x"}, "users": [], "password": "new"}`))
	want := []apply.PatchOp{
		{Op: "remove", Path: "/login/password", Was: "old"},
		{Op: "add", Path: "/password", Value: "new"},
		{Op: "replace", Path: "/size", Value: json.Number("2"), Was: json.Number("1")},
		{Op: "replace", Path: "/users", Value: []any{}, Was: []any{map[string]any{"name": "u"}}},
	}
	if diff := cmp.Diff(want, res.Changes[0].Diff); diff != "" {
		t.Errorf("diff (-want +got):\n%s", diff)
	}
	matchesSchema(t, spec.DiffSchema(), res)
}

// The values were written before the Definition marked their fields, so each is in the store as
// it is.
func TestADiffNeverTellsWhatAFieldWasThatIsSensitiveNow(t *testing.T) {
	t.Parallel()
	const ref = `{"secret": "s", "key": "value"}`
	overlay := func(patch string) object.Object {
		return object.Object{
			APIVersion: kinds.APIVersion, Kind: kinds.Overlay, Metadata: object.Meta{Name: "patch"},
			Spec: kerneltest.Map(t, `{"target": {"kind": "Box", "name": "a"}, "patch": {"spec": `+patch+`}}`),
		}
	}
	project := func(boxes string) object.Object {
		return object.Object{APIVersion: kinds.APIVersion, Kind: kinds.Project, Metadata: object.Meta{Name: "shop"}, Spec: kerneltest.Map(t, `{"boxes": {"b": `+boxes+`}}`)}
	}
	for name, tt := range map[string]struct {
		was, is string
		object  func(spec string) object.Object
		want    []apply.PatchOp // without the values, which are in the spec that is sent
	}{
		"one that is replaced": {
			was: `{"password": "hunter2", "size": 1}`, is: `{"password": ` + ref + `, "size": 2}`,
			want: []apply.PatchOp{{Op: "replace", Path: "/password"}, {Op: "replace", Path: "/size", Was: json.Number("1")}},
		},
		"one that is removed": {was: `{"password": "hunter2"}`, is: `{}`, want: []apply.PatchOp{{Op: "remove", Path: "/password"}}},
		"one in an object":    {was: `{"login": {"name": "x", "password": "hunter2"}}`, is: `{"login": {"name": "x"}}`, want: []apply.PatchOp{{Op: "remove", Path: "/login/password"}}},
		"one in an object that is removed": {
			was: `{"login": {"name": "x", "password": "hunter2"}}`, is: `{}`,
			want: []apply.PatchOp{{Op: "remove", Path: "/login", Was: map[string]any{"name": "x", "password": "***"}}},
		},
		"one in an array": {
			was: `{"users": [{"name": "x", "password": "hunter2"}]}`, is: `{"users": [{"name": "x", "password": ` + ref + `}]}`,
			want: []apply.PatchOp{{Op: "replace", Path: "/users", Was: []any{map[string]any{"name": "x", "password": "***"}}}},
		},
		"an object that held it": {
			was: `{"password": {"user": "x", "pass": "hunter2"}}`, is: `{"password": ` + ref + `}`,
			want: []apply.PatchOp{{Op: "add", Path: "/password/key"}, {Op: "remove", Path: "/password/pass"}, {Op: "add", Path: "/password/secret"}, {Op: "remove", Path: "/password/user"}},
		},
		"one that an Overlay writes": {
			object: overlay, was: `{"password": "hunter2", "size": 1}`, is: `{"password": ` + ref + `, "size": 2}`,
			want: []apply.PatchOp{{Op: "replace", Path: "/patch/spec/password"}, {Op: "replace", Path: "/patch/spec/size", Was: json.Number("1")}},
		},
		"one in the short form of a Project": {
			object: project, was: `{"password": "hunter2"}`, is: `{"password": ` + ref + `}`, want: []apply.PatchOp{{Op: "replace", Path: "/boxes/b/password"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newBoxEnv(t)
			obj := tt.object
			if obj == nil {
				obj = func(spec string) object.Object { return e.object("Box", "a", spec) }
			}
			e.apply(root, upik, obj(tt.was))
			e.redefine(boxFiles(keptPassword))
			req := apply.Request{FieldManager: root, Principal: upik, Objects: []object.Object{obj(tt.is)}, DryRun: true}
			dry, err := e.try(req)
			if err != nil {
				t.Fatal(err)
			}
			req.DryRun, req.Expect = false, dry.Digest
			res, err := e.try(req)
			if err != nil {
				t.Fatalf("the apply that the dry run showed: %v", err)
			}
			for what, r := range map[string]*apply.Result{"dry run": dry, "apply": res} {
				if text, err := json.Marshal(r); err != nil || strings.Contains(string(text), "hunter2") {
					t.Errorf("the %s tells %s, %v, want it without what the password was", what, text, err)
				}
				got := r.Changes[0].Diff
				for i := range got {
					got[i].Value = nil
				}
				if diff := cmp.Diff(tt.want, got); diff != "" {
					t.Errorf("diff of the %s (-want +got):\n%s", what, diff)
				}
			}
		})
	}
}

// keyFiles are boxFiles with a Box that is a whole reference to a Secret, which root may mark.
func keyFiles(root string) map[string]string {
	files := boxFiles(openPassword)
	const defs = "pkgs/box/defs/box.yaml"
	before, _, _ := strings.Cut(files[defs], "          type: object\n")
	files[defs] = before + "          type: object\n" + root + "          properties: { secret: { type: string }, key: { type: string } }\n"
	return files
}

func TestADiffNeverTellsWhatASpecWasThatIsSensitiveAsAWholeNow(t *testing.T) {
	t.Parallel()
	for name, overlay := range map[string]bool{"the object": false, "an Overlay of it": true} {
		e := newEnv(t)
		e.redefine(keyFiles(""))
		obj := func(key string) object.Object {
			spec := `{"secret": "` + key + `", "key": "value"}`
			if !overlay {
				return e.object("Box", "a", spec)
			}
			return object.Object{
				APIVersion: kinds.APIVersion, Kind: kinds.Overlay, Metadata: object.Meta{Name: "patch"},
				Spec: kerneltest.Map(t, `{"target": {"kind": "Box", "name": "a"}, "patch": {"spec": `+spec+`}}`),
			}
		}
		e.apply(root, upik, obj("hunter2"))
		e.redefine(keyFiles("          x-up1x-ref: { kind: up1x.dev/Secret }\n          x-up1x-sensitive: true\n"))
		res := e.apply(root, upik, obj("s"))
		if d := res.Changes[0].Diff; len(d) != 1 || d[0].Was != nil {
			t.Errorf("the diff of %s is %v, want it without what the key was", name, d)
		}
	}
}

func TestAReferenceThatWasSensitiveIsToldAsTheReferenceThatItIs(t *testing.T) {
	t.Parallel()
	e := newBoxEnv(t)
	e.redefine(boxFiles(keptPassword))
	e.apply("cli", upik, e.object("Box", "a", `{"password": {"secret": "s", "key": "value"}}`))
	e.redefine(boxFiles(openPassword))
	res := e.apply("cli", upik, e.object("Box", "a", `{"password": "plain"}`))
	want := []apply.PatchOp{{Op: "replace", Path: "/password", Value: "plain", Was: map[string]any{"secret": "s", "key": "value"}}}
	if diff := cmp.Diff(want, res.Changes[0].Diff); diff != "" {
		t.Errorf("diff (-want +got):\n%s", diff)
	}
}

func TestADiffTellsWhatAValueWasOnlyToWhoMayGetTheObject(t *testing.T) {
	t.Parallel()
	rule := func(verbs, when string) string {
		return `{"verbs": [` + verbs + `], "kinds": ["dev.example.com/Host"]` + when + `}`
	}
	getWhere := func(address string) string {
		return rule(`"apply"`, "") + "," + rule(`"get"`, `, "when": "object.spec.?address.orValue('') == '`+address+`'"`)
	}
	for rules, want := range map[string]string{
		rule(`"apply"`, ""): "<nil>", rule(`"apply", "get"`, ""): "10.0.0.7",
		// It may get the object as it was, or only as it makes it.
		getWhere("10.0.0.7"): "10.0.0.7", getWhere("10.0.0.8"): "<nil>",
	} {
		e := newRightsEnv(t, rules)
		host := func(address string) object.Object { return e.object("Host", "far", `{"address": "`+address+`"}`) }
		if _, err := e.try(apply.Request{FieldManager: "cli", Principal: principal.User("siti"), Objects: []object.Object{host("10.0.0.7")}}); err != nil {
			t.Fatal(err)
		}
		req := apply.Request{FieldManager: "cli", Principal: budi, Objects: []object.Object{host("10.0.0.8")}, DryRun: true}
		dry, err := e.try(req)
		if err != nil {
			t.Fatal(err)
		}
		if d := dry.Changes[0].Diff; len(d) != 1 || d[0].Value != "10.0.0.8" || fmt.Sprint(d[0].Was) != want {
			t.Errorf("with %s the diff is %v, want what the address was: %s", rules, d, want)
		}
		req.DryRun, req.Expect = false, dry.Digest
		if _, err := e.try(req); err != nil {
			t.Errorf("with %s the apply that the dry run showed = %v", rules, err)
		}
	}
}

func TestAnApplyIsRefusedOnceWhatItReplacesIsNotWhatTheDryRunTold(t *testing.T) {
	t.Parallel()
	e := newBoxEnv(t)
	box := func(size string) object.Object { return e.object("Box", "a", `{"size": `+size+`}`) }
	e.apply("cli", upik, box("1"))
	req := apply.Request{FieldManager: "cli", Principal: upik, Objects: []object.Object{box("3")}, DryRun: true}
	dry, err := e.try(req)
	if err != nil {
		t.Fatal(err)
	}
	e.apply("cli", upik, box("2"))
	req.DryRun, req.Expect = false, dry.Digest
	_, err = e.try(req)
	refused(t, err, apply.ReasonDiffChanged)
}
