package exec

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// privilegedArgv asks the plugin which argv action gives to sudo.
func (k *kernel) privilegedArgv(kind, name, action string, spec map[string]any) (argv []string, message string) {
	k.t.Helper()
	argv, _, message = k.privilegedArgvIn(kind, name, action, spec)
	return argv, message
}

// privilegedArgvIn is privilegedArgv that also returns the folder argv runs in.
func (k *kernel) privilegedArgvIn(kind, name, action string, spec map[string]any) (argv []string, dir, message string) {
	k.t.Helper()
	res, o := k.call("action/privilegedArgv", map[string]any{"action": action, "object": map[string]any{
		"apiVersion": "exec.up1x.dev/v1alpha1", "kind": kind, "metadata": map[string]any{"name": name}, "spec": spec,
	}})
	if res == nil {
		k.t.Fatalf("action/privilegedArgv of %s %s = %v", kind, action, o.err)
	}
	list, _ := res["argv"].([]any)
	for _, a := range list {
		argv = append(argv, a.(string))
	}
	message, _ = res["message"].(string)
	dir, _ = res["dir"].(string)
	return argv, dir, message
}

func TestPrivilegedArgvNamesTheProgramByItsPath(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root runs programs without sudo")
	}
	// The id of the user comes first in PATH, and is passed over.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "id"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	k := startProgram(t, "PATH="+dir+":/usr/bin:/bin", "HOME="+dir)
	spec := map[string]any{"argv": []string{"id", "a,b", `c\d`}, "host": "host/local", "privileged": true}
	want := []string{"/usr/bin/id", "a,b", `c\d`}
	if argv, message := k.privilegedArgv("Command", "c", "run", spec); !slices.Equal(argv, want) || message != "" {
		t.Errorf("argv = %q, message %q, want %q", argv, message, want)
	}
	// With only the id of the user, there is none, and the message says why.
	k = startProgram(t, "PATH="+dir, "HOME="+dir)
	if argv, message := k.privilegedArgv("Command", "c", "run", spec); argv != nil || !strings.Contains(message, filepath.Join(dir, "id")+" (the user can change ") {
		t.Errorf("argv = %q, message %q, want none, and the id of the user named", argv, message)
	}
}

func TestPrivilegedArgvSaysWhyItIsNotFixed(t *testing.T) {
	plain := startProgram(t, "PATH=/usr/bin:/bin")
	forwards := startProgram(t, "PATH=/usr/bin:/bin", "EDITOR=vi", "TOKEN=hunter2")
	argv := []string{"ls", "/"}
	for name, tc := range map[string]struct {
		k                  *kernel
		kind, name, action string
		spec               map[string]any
		want               string
	}{
		"exec-root":          {plain, "Host", "local", "exec-root", map[string]any{}, "come from each Run"},
		"exec made root":     {plain, "Host", "local", "exec", map[string]any{}, "come from each Run"},
		"a Host with ssh":    {plain, "Host", "server", "exec-root", map[string]any{"ssh": map[string]any{"address": "server"}}, "on host/server through ssh"},
		"a Host without ssh": {plain, "Host", "server", "exec-root", map[string]any{}, "host/server has no ssh"},
		"on another Host":    {plain, "Command", "c", "run", map[string]any{"argv": argv, "host": "host/server"}, "runs on host/server, not on this machine"},
		"a script":           {plain, "Command", "c", "run", map[string]any{"script": "id\n", "interpreter": []string{"/bin/sh"}}, "a script"},
		"inputs":             {plain, "Command", "c", "run", map[string]any{"argv": argv, "inputs": map[string]any{"type": "object"}}, "inputs"},
		"arguments":          {plain, "Command", "c", "run", map[string]any{"argv": argv, "inputs": takesArgs}, "its arguments come from each Run"},
		"env":                {plain, "Command", "c", "run", map[string]any{"argv": argv, "env": map[string]any{"A": "secret-value"}}, "its env"},
		"env.allow":          {forwards, "Command", "c", "run", map[string]any{"argv": argv}, "env.allow in the user configuration passes EDITOR, TOKEN"},
		"a relative program": {plain, "Command", "c", "run", map[string]any{"argv": []string{"./deploy"}}, "relative"},
		"an unknown program": {plain, "Command", "c", "run", map[string]any{"argv": []string{"up1x-no-such-program"}}, "not in the PATH"},
		"no program":         {plain, "Command", "c", "run", map[string]any{}, "names no program"},
	} {
		got, message := tc.k.privilegedArgv(tc.kind, tc.name, tc.action, tc.spec)
		if got != nil || !strings.Contains(message, tc.want) {
			t.Errorf("%s: argv %q, message %q; want none and a message with %q", name, got, message, tc.want)
		}
		if strings.Contains(message, "hunter2") || strings.Contains(message, "secret-value") {
			t.Errorf("%s: the message holds the value of a variable: %q", name, message)
		}
	}
	if _, dir, message := plain.privilegedArgvIn("Command", "c", "run", map[string]any{"argv": []string{"/bin/ls"}, "workdir": "sub"}); dir != "sub" || message != "" {
		t.Errorf("a workdir: dir %q, message %q", dir, message)
	}
	if got, message := plain.privilegedArgv("Command", "c", "run", map[string]any{"argv": []string{"/bin/ls"}, "runIn": "caller"}); got != nil || !strings.Contains(message, "called from") {
		t.Errorf("runIn: caller: argv %q, message %q; want none and why", got, message)
	}
	// An env without variables passes none.
	if got, message := plain.privilegedArgv("Command", "c", "run", map[string]any{"argv": []string{"/bin/ls"}, "env": map[string]any{}}); !slices.Equal(got, []string{"/bin/ls"}) {
		t.Errorf("an empty env: argv %q, message %q", got, message)
	}
}
