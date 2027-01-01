package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const takesArgs = "{ properties: { args: { type: array, items: { type: string }, x-up1x-args: true } } }"

func TestTheArgumentsAfterTheDashesReachTheCommand(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\npolicies: [{ name: free, kind: Command, action: run, "+byAgents(t)+"allow: true }]\n"+
		"commands:\n"+
		"  show: { argv: [printf, '<%s>', own], inputs: "+takesArgs+" }\n"+
		"  script: { script: 'printf \"<%s>\" \"$@\"', inputs: "+takesArgs+" }\n"+
		"  read: { argv: [cat], runIn: caller, inputs: "+takesArgs+" }\n"+
		"  needs: { argv: [echo], inputs: { required: [args], properties: { args: { type: array, items: { type: string }, x-up1x-args: true } } } }\n"+
		"  plain: { argv: [echo, plain] }\n"+
		"workflows:\n"+
		"  steps: { steps: [{ name: show, target: command/show, action: run, with: { args: [a, 'b c', --x] } }] }\n"+
		"  takes: { inputs: "+takesArgs+", steps: [{ name: show, target: command/show, action: run, with: { args: '${inputs.args}' } }] }\n")
	w.must("apply", "--save-only")

	for _, tc := range []struct {
		target, want string
		args         []string
	}{
		{"show", "<own><a><b c><--x>", []string{"--", "a", "b c", "--x"}},
		{"show", "<own><; touch ran><$(touch ran)>", []string{"--", "; touch ran", "$(touch ran)"}},
		{"show", "<own>", []string{"--"}},
		{"show", "<own>", nil},
		{"show", "<own><a>", []string{"--with", "args=[a]"}},
		{"script", "<a><b c><--x>", []string{"--", "a", "b c", "--x"}},
		{"script", "<>", nil},
	} {
		if r := w.up1x(nil, append([]string{"run", tc.target}, tc.args...)...); r.code != 0 || r.stdout != tc.want {
			t.Errorf("up1x run %s %q = %d %q %q, want %q", tc.target, tc.args, r.code, r.stdout, r.stderr, tc.want)
		}
	}
	if _, err := os.Stat(filepath.Join(w.ws, "ran")); err == nil {
		t.Error("a shell read an argument")
	}

	shop := w.folder("shop")
	if err := os.WriteFile(filepath.Join(shop, "note.txt"), []byte("of the caller\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := w.from(shop, "-f", filepath.Join(w.ws, "up1x.yaml"), "run", "read", "--", "note.txt"); r.code != 0 || r.stdout != "of the caller\n" {
		t.Errorf("a file of the folder of the caller = %d %q %q", r.code, r.stdout, r.stderr)
	}

	w.must("run", "steps")
	w.must("run", "takes", "--", "a", "b c", "--x")
	if rs := w.runsOf("show", "run"); len(rs) < 2 {
		t.Errorf("the Runs of show = %v", rs)
	} else {
		for _, r := range rs[len(rs)-2:] {
			name, _ := r["metadata"].(map[string]any)["name"].(string)
			if got := w.must("logs", name).stdout; got != "<own><a><b c><--x>" {
				t.Errorf("the step of a Workflow printed %q", got)
			}
		}
	}
	if r := w.agent().call("up1x_run", `{"up1x_target":"command/show","inputs":{"args":["a","b c","--x"]}}`); r.Log != "<own><a><b c><--x>" {
		t.Errorf("up1x_run = %+v, want the arguments", r)
	}

	for _, tc := range []struct{ args, want string }{
		{"plain -- x", "takes no arguments after --; to allow them, add an input to spec.inputs, such as args: { type: array, items: { type: string }, x-up1x-args: true }"},
		{"needs", `run: up1x run needs -- <argument>...`},
		{"needs x", "to give an input, run: up1x run needs -- x"},
		{"show x", "to give an input, run: up1x run show -- x"},
	} {
		if r := w.up1x(nil, append([]string{"run"}, strings.Fields(tc.args)...)...); r.code != 2 || !strings.Contains(r.stderr, tc.want) {
			t.Errorf("up1x run %s = %d %q, want 2 with %q", tc.args, r.code, r.stderr, tc.want)
		}
	}
}

func TestOneGoTestRunsThroughACommand(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\ncommands:\n  test: { argv: [go, test, -v, ./...], inputs: "+takesArgs+" }\n")
	w.write("go.mod", "module shop\n\ngo 1.27\n")
	w.write("shop_test.go", "package shop\n\nimport \"testing\"\n\nfunc TestX(t *testing.T) { t.Log(\"X ran\") }\n\nfunc TestY(t *testing.T) { t.Log(\"Y ran\") }\n")
	w.must("apply", "--save-only")
	if r := w.up1x(nil, "run", "test", "--", "-run", "TestX"); r.code != 0 || !strings.Contains(r.stdout, "X ran") || strings.Contains(r.stdout, "Y ran") {
		t.Errorf("up1x run test -- -run TestX = %d %q %q, want that test alone", r.code, r.stdout, r.stderr)
	}
}

