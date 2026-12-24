package apply_test

import (
	"maps"
	"testing"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/plugin"
)

// flows is the workspace of files with a kind Flow, whose plugin names the
// run of the Flow in next as its one call, or the action in does, by default a
// look, when it has none.
func flows(t *testing.T) *env {
	t.Helper()
	saved := files
	t.Cleanup(func() { files = saved })
	files = maps.Clone(files)
	files["pkgs/dev/up1x-package.yaml"] = "package: { name: dev, version: 1.0.0 }\n" +
		"plugin: { type: exec, entry: bin/plugin, protocol: \"1\", roles: { kinds: [Host, Command, Flow], actions: true }, permissions: [privileged] }\n" +
		"definitions: [\"defs/*.yaml\"]\n"
	files["pkgs/dev/defs/flow.yaml"] = `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: flows.dev.example.com }
spec:
  group: dev.example.com
  names: { kind: Flow, plural: flows, singular: flow }
  owner: { plugin: dev }
  versions:
    - name: v1
      served: true
      storage: true
      schema:
        spec: { type: object, properties: { next: { type: string }, text: { type: string }, does: { type: string } } }
        status: { type: object }
  actions:
    - { name: run, orchestrates: true, traits: { effect: none, reversibility: reversible, idempotent: true, dryRun: true, privilege: user } }
    - { name: look, traits: { effect: read, reversibility: reversible, idempotent: true, dryRun: true, privilege: user } }
    - { name: wipe }
`
	a := &asker{answer: func(p plugin.ValidateParams) (plugin.ValidateResult, error) {
		if p.Object.Kind != "Flow" {
			return plugin.ValidateResult{}, nil
		}
		call := plugin.StaticCall{APIVersion: p.Object.APIVersion, Kind: "Flow", Action: "look"}
		if does, _ := p.Object.Spec["does"].(string); does != "" {
			call.Action = does
		}
		if next, _ := p.Object.Spec["next"].(string); next != "" {
			call.Name, call.Action = next, "run"
		}
		return plugin.ValidateResult{Calls: []plugin.StaticCall{call}}, nil
	}}
	return validating(t, a)
}

func TestTheDigestOfADryRunFitsTheApplyOfAFlowThatAnotherCalls(t *testing.T) {
	e := flows(t)
	flow := func(name, spec string) object.Object { return e.object("Flow", name, spec) }
	e.apply("cli", upik, flow("c", `{"text": "one"}`))
	e.apply("cli", upik, flow("b", `{"next": "c"}`))

	req := apply.Request{FieldManager: "cli", Principal: upik, Objects: []object.Object{flow("c", `{"text": "two"}`)}}
	dry := req
	dry.DryRun = true
	res, err := e.try(dry)
	if err != nil || res.Digest == "" {
		t.Fatalf("dry run = %+v, %v, want a digest", res, err)
	}
	req.Expect = res.Digest
	if _, err := e.try(req); err != nil {
		t.Fatalf("the apply that the dry run showed is refused: %v", err)
	}
	// Now the object is as the apply leaves it.
	_, err = e.try(req)
	refused(t, err, apply.ReasonDiffChanged)
}

func TestAChangeOfTheLastOfThreeFlowsThatCallEachOtherApplies(t *testing.T) {
	for name, tt := range map[string]struct{ from, to string }{
		"to one as light":                   {`{"text": "one"}`, `{"text": "two"}`},
		"to a lighter one":                  {`{"does": "wipe"}`, `{"does": "look"}`},
		"to a heavier one":                  {`{"does": "look"}`, `{"does": "wipe"}`},
		"to one as heavy as when not known": {`{"does": "wipe"}`, `{"does": "wipe", "text": "two"}`},
	} {
		t.Run(name, func(t *testing.T) {
			e := flows(t)
			flow := func(name, spec string) object.Object { return e.object("Flow", name, spec) }
			e.apply("cli", upik, flow("c", tt.from))
			e.apply("cli", upik, flow("b", `{"next": "c"}`))
			e.apply("cli", upik, flow("a", `{"next": "b"}`))

			req := apply.Request{FieldManager: "cli", Principal: upik, Objects: []object.Object{flow("c", tt.to)}, DryRun: true}
			dry, err := e.try(req)
			if err != nil {
				t.Fatalf("dry run: %v", err)
			}
			req.DryRun, req.Expect = false, dry.Digest
			if _, err := e.try(req); err != nil {
				t.Fatalf("apply: %v", err)
			}
			e.apply("cli", upik, flow("c", tt.from))
		})
	}
}

func TestAnApplyWithoutExpectHasNoDigest(t *testing.T) {
	e := newEnv(t)
	if res := e.apply("cli", upik, e.object("Host", "web", `{}`)); res.Digest != "" {
		t.Errorf("digest = %s, want none", res.Digest)
	}
}
