package cli

import (
	"bytes"
	"encoding/json"
	"maps"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/schema"
)

// obj is a JSON object.
type obj = map[string]any

func TestAnApprovalShowsWhatWillRun(t *testing.T) {
	t.Parallel()
	heavy := kinds.Traits{Effect: kinds.EffectWrite, Reversibility: kinds.Irreversible, Privilege: kinds.PrivilegeUser}
	light := kinds.Traits{Effect: kinds.EffectWrite, Reversibility: kinds.Reversible, Privilege: kinds.PrivilegeUser}
	command := kinds.ObjectRef{Kind: "Command", Name: "reset", UID: "u-1"}
	deploy := kinds.ObjectRef{Kind: "Deploy", Name: "prod", UID: "u-1"}
	writes := obj{"effect": "write", "reversibility": "reversible", "idempotent": false, "dryRun": false, "privilege": "user", "runsPrograms": true}
	reads := obj{"effect": "read", "reversibility": "reversible", "idempotent": true, "privilege": "user", "runsPrograms": false}
	step := func(name string, more obj) obj {
		n := obj{"name": name, "step": name, "target": "Host/local", "action": "exec", "traits": writes}
		maps.Copy(n, more)
		return n
	}
	root := obj{"name": ".", "target": "Deploy/prod", "action": "ship", "traits": writes, "policies": []any{"ask-prod"}}
	later := obj{expr.UnknownKey: []any{"steps.size"}}
	known, err := schema.Compile(obj{"$schema": "https://json-schema.org/draft/2020-12/schema", "type": "object", "properties": obj{
		"argv":    obj{"type": "array", "items": obj{"type": "string"}, "x-up1x-args": true},
		"env":     obj{"type": "object", "additionalProperties": obj{"type": "string"}},
		"secrets": obj{"type": "object", "additionalProperties": obj{"type": "object", "x-up1x-ref": obj{"kind": "up1x.dev/Secret"}, "x-up1x-sensitive": true}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	// It describes the inputs of a program on a Host, and a Command.
	program := known.Root()
	for name, tt := range map[string]struct {
		target       kinds.ObjectRef
		action       string
		traits       kinds.Traits
		plan, inputs obj
		want         string
	}{
		"a script, whose lines pass for nothing else": {
			command, "run", heavy,
			obj{
				"target": obj{"uid": "u-1"}, "action": "run", "refs": []any{obj{"digest": "sha256:1"}}, "note": "no preview",
				"spec": obj{
					"script": "rm -rf data\n\truns as you \x1b[2J\n? odd needs your approval\n", "interpreter": []any{"sh", "-e"}, "argv": []any{"sh", "-c", "a\nb"},
					"secrets": obj{"T": obj{"secret": "token", "key": "value"}},
					"env":     obj{"A": "x\x1b[2J", "odd name: \"x\"": "y"}, "empty": obj{}, "none": nil, "list": []any{obj{"a": json.Number("1")}, "x\ny"},
				},
			},
			obj{"who": "all"},
			`? command/reset needs your approval             1a2b3c4d
  asked by   agent:budi
  inputs     who: "all"
  runs       as you; cannot be undone
  spec       argv: sh -c "$(printf '%s\n' \
                 'a' \
                 'b')"
             empty: {}
             env:
               A: "x\u001b[2J"
               "odd name: \"x\"": "y"
             interpreter: sh -e
             list:
               -
                 a: 1
               -
                 | x
                 | y
             none: null
             script:
               | rm -rf data
               |  runs as you ` + "\ufffd" + `[2J
               | ? odd needs your approval
             secrets:
               T: from secret/token, key value
  note       no preview
`,
		},
		"steps that are all alike, whose inputs have the spec": {
			deploy, "ship", light,
			obj{"spec": obj{"from": "app", "to": obj{"env": "prod"}, "key": obj{"secret": "server"}}, "why": []any{obj{"id": "approval.policy", "policy": "ask-prod"}}, "nodes": []any{
				root, step("test", obj{"inputs": obj{"argv": []any{"sh", "-c", "cd app && python3 -m unittest -q"}}}),
				step("pack", obj{"inputs": obj{"argv": []any{"tar", "-czf", "/prod/app-1.2.tgz", "app"}}}),
				step("send", obj{"inputs": obj{"argv": []any{"sh", "send.sh", later, "***", "prod"}, "secrets": obj{"TOKEN": obj{"secret": "server"}}, "workdir": "a b"}}),
			}},
			obj{"version": "1.2"},
			`? deploy/prod ship needs your approval          1a2b3c4d
  because    the Policy ask-prod asks first
  asked by   agent:budi
  inputs     version: "1.2"
  runs       on host/local, as you; can be undone
    test     sh -c 'cd app && python3 -m unittest -q'
    pack     tar -czf /prod/app-1.2.tgz app
    send     sh send.sh <known only once the Run is under way, from steps.size> '***' prod
             secrets:
               TOKEN: from secret/server
             workdir: "a b"
`,
		},
		"a part of a path, which is not that value": {
			deploy, "ship", light,
			obj{"spec": obj{"root": "/srv", "user": "app"}, "nodes": []any{
				root, step("pack", obj{"inputs": obj{"argv": []any{"tar", "-xf", "/srv/app-1.2.tgz", "--owner=app"}}}),
			}},
			nil,
			`? deploy/prod ship needs your approval          1a2b3c4d
  asked by   agent:budi
  runs       on host/local, as you; can be undone
    pack     tar -xf /srv/app-1.2.tgz --owner=app
  spec       root: "/srv"
             user: "app"
`,
		},
		"a host that is only an address": {
			kinds.ObjectRef{Kind: "Database", Name: "main"},
			"migrate", light,
			obj{"spec": obj{"host": "db.example.com", "argv": []any{"migrate"}}},
			nil,
			`? database/main migrate needs your approval     1a2b3c4d
  asked by   agent:budi
  runs       without sudo; can be undone
  spec       argv: migrate
             host: "db.example.com"
`,
		},
		"two variables that only look like a reference": {
			command, "run", heavy,
			obj{"spec": obj{"argv": []any{"env"}, "env": obj{"secret": "server", "key": "token"}}},
			nil,
			`? command/reset needs your approval             1a2b3c4d
  asked by   agent:budi
  runs       without sudo; cannot be undone
  spec       argv: env
             env:
               key: "token"
               secret: "server"
`,
		},
		"a spec of which the steps do not show all": {
			deploy, "ship", light,
			obj{"spec": obj{"from": "app", "keep": json.Number("3"), "size": "steps.size"}, "nodes": []any{
				root, step("pack", obj{"inputs": obj{"argv": []any{"tar", "app", "3", later}}}),
			}},
			nil,
			`? deploy/prod ship needs your approval          1a2b3c4d
  asked by   agent:budi
  runs       on host/local, as you; can be undone
    pack     tar app 3 <known only once the Run is under way, from steps.size>
  spec       from: "app"
             keep: 3
             size: "steps.size"
`,
		},
		"a step as root between others, and what else a step has": {
			deploy, "ship",
			kinds.Traits{Effect: kinds.EffectWrite, Reversibility: kinds.Irreversible, Privilege: kinds.PrivilegeRoot},
			obj{"nodes": []any{
				root,
				step("size", obj{"alongside": []any{"tell", "b"}, "retries": json.Number("2"), "inputs": obj{"argv": []any{"ls"}}}),
				step("up/tell", obj{"action": "exec-root", "when": "steps.size.outputs.value > 0 \x1b[2J", "inputs": obj{"argv": []any{"id"}}, "inputsCut": true, "traits": obj{"effect": "write", "reversibility": "irreversible", "privilege": "root"}}),
				step("far", obj{"target": "Host/web", "inputs": obj{"argv": []any{"id"}}}),
				step("facts", obj{"action": "probe", "traits": reads}),
				step("tidy", obj{"finally": true, "target": "Command/tidy", "action": "run", "policies": []any{""}, "spec": obj{"argv": []any{"rm", "a b"}, "host": "host/local"}}),
			}},
			nil,
			`? deploy/prod ship needs your approval          1a2b3c4d
  asked by   agent:budi
  runs       as root; cannot be undone
    size     ls
             may run at the same time as: ["tell","b"]
             when it fails, it runs again, 2 times at most
             on host/local, as you; can be undone
    up/tell  id
             when: "steps.size.outputs.value > 0 \u001b[2J"
             part of them is left out here; they come from the inputs of the Run, which up1x get run/1a2b3c4d -o yaml shows, and from the spec, which up1x get deploy/prod --rendered does
             on host/local with exec-root, as root; cannot be undone
    far      id
             on host/web, as its user; can be undone
    facts    host/local probe
             as you; can be undone; only reads; safe to repeat
    tidy     command/tidy run
             at the end, also when a step fails
             spec:
               argv: rm 'a b'
               host: "host/local"
             as you; can be undone
`,
		},
		"steps that are alike while the Run is not": {
			deploy, "ship", heavy,
			obj{"nodes": []any{root, step("one", obj{"inputs": obj{"argv": []any{"id"}}})}},
			nil,
			`? deploy/prod ship needs your approval          1a2b3c4d
  asked by   agent:budi
  runs       as you; cannot be undone
    one      id
             on host/local, as you; can be undone
`,
		},
		"the children of a Composition, also those that nothing asks about": {
			deploy, "delete", light,
			obj{"spec": obj{"size": true}, "nodes": []any{
				root,
				obj{"name": "db", "target": "Db/a-db", "action": "remove", "traits": writes},
				obj{"name": "web", "target": "App/a-web", "action": "remove", "policies": []any{"p"}, "spec": obj{"host": obj{expr.UnknownKey: []any{"db.status.outputs"}}, "s": "b"}, "specCut": true, "traits": writes},
			}},
			nil,
			`? deploy/prod delete needs your approval        1a2b3c4d
  asked by   agent:budi
  runs       without sudo; can be undone; runs a program
    db       db/a-db remove
    web      app/a-web remove
             spec:
               host: known only once the Run is under way, from db.status.outputs
               s: "b"
               part of it is left out here; up1x get app/a-web --rendered shows all of it, once it is there
  spec       size: true
`,
		},
		"the spec of a Workflow": {
			kinds.ObjectRef{Kind: "Workflow", Name: "release"},
			"run", heavy,
			obj{"spec": obj{"steps": []any{obj{"name": "tell", "target": "host/local", "action": "exec", "with": obj{"argv": []any{"echo", "${inputs.a}"}}}}}},
			nil,
			`? workflow/release needs your approval          1a2b3c4d
  asked by   agent:budi
  runs       without sudo; cannot be undone; runs a program
  spec       steps:
               -
                 action: "exec"
                 name: "tell"
                 target: "host/local"
                 with:
                   argv: ["echo","${inputs.a}"]
`,
		},
		"the plan of a plugin, and what is not known here": {
			command, "run",
			kinds.Traits{Effect: "odd", Reversibility: kinds.Compensable, Privilege: "guest"},
			obj{
				"changes": []any{obj{"op": "delete", "target": "table a"}}, "planRef": obj{"digest": "sha256:1"}, "note": obj{"a": "b"}, "later": "new\n? fake",
				"why":   []any{obj{"id": "approval.later", "by": "x\ny"}},
				"nodes": []any{"odd", obj{"name": ".", "more": json.Number("1")}, step("a", obj{"target": "Db/a", "action": "up", "inputs": []any{"x"}, "cost": "9", "traits": obj{"effect": "write", "danger": "high"}})},
			},
			nil,
			`? command/reset needs your approval             1a2b3c4d
  because    {"by":"x\ny","id":"approval.later"}
  asked by   agent:budi
  runs       as guest; can only be compensated; odd
             "odd"
    .        more: 1
    a        db/a up
             inputs: ["x"]
             cost: "9"
             traits:
               danger: "high"
               effect: "write"
  changes:
    -
      op: "delete"
      target: "table a"
  later:
    | new
    | ? fake
  note:
    a: "b"
`,
		},
		"a spec that is shortened": {
			command, "run", heavy,
			obj{"spec": obj{"argv": "a"}, "specCut": true},
			nil,
			`? command/reset needs your approval             1a2b3c4d
  asked by   agent:budi
  runs       without sudo; cannot be undone
  spec       argv: "a"
             part of it is left out here; up1x get command/reset --rendered shows all of it
`,
		},
		"a spec that is too large": {
			command, "run", heavy,
			obj{"spec": "up1x: the spec takes 9 bytes"},
			nil,
			`? command/reset needs your approval             1a2b3c4d
  asked by   agent:budi
  runs       without sudo; cannot be undone; runs a program
  spec       "up1x: the spec takes 9 bytes"
`,
		},
	} {
		for _, locale := range []string{"", "C"} {
			var out bytes.Buffer
			r := runObject{Spec: kinds.RunSpec{Target: tt.target, Action: tt.action, Principal: "agent:budi", Inputs: tt.inputs}, Status: kinds.RunStatus{Traits: tt.traits}}
			s := &session{env: &Env{Stdout: &out, Environ: []string{"LC_ALL=" + locale}}}
			s.printApproval("019c0000-0000-7000-8000-00001a2b3c4d", r, tt.plan, func(ref api.Ref, action string) shape {
				switch {
				case ref.Kind == "Host" && strings.HasPrefix(action, "exec"):
					return shape{inputs: program}
				case ref.Kind == "Command":
					return shape{spec: program}
				}
				return shape{}
			})
			want := tt.want
			if locale == "C" {
				want = strings.ReplaceAll(strings.Replace(want, "? ", "waits ", 1), "\ufffd", "?")
			}
			if out.String() != want {
				t.Errorf("%s, in the locale %q:\n%s\nwant\n%s", name, locale, out.String(), want)
			}
			if strings.ContainsAny(out.String(), "\x1b") || strings.Contains(out.String(), "sha256") || strings.Contains(out.String(), "u-1") {
				t.Errorf("%s: %q holds an escape, a digest or a UID", name, out.String())
			}
		}
	}
}

func TestAnApprovalNamesTheUserThatAKernelOfRootRunsProgramsAs(t *testing.T) {
	t.Parallel()
	s := &session{runAs: "nobody"}
	// Of the kernel of a server the user is not known here, whoever runs the command.
	served := &session{runAs: "nobody", server: true}
	user, root := kinds.Traits{Privilege: kinds.PrivilegeUser}, kinds.Traits{Privilege: kinds.PrivilegeRoot}
	for want, got := range map[string]string{
		"as nobody; ": s.traitWords(user, localHost, false), "as the user of the server; ": served.traitWords(user, localHost, false), "as root; ": s.traitWords(root, localHost, false), "as the user of host/web; ": s.traitWords(user, "host/web", false),
	} {
		if !strings.HasPrefix(got, want) {
			t.Errorf("a program runs %q, want %q", got, want)
		}
	}
}
