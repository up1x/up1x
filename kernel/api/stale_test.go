package api_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/store"
)

// setOutput writes the output size of the Machine named name, as its converge does when it
// succeeds, before what reads it is rendered again.
func (e *env) setOutput(name, size string) {
	e.t.Helper()
	ctx := context.WithoutCancel(e.t.Context())
	err := e.store.Tx(ctx, func(tx *store.Tx) error {
		m := machine(name)
		rec, err := tx.Get(ctx, m.Key())
		if err != nil {
			return err
		}
		rec.Object.Status = map[string]any{"outputs": map[string]any{"size": size}}
		_, err = tx.Update(ctx, rec, nil)
		return err
	})
	if err != nil {
		e.t.Error(err)
	}
}

func TestAnApplyIsValidatedAnewWhenAnOutputChangesMeanwhile(t *testing.T) {
	machines := func(size string) []object.Object {
		first, second := machine("m1"), machine("m2")
		first.Spec["test"] = map[string]any{"size": size}
		second.Spec["test"] = map[string]any{"of": "${refs['machine/m1'].status.outputs.size}"}
		return []object.Object{first, second}
	}
	entry := func(size string) string {
		return files()["up1x.yaml"] + "---\napiVersion: machines.example.com/v1\nkind: Machine\nmetadata: { name: m1 }\nspec: { size: 1, test: { size: " + size + " } }\n" +
			"---\napiVersion: machines.example.com/v1\nkind: Machine\nmetadata: { name: m2 }\nspec: { size: 1, test: { of: \"${refs['machine/m1'].status.outputs.size}\" } }\n"
	}
	for name, do := range map[string]func(e *env, size string) error{
		"of the workspace": func(e *env, size string) error {
			if err := os.WriteFile(filepath.Join(e.dir, "up1x.yaml"), []byte(entry(size)), 0o600); err != nil {
				return err
			}
			return e.connect("cli").call(api.MethodApplyWorkspace, api.ApplyWorkspaceParams{SaveOnly: true}, &apply.WorkspaceResult{})
		},
		"of objects": func(e *env, size string) error {
			return e.connect("cli").call(api.MethodApply, api.ApplyParams{Objects: machines(size), SaveOnly: true}, &apply.Result{})
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.applyWorkspace()
			if err := do(e, "small"); err != nil {
				t.Fatal(err)
			}
			e.setOutput("m1", "small")
			if err := do(e, "small"); err != nil {
				t.Fatal(err)
			}
			asked, changes := 0, 1
			validate := func(context.Context, string, plugin.ValidateParams) (plugin.ValidateResult, error) {
				if asked++; asked <= changes {
					e.setOutput("m1", fmt.Sprint(asked))
				}
				return plugin.ValidateResult{}, nil
			}
			e.server.Validate, e.server.Workspace.Validate = validate, validate
			if err := do(e, "large"); err != nil {
				t.Errorf("apply = %v, want what changed meanwhile validated too", err)
			}
			rec, err := e.store.Get(t.Context(), new(machine("m2")).Key())
			if err != nil {
				t.Fatal(err)
			}
			if got, _ := rec.Effective["test"].(map[string]any); got["of"] != "1" {
				t.Errorf("the spec of m2 is %v, want the output of now", rec.Effective)
			}
			// It gives up on one that never stays as it was.
			changes = asked + 1000
			if err := do(e, "huge"); reason(err) != apply.ReasonValidationStale || asked > 20 {
				t.Errorf("apply = %v after %d questions, want %s", err, asked, apply.ReasonValidationStale)
			}
		})
	}
}
