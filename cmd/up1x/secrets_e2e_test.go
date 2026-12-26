package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestACommandAndAServiceGetSecretsThatNothingElseShows(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	entry := func(value string) string {
		return "up1x: 1\nproject: { name: shop }\npackages: [../../plugins/exec, ../../plugins/runtime]\n" +
			"commands:\n  show:\n    argv: [sh, -c, 'echo \"got $DB_PASSWORD\"']\n    secrets: { DB_PASSWORD: { secret: db, key: value } }\n" +
			"services:\n  db:\n    backend: process\n    command: [sh, -c, 'echo \"$DB_PASSWORD\" >>pids; exec sleep 3600']\n    secrets: { DB_PASSWORD: { secret: db, key: " + value + " } }\n" +
			"---\napiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: db }\nspec: {}\n"
	}
	w.write("up1x.yaml", entry("value"))
	w.must("trust")
	// Without a value nothing runs, and the error names the Secret and its key.
	if r := w.up1x(nil, "apply"); r.code != 1 || !strings.Contains(r.stderr, "SecretValueNotSet") || !strings.Contains(r.stderr, "db") {
		t.Fatalf("apply = %d %q, want the Service to fail for the value of db", r.code, r.stderr)
	}
	set := func(value string) {
		t.Helper()
		if r := w.up1xWithStdin(nil, value, "secret", "set", "db"); r.code != 0 {
			t.Fatalf("secret set = %d %q", r.code, r.stderr)
		}
	}
	set("hunter2-first")
	r := w.must("run", "command/show")
	if !strings.HasPrefix(r.stdout, "got ") || strings.Contains(r.stdout+r.stderr, "hunter2") {
		t.Errorf("run = %q %q, want the value masked", r.stdout, r.stderr)
	}
	got := func() []string {
		data, _ := os.ReadFile(w.ws + "/pids")
		return strings.Fields(string(data))
	}
	w.must("run", "service/db")
	w.must("run", "service/db")
	if !eventually(func() bool { return len(got()) == 1 }) || got()[0] != "hunter2-first" {
		t.Errorf("the Service got %q, want the value once", got())
	}
	set("hunter2-second")
	w.must("run", "service/db")
	if !eventually(func() bool { return len(got()) == 2 }) || got()[1] != "hunter2-second" {
		t.Errorf("the Service got %q, want it run again with the new value", got())
	}
	for _, args := range [][]string{{"get", "command/show", "-o", "yaml"}, {"get", "service/db", "--rendered"}, {"get", "runs", "-o", "json"}, {"audit", "export"}} {
		if out := w.must(args...).stdout; strings.Contains(out, "hunter2") {
			t.Errorf("up1x %v shows the value: %s", args, out)
		}
	}
	var cmd struct {
		Spec struct{ Secrets map[string]map[string]string }
	}
	if err := json.Unmarshal([]byte(w.must("get", "command/show", "-o", "json").stdout), &cmd); err != nil || cmd.Spec.Secrets["DB_PASSWORD"]["secret"] != "db" {
		t.Errorf("the spec = %+v, %v; want the reference", cmd, err)
	}

	w.write("up1x.yaml", strings.Replace(entry("value"), "backend: process", "backend: systemd", 1))
	if r := w.up1x(nil, "apply"); r.code != 2 || !strings.Contains(r.stderr, "does not support secrets yet") {
		t.Errorf("apply with systemd = %d %q, want it refused", r.code, r.stderr)
	}
}