// secretInputs is a workspace whose Command login says whether it got the password
// hunter2-value, and prints it; the Workflow signs runs it with the value of the Secret db.
const secretInputs = `up1x: 1
project: { name: shop }
policies: [{ name: free, kind: Command, action: run, allow: true }]
commands:
  login:
    script: |
      [ "$UP1X_INPUT_PASSWORD" = "hunter2-""value" ] && echo right >> got
      echo "password $UP1X_INPUT_PASSWORD, login $UP1X_INPUT_LOGIN"
    secrets: { DB: { secret: db, key: value } }
    inputs:
      properties:
        password: { type: string, x-up1x-sensitive: true }
        login: { type: object, properties: { pin: { type: string, x-up1x-sensitive: true } } }
workflows:
  passes:
    inputs: { properties: { password: { type: string, x-up1x-sensitive: true } } }
    steps: [{ name: login, target: command/login, action: run, with: { password: "${inputs.password}" } }]
  outer:
    inputs: { properties: { password: { type: string, x-up1x-sensitive: true } } }
    steps: [{ name: passes, target: workflow/passes, action: run, with: { password: "${inputs.password}" } }]
  signs: { steps: [{ name: login, target: command/login, action: run, with: { password: { secret: db, key: value } } }] }
---
apiVersion: up1x.dev/v1alpha1
kind: Secret
metadata: { name: db }
spec: {}
---
apiVersion: up1x.dev/v1alpha1
kind: Secret
metadata: { name: other }
spec: {}
`

func TestASecretInputReachesTheCommandAndNothingElse(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", strings.Replace(secretInputs, "allow: true", byAgents(t)+"allow: true", 1))
	w.must("apply", "--save-only")
	for _, name := range []string{"db", "other"} {
		if r := w.up1xWithStdin(nil, "hunter2-value", "secret", "set", name); r.code != 0 {
			t.Fatalf("secret set = %d %q", r.code, r.stderr)
		}
	}
	w.write("in.yaml", "password: hunter2-value\nlogin: { pin: hunter2-value }\n")
	ran := 0
	wantRan := func(what, log, want string) {
		t.Helper()
		ran++
		if log != want || w.got() != strings.Repeat("right\n", ran) {
			t.Errorf("%s: the log is %q, and the Command noted %q; want %q and the password %d times", what, log, w.got(), want, ran)
		}
	}
	wantRan("--with", w.must("run", "login", "--with", "password=hunter2-value").stdout, "password ***, login \n")
	wantRan("--inputs", w.must("run", "login", "--inputs", "in.yaml").stdout, "password ***, login {\"pin\":\"***\"}\n")
	wantRan("a Secret of the Command", w.must("run", "login", "--with", "password={secret: db, key: value}").stdout, "password ***, login \n")
	a := w.agent()
	wantRan("MCP", a.call("up1x_run", `{"up1x_target":"command/login","inputs":{"password":"hunter2-value"}}`).Log, "password ***, login \n")
	w.must("run", "signs")
	rs := w.runsOf("login", "run")
	name, _ := rs[len(rs)-1]["metadata"].(map[string]any)["name"].(string)
	wantRan("a Workflow", w.must("logs", name).stdout, "password ***, login \n")

	// A Secret that the Command does not name is not given to it.
	for _, in := range []string{"password={secret: other, key: value}", "login={pin: {secret: other, key: value}}"} {
		if r := w.up1x(nil, "run", "login", "--with", in); r.code != 1 || !strings.Contains(r.stderr, "of Secret other, which the spec of command/login does not") {
			t.Errorf("up1x run login --with %s = %d %q, want it to fail and say why", in, r.code, r.stderr)
		}
	}
	// A Workflow passes on the secret input that it got, also through another.
	for _, name := range []string{"passes", "outer"} {
		w.must("run", name, "--with", "password=hunter2-value")
		rs := w.runsOf("login", "run")
		wantRan("the Workflow "+name, w.must("logs", runNameOf(rs[len(rs)-1])).stdout, "password ***, login \n")
	}
	if got := w.got(); got != strings.Repeat("right\n", ran) {
		t.Errorf("the Command ran with a Secret that it does not name: %q", got)
	}
	if out := w.must("get", "cmd/login", "--runs", "-o", "json").stdout + w.must("audit", "export").stdout; strings.Contains(out, "hunter2-value") {
		t.Errorf("the Runs or the audit log show the value: %s", out)
	}
	w.wantNotKept("hunter2-value")
}
