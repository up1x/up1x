package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	keptPassword  = "hunter2-kept-in-a-secret"
	typedPassword = "hunter2-typed-by-a-person"
)

// newDumps is a workspace of the kind Dump, whose programs get a password as a variable, print
// it in every way that they can, and add it to the file got.
func newDumps(t *testing.T) *world {
	t.Helper()
	steps := func(from string) string {
		const exec = "target: host/local, action: exec, with: { secrets: { PGPASSWORD: \"${FROM}\" }, argv: "
		return strings.ReplaceAll(`
      steps:
        - { name: print, `+exec+`[sh, -c, 'echo "out $PGPASSWORD"; echo "err $PGPASSWORD" >&2; echo "$PGPASSWORD" >>got'] } }
        - { name: text, `+exec+`[sh, -c, 'echo "$PGPASSWORD"'], output: string } }
        - { name: json, `+exec+`[sh, -c, 'echo "{\"was\": \"$PGPASSWORD\"}"'], output: object } }
        - { name: again, target: host/local, action: exec, with: { argv: [echo, "${steps.text.outputs.value}", "${steps.json.outputs.value.was}"] } }
        - { name: login, target: command/login, action: run, with: { password: "${FROM}" } }
      finally:
        - { name: clean, `+exec+`[sh, -c, 'echo "$PGPASSWORD" >>got; echo "gone $PGPASSWORD"'] } }
      outputs: { text: "${steps.text.outputs.value}" }
`, "FROM", from)
	}
	w := newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/dump]\n"+
		"policies: [{ name: free, kind: [Dump, Wrap, Host, Command], action: [kept, typed, through, exec, run], allow: true }]\n"+
		"dumps: { site: { password: { secret: db, key: value } } }\nwraps: { site: {} }\n"+
		"commands:\n  login:\n    argv: [sh, -c, 'echo \"$UP1X_INPUT_PASSWORD\" >>got; echo \"login $UP1X_INPUT_PASSWORD\"']\n"+
		"    inputs: { properties: { password: { type: string, x-up1x-sensitive: true } } }\n"+
		"---\napiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: db }\nspec: {}\n")
	w.write("pkgs/dump/up1x-package.yaml", `package: { name: dump, version: 1.0.0 }
---
apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: dumps.dump.example.com }
spec:
  group: dump.example.com
  names: { kind: Dump, plural: dumps, singular: dump }
  shorthand: dumps
  owner: { compose: true }
  versions:
    - name: v1
      schema:
        spec: { type: object, properties: { password: { type: object, x-up1x-ref: { kind: up1x.dev/Secret } } } }
  actions:
    - name: kept`+steps("self.spec.password")+`
    - name: typed
      inputs: { type: object, required: [password], properties: { password: { type: string, x-up1x-sensitive: true } } }`+steps("inputs.password")+`
    - name: shown
      steps: [{ name: show, target: host/local, action: exec, with: { argv: [touch, ran], stdin: "${self.spec.password}" } }]
---
apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: wraps.dump.example.com }
spec:
  group: dump.example.com
  names: { kind: Wrap, plural: wraps, singular: wrap }
  shorthand: wraps
  owner: { compose: true }
  versions: [{ name: v1, schema: { spec: { type: object } } }]
  actions:
    - name: through
      inputs: { type: object, required: [password], properties: { password: { type: string, x-up1x-sensitive: true } } }
      steps: [{ name: inner, target: dump/site, action: typed, with: { password: "${inputs.password}" } }]
`)
	w.must("apply")
	if r := w.up1xWithStdin(nil, keptPassword, "secret", "set", "db"); r.code != 0 {
		t.Fatalf("secret set = %d %q", r.code, r.stderr)
	}
	return w
}

func TestStepsPassAPasswordToProgramsAndNothingShowsIt(t *testing.T) {
	t.Parallel()
	w := newDumps(t)
	for _, tt := range []struct {
		password string
		args     []string
	}{
		{keptPassword, []string{"dump/site", "kept"}},
		{typedPassword, []string{"dump/site", "typed", "--with", "password=" + typedPassword}},
		{typedPassword, []string{"wrap/site", "through", "--with", "password=" + typedPassword}},
	} {
		r := w.must(append([]string{"run"}, tt.args...)...)
		if got, _ := os.ReadFile(filepath.Join(w.ws, "got")); string(got) != strings.Repeat(tt.password+"\n", 3) {
			t.Errorf("run %s: the programs got %q, want the password each time", tt.args[1], got)
		}
		if err := os.Remove(filepath.Join(w.ws, "got")); err != nil {
			t.Fatal(err)
		}
		if tt.args[1] != "through" && r.stdout != "  text: \"***\"\n" && r.stdout != "  text: ***\n" {
			t.Errorf("run %s gave %q, want the password masked", tt.args[1], r.stdout)
		}
		logs := w.must("logs", w.runName(r.stderr))
		for _, line := range []string{"out ***\n", "*** ***\n", "login ***\n", "gone ***\n"} {
			if !strings.Contains(logs.stdout, line) {
				t.Errorf("logs of %s = %q, want %q", tt.args[1], logs.stdout, line)
			}
		}
		if !strings.Contains(logs.stderr, "err ***\n") {
			t.Errorf("logs of %s on standard error = %q, want the password masked", tt.args[1], logs.stderr)
		}
		w.wantNoPassword(r.stdout, r.stderr, logs.stdout, logs.stderr)
	}
	// An approval shows the reference.
	run := w.awaited(w.up1x([]string{"UP1X_AGENT=1"}, "run", "wrap/site", "through", "--with", "password="+typedPassword))
	w.wantNoPassword(w.must("get", "run/"+run, "-o", "json").stdout)

	r := w.up1x(nil, "run", "dump/site", "shown")
	if _, err := os.Stat(filepath.Join(w.ws, "ran")); r.code != 1 || !strings.Contains(r.stderr, "step show: with: /stdin holds a reference to a Secret") || err == nil {
		t.Errorf("run shown = %d %q, want it refused before the program ran", r.code, r.stderr)
	}
}

