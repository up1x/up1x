package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/kinds"
)

func TestAnApprovalShowsWhatWillRun(t *testing.T) {
	t.Parallel()
	traits := kinds.Traits{Effect: kinds.EffectWrite, Reversibility: kinds.Irreversible, Privilege: kinds.PrivilegeUser}
	target := kinds.ObjectRef{Kind: "Command", Name: "reset", UID: "u-1"}
	const head = "run/…1a2b3c4d: run of Command/reset, asked by agent:budi\n"
	const tail = "  traits: write, irreversible, not idempotent, no dry run, user\n"
	for name, tt := range map[string]struct {
		plan, inputs map[string]any
		want         string
	}{
		"a script, whose lines pass for nothing else": {
			map[string]any{
				"target": map[string]any{"uid": "u-1"}, "action": "run", "refs": []any{map[string]any{"digest": "sha256:1"}}, "note": "no preview",
				"spec": map[string]any{
					"script": "rm -rf data\n\ttraits: read \x1b[2J\n", "interpreter": []any{"sh", "-e"}, "argv": []any{"sh", "-c", "a\nb"},
					"env": map[string]any{"A": "x\x1b[2J", "T": map[string]any{"secret": "token", "key": "value"}}, "empty": map[string]any{},
				},
			},
			map[string]any{"who": "all"},
			"  spec:\n    argv:\n      - \"sh\"\n      - \"-c\"\n      -\n        | a\n        | b\n    empty: {}\n    env:\n      A: \"x\\u001b[2J\"\n      T:\n        key: \"value\"\n        secret: \"token\"\n" +
				"    interpreter: [\"sh\",\"-e\"]\n    script:\n      | rm -rf data\n      |  traits: read \ufffd[2J\n  inputs:\n    who: \"all\"\n" + tail + "  note: no preview\n",
		},
		"the nodes of a tree that ask": {
			map[string]any{"spec": map[string]any{"size": true}, "nodes": []any{
				map[string]any{"name": ".", "target": "Site/a", "action": "apply", "policies": []any{""}},
				map[string]any{"name": "db", "target": "Db/a-db", "action": "apply", "traits": map[string]any{"effect": "read"}},
				map[string]any{
					"name": "web", "target": "App/a-web", "action": "apply", "policies": []any{"p"}, "spec": map[string]any{"host": map[string]any{expr.UnknownKey: []any{"db.status.outputs"}}},
					"traits": map[string]any{"effect": "write", "reversibility": "reversible", "idempotent": true, "dryRun": false, "privilege": "user"},
				},
			}},
			nil,
			"  spec:\n    size: true\n  apply of App/a-web:\n    spec:\n      host: known only once the Run is under way, from db.status.outputs\n    traits: write, reversible, idempotent, no dry run, user\n" + tail,
		},
		"the inputs of a call": {
			map[string]any{"nodes": []any{map[string]any{
				"name": "db", "target": "Host/a-db", "action": "exec", "policies": []any{""}, "spec": map[string]any{}, "inputsCut": true,
				"inputs": map[string]any{"args": []any{"rm", "-rf"}, "script": "a\nb", "to": map[string]any{expr.UnknownKey: []any{"calls.first"}}}, "traits": map[string]any{"effect": "read", "reversibility": "reversible", "privilege": "user"},
			}}},
			nil,
			"  exec of Host/a-db:\n    inputs:\n      args: [\"rm\",\"-rf\"]\n      script:\n        | a\n        | b\n      to: known only once the Run is under way, from calls.first\n" +
				"      part of them is left out here\n    traits: read, reversible, not idempotent, no dry run, user\n" + tail,
		},
		"the steps of an action": {
			map[string]any{"spec": map[string]any{}, "nodes": []any{
				map[string]any{"name": "size", "step": "size", "alongside": []any{"tell", "b"}, "retries": json.Number("2"), "target": "Host/a", "action": "exec", "inputs": map[string]any{"args": []any{"ls"}}, "traits": map[string]any{"effect": "read", "reversibility": "reversible", "privilege": "user"}},
				map[string]any{"name": "up/tell", "step": "tell", "when": "steps.size.outputs.value > 0 \x1b[2J", "target": "Host/a", "action": "exec", "spec": map[string]any{}, "policies": []any{"look"}, "traits": map[string]any{"effect": "read", "reversibility": "reversible", "privilege": "user"}},
				map[string]any{"name": "tidy", "step": "tidy", "finally": true, "target": "Host/a", "action": "exec", "policies": []any{""}, "traits": map[string]any{"effect": "read", "reversibility": "reversible", "privilege": "user"}},
			}},
			nil,
			"  step size: exec of Host/a:\n    may run at the same time as: [\"tell\",\"b\"]\n    when it fails, it runs again, 2 times at most\n    inputs:\n      args: [\"ls\"]\n    traits: read, reversible, not idempotent, no dry run, user\n" +
				"  step up/tell: exec of Host/a:\n    when: \"steps.size.outputs.value > 0 \\u001b[2J\"\n    traits: read, reversible, not idempotent, no dry run, user\n" +
				"  finally tidy: exec of Host/a:\n    traits: read, reversible, not idempotent, no dry run, user\n" + tail,
		},
		"the plan of a plugin": {
			map[string]any{"changes": []any{map[string]any{"op": "delete", "target": "table a"}}, "planRef": map[string]any{"digest": "sha256:1"}},
			nil,
			"  changes:\n    -\n      op: \"delete\"\n      target: \"table a\"\n" + tail,
		},
		"a spec that is shortened": {
			map[string]any{"spec": map[string]any{"argv": "a"}, "specCut": true, "nodes": []any{map[string]any{"name": "db", "target": "Db/a", "action": "apply", "policies": []any{""}, "spec": map[string]any{"s": "b"}, "specCut": true, "traits": map[string]any{"effect": "read", "reversibility": "reversible", "privilege": "user"}}}},
			nil,
			"  spec:\n    argv: \"a\"\n    part of it is left out here; up1x get command/reset --rendered shows all of it\n" +
				"  apply of Db/a:\n    spec:\n      s: \"b\"\n      part of it is left out here; up1x get db/a --rendered shows all of it, once it is there\n    traits: read, reversible, not idempotent, no dry run, user\n" + tail,
		},
		"a spec that is too large": {map[string]any{"spec": "up1x: the spec takes 9 bytes"}, nil, "  spec: \"up1x: the spec takes 9 bytes\"\n" + tail},
	} {
		var out bytes.Buffer
		r := runObject{Spec: kinds.RunSpec{Target: target, Action: "run", Principal: "agent:budi", Inputs: tt.inputs}, Status: kinds.RunStatus{Traits: traits}}
		printApproval(tableLine(&session{env: &Env{Stdout: &out}}), "019c0000-0000-7000-8000-00001a2b3c4d", r, tt.plan)
		if out.String() != head+tt.want {
			t.Errorf("%s:\n%s\nwant\n%s", name, out.String(), head+tt.want)
		}
		if strings.ContainsAny(out.String(), "\x1b") || strings.Contains(out.String(), "sha256") || strings.Contains(out.String(), "u-1") {
			t.Errorf("%s: %q holds an escape, a digest or a UID", name, out.String())
		}
	}
}
