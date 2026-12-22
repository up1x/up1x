package apply_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/object"
)

// other is a Package with another kind called Command.
var other = map[string]string{
	"pkgs/other/up1x-package.yaml": "package: { name: other, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n",
	"pkgs/other/defs/command.yaml": "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: commands.other.example.com }\nspec:\n" +
		"  group: other.example.com\n  names: { kind: Command, plural: commands }\n  owner: { data: true }\n" +
		"  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object } } }]\n",
}

func TestExpandWritesPoliciesInFull(t *testing.T) {
	files := wsFiles("up1x: 1\nproject: { name: shop, description: a shop }\npackages: [./pkgs/dev]\ninclude: [\"more/*.yaml\"]\npolicies:\n" +
		"  - { name: ask, kind: [Host, Command], action: deploy, by: dev, approve: { from: owner, quorum: 2 } }\n  - { name: any, when: write, deny: no writes }\n" +
		"  - { file: ops/rules.yaml }\n  - { package: dev/no-remove }\n")
	files["pkgs/dev/up1x-package.yaml"] += "policies: [\"policies/*.yaml\"]\n"
	policy := func(name, labels string) string {
		return "apiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: " + name + labels + " }\n" +
			"spec: { match: { kinds: [dev.example.com/Host], actions: [remove] }, decision: deny, message: no }\n"
	}
	files["pkgs/dev/policies/p.yaml"] = policy("no-remove", "")
	files["ops/rules.yaml"] = policy("rule", ", labels: { team: ops }")
	files["more/p.yaml"] = policy("written", ", labels: { team: dev }")
	e := newWorkspace(t, files)
	if _, err := e.ws.Expand(t.Context(), ""); err == nil || !strings.Contains(err.Error(), "up1x trust") {
		t.Errorf("Expand before trust = %v, want an error naming up1x trust", err)
	}
	e.trust()
	objs, err := e.ws.Expand(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]object.Object{}
	for _, o := range objs {
		got[o.Kind+"/"+o.Metadata.Name] = o
	}
	if len(objs) != 5 || len(got) != 5 {
		t.Fatalf("Expand gives %+v, want the Project and four Policies", objs)
	}
	if diff := cmp.Diff(map[string]any{
		"description": "a shop", "packages": []any{"./pkgs/dev"}, "policies": []any{map[string]any{"package": "dev/no-remove"}},
	}, got["Project/shop"].Spec); diff != "" {
		t.Errorf("Project (-want +got):\n%s", diff)
	}
	ask := got["Policy/ask"].Spec
	if diff := cmp.Diff(map[string]any{
		"kinds": []any{"dev.example.com/Host", "dev.example.com/Command"}, "actions": []any{"deploy"}, "principals": []any{"group:dev"},
	}, ask["match"]); diff != "" || ask["decision"] != "require" {
		t.Errorf("Policy ask = %v, match (-want +got):\n%s", ask, diff)
	}
	if diff := cmp.Diff(map[string]any{"traits": map[string]any{"effect": []any{"write"}}}, got["Policy/any"].Spec["match"]); diff != "" {
		t.Errorf("match of Policy any (-want +got):\n%s", diff)
	}
	for name, team := range map[string]string{"rule": "ops", "written": "dev"} {
		if l := got["Policy/"+name].Metadata.Labels["team"]; l != team {
			t.Errorf("label team of Policy %s = %q, want %q", name, l, team)
		}
	}
}

func TestExpandRefusesAPolicyWhoseKindIsAmbiguous(t *testing.T) {
	const policies = "policies: [{ name: free, kind: Command, allow: true }]\n"
	e := newWorkspace(t, wsFiles(devEntry+policies))
	for name, content := range other {
		e.write(name, content)
	}
	e.trust()
	e.write("up1x.yaml", strings.Replace(devEntry, "[./pkgs/dev]", "[./pkgs/dev, ./pkgs/other]", 1)+policies)
	objs, err := e.ws.Expand(t.Context(), "")
	if err == nil || !strings.Contains(err.Error(), "dev.example.com/Command, other.example.com/Command") {
		t.Errorf("Expand = %+v, %v, want an error naming both kinds", objs, err)
	}
	e.write("up1x.yaml", strings.Replace(devEntry, "[./pkgs/dev]", "[./pkgs/dev, ./pkgs/other]", 1)+strings.Replace(policies, "Command", "other.example.com/Command", 1))
	if objs, err = e.ws.Expand(t.Context(), ""); err != nil || !slices.ContainsFunc(objs, func(o object.Object) bool { return o.Metadata.Name == "free" }) {
		t.Errorf("Expand = %+v, %v, want the Policy free", objs, err)
	}
}