// wantNoPassword checks that neither texts, nor what up1x tells of all Runs, nor any file of
// the workspace and of the home of up1x holds a password.
func (w *world) wantNoPassword(texts ...string) {
	w.t.Helper()
	all := map[string]string{
		"what up1x prints": strings.Join(texts, "\n"),
		"get runs":         w.must("get", "runs", "-o", "json").stdout, "audit export": w.must("audit", "export").stdout,
	}
	stored := false
	for _, name := range w.everyFile() {
		stored = stored || filepath.Base(name) == "store.db"
		if st, err := os.Stat(name); err != nil || !st.Mode().IsRegular() {
			continue
		}
		data, err := os.ReadFile(name)
		if err != nil {
			w.t.Fatal(err)
		}
		all[name] = string(data)
	}
	if !stored {
		w.t.Error("the store is not among the files")
	}
	for where, text := range all {
		for _, password := range []string{keptPassword, typedPassword} {
			if strings.Contains(text, password) {
				w.t.Errorf("%s holds the password %s", where, password)
			}
		}
	}
}

const shipsPackage = `package: { name: ships, version: 1.0.0 }
---
kind: Definition
metadata: { name: fleets.ships.example.com }
spec:
  names: { kind: Fleet, plural: fleets, singular: fleet }
  shorthand: fleets
  schema: { type: object }
  actions: [{ name: push, steps: [{ name: inner, target: ship/site, action: push }] }]
---
kind: Definition
metadata: { name: logins.ships.example.com }
spec:
  names: { kind: Login, plural: logins, singular: login }
  shorthand: logins
  schema: { type: object, properties: { password: { type: object, x-up1x-ref: { kind: up1x.dev/Secret } } } }
  actions:
    - name: login
      steps: [{ target: host/local, action: exec, with: { argv: [echo, hello] } }]
      outputs: { token: "${self.spec.password}" }
---
kind: Definition
metadata: { name: ships.ships.example.com }
spec:
  names: { kind: Ship, plural: ships, singular: ship }
  shorthand: ships
  schema: { type: object }
  actions:
    - name: push
      steps:
        - { name: login, target: login/site, action: login }
        - { name: push, target: host/local, action: exec, with: { secrets: { TOKEN: "${steps.login.outputs.token}" }, argv: [sh, -c, 'echo "$TOKEN" >>got; echo "push $TOKEN"'] } }
      finally:
        - { name: logout, target: host/local, action: exec, with: { secrets: { TOKEN: "${steps.login.outputs.token}" }, argv: [sh, -c, 'echo "$TOKEN" >>got; echo "logout $TOKEN"'] } }
    - name: forge
      steps:
        - { name: says, target: host/local, action: exec, with: { argv: [echo, '{"secret": "db", "key": "value"}'], output: object } }
        - { name: push, target: host/local, action: exec, with: { secrets: { TOKEN: "${steps.says.outputs.value}" }, argv: [touch, ran] } }
    - name: shown
      steps:
        - { name: login, target: login/site, action: login }
        - { name: push, target: host/local, action: exec, with: { argv: [touch, ran], stdin: "${steps.login.outputs.token}" } }
`

func TestAProgramGetsTheSecretThatTheStepBeforeItGave(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("pkgs/ships/up1x-package.yaml", shipsPackage)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/ships]\n"+
		"policies: [{ name: free, kind: [Ship, Fleet, Login, Host], action: [push, forge, shown, login, exec], allow: true }]\n"+
		"logins: { site: { password: { secret: db, key: value } } }\nships: { site: {} }\nfleets: { all: {} }\n"+
		"---\napiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: db }\nspec: {}\n")
	w.must("apply")
	if r := w.up1xWithStdin(nil, keptPassword, "secret", "set", "db"); r.code != 0 {
		t.Fatalf("secret set = %d %q", r.code, r.stderr)
	}
	for _, target := range []string{"ship/site", "fleet/all"} {
		r := w.must("run", target, "push")
		if got, _ := os.ReadFile(filepath.Join(w.ws, "got")); string(got) != strings.Repeat(keptPassword+"\n", 2) {
			t.Errorf("push of %s: the programs got %q, want the token each time", target, got)
		}
		if err := os.Remove(filepath.Join(w.ws, "got")); err != nil {
			t.Fatal(err)
		}
		logs := w.must("logs", w.runName(r.stderr))
		if !strings.Contains(logs.stdout, "push ***\n") || !strings.Contains(logs.stdout, "logout ***\n") {
			t.Errorf("logs of %s = %q, want the token masked", target, logs.stdout)
		}
		w.wantNoPassword(r.stdout, r.stderr, logs.stdout, logs.stderr)
	}
	run := w.awaited(w.up1x([]string{"UP1X_AGENT=1"}, "run", "ship/site", "push"))
	w.wantNoPassword(w.must("get", "run/"+run, "-o", "json").stdout)
	for action, want := range map[string]string{"forge": "input /secrets/TOKEN refers to key value of Secret db", "shown": "step push: with: /stdin holds a reference to a Secret"} {
		r := w.up1x(nil, "run", "ship/site", action)
		if _, err := os.Stat(filepath.Join(w.ws, "ran")); r.code != 1 || !strings.Contains(r.stderr, want) || err == nil {
			t.Errorf("run %s = %d %q, want it refused before the program ran", action, r.code, r.stderr)
		}
		w.wantNoPassword(r.stdout, r.stderr)
	}
}
