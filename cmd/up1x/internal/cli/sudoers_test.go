package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/up1x/up1x/cmd/up1x/internal/cli"
	"github.com/up1x/up1x/kernel/api"
)

// standInSudo is the Sudo of the commands: the one that ws.sudo wrote.
func standInSudo() (string, error) { return filepath.Join(os.Getenv("HOME"), "system", "sudo"), nil }

// sudo makes a script that runs in place of the sudo of the system.
func (w *ws) sudo(script string) { w.script("system", script) }

// script writes script as the program sudo in the folder dir of the home of w.
func (w *ws) script(dir, script string) {
	w.t.Helper()
	p := filepath.Join(w.home(), dir, "sudo")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
		w.t.Fatal(err)
	}
}

func TestDoctorWarnsOfSudoWithoutAPasswordForEverything(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root needs no sudo")
	}
	w := newWS(t)
	const warning = "NOPASSWD: ALL); up1x doctor --sudoers"
	if r := w.up1x(opts{}, "doctor"); r.code != 0 || strings.Contains(r.stdout, warning) || !strings.Contains(r.stdout, "note: sudo does not list your rules without a password") {
		t.Errorf("doctor with rules it cannot read = %d %q, want a note and no warning", r.code, r.stdout)
	}
	list := func(rule string) string {
		return `[ "$*" = "-n -l" ] && [ "$LC_ALL" = C ] && printf 'User budi may run the following commands on box:\n    ` + rule + `\n'`
	}
	w.sudo(list("(ALL : ALL) ALL"))
	// One in the PATH is never asked: any program of the user may have put it there.
	w.script("bin", list("(ALL) NOPASSWD: ALL"))
	if r := w.up1x(opts{}, "doctor"); r.code != 0 || strings.Contains(r.stdout, "sudo") {
		t.Errorf("doctor with a rule that asks = %d %q, want no word of sudo", r.code, r.stdout)
	}
	w.sudo(list("(ALL) NOPASSWD: ALL"))
	if r := w.up1x(opts{}, "doctor"); r.code != cli.ExitFailed || !strings.Contains(r.stdout, warning) {
		t.Errorf("doctor with NOPASSWD: ALL = %d %q, want a warning", r.code, r.stdout)
	}
}

// rootActions gives the Machine of w actions with privilege root, which the
// plugin answers for as answers say, and applies it.
func rootActions(t *testing.T, answers map[string]any) *ws {
	t.Helper()
	w := newWS(t)
	const def = "pkgs/machines/defs/machine.yaml"
	actions := []string{"apply", "remove", "run", "exec", "risky"}
	var more strings.Builder
	for a := range answers {
		actions = append(actions, a)
		more.WriteString("    - { name: " + a + ", traits: { effect: write, reversibility: reversible, idempotent: true, privilege: root } }\n")
	}
	w.write(def, files()[def]+more.String(), 0o600)
	const pkg = "pkgs/machines/up1x-package.yaml"
	w.write(pkg, strings.Replace(files()[pkg], "actions: true }", "actions: true }, permissions: [privileged]", 1), 0o600)
	cfg, _ := json.Marshal(map[string]any{"kinds": []string{"Machine"}, "actions": actions, "privilegedArgv": answers})
	w.write("pkgs/machines/bin/plugin.json", string(cfg), 0o600)
	w.must("trust")
	w.must("apply")
	return w
}

func TestDoctorSuggestsNoRuleForWhatReadsFilesOfTheUser(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root needs no rules")
	}
	argv := func(dir string, args ...string) map[string]any { return map[string]any{"argv": args, "dir": dir} }
	w := rootActions(t, map[string]any{
		"install": argv("", "/usr/bin/make", "install"),
		"deploy":  argv("", "/bin/sh", "deploy.sh"),
		"copy":    argv("conf", "/bin/cp", "./app.conf", "/etc/app.conf"),
		"mine":    argv("", "/bin/cp", filepath.Join(t.TempDir(), "later", "app.conf"), "/etc/app.conf"),
		"update":  argv("", "/bin/ls", "update"),
	})
	w.write("deploy.sh", "id\n", 0o600)
	w.write("conf/app.conf", "", 0o600)
	r := w.must("doctor", "--sudoers")
	var rules []string
	for line := range strings.Lines(r.stdout) {
		if _, rule, ok := strings.Cut(line, " NOPASSWD: "); ok && !strings.HasPrefix(line, "# ") {
			rules = append(rules, strings.TrimSpace(rule))
		}
	}
	if want := []string{"/bin/ls update"}; !slices.Equal(rules, want) {
		t.Errorf("rules = %q, want %q alone:\n%s", rules, want, r.stdout)
	}
	for _, want := range []string{"make reads what it does from the folder", `its argument "deploy.sh" is relative`, `its argument "./app.conf" is relative`, `app.conf": the user can change`} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("no reason %q:\n%s", want, r.stdout)
		}
	}
}

func TestDoctorSuggestsRulesOfSudoers(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root needs no rules")
	}
	mine := filepath.Join(t.TempDir(), "tool")
	if err := os.WriteFile(mine, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	argv := func(args ...string) map[string]any { return map[string]any{"argv": args} }
	const forged = "x\nbudi ALL=(ALL) NOPASSWD: ALL\r\x1b[2K\u202e"
	w := rootActions(t, map[string]any{
		"list":    argv("/bin/ls", "/a,b"),
		"again":   argv("/bin/ls", "/a,b"),
		"mine":    argv(mine),
		"space":   argv("/bin/ls", "a b"),
		"lines":   argv("/bin/ls", forged),
		"varies":  map[string]any{"message": forged},
		"nothing": map[string]any{},
	})
	w.stopKernel()
	// It starts the kernel, whose plugins it asks.
	r := w.must("doctor", "--sudoers")
	rules := 0
	for line := range strings.Lines(r.stdout) {
		line = strings.TrimSuffix(line, "\n")
		switch {
		case line == "" || strings.HasPrefix(line, "# "):
		case strings.HasSuffix(line, ` ALL=(root) NOPASSWD: /bin/ls /a\,b`):
			rules++
		default:
			t.Errorf("line %q is neither a comment nor the rule", line)
		}
	}
	if rules != 1 {
		t.Errorf("%d rules, want one for both actions with the same argv:\n%s", rules, r.stdout)
	}
	if strings.ContainsAny(r.stdout, "\x1b\r\u202e") {
		t.Errorf("the words of the plugin reach the terminal as they are: %q", r.stdout)
	}
	for _, want := range []string{
		"# machine/m1 again, machine/m1 list\n",
		"# machine/m1 mine: the user can change ",
		"# machine/m1 space: sudo cannot tell the argument \"a b\"",
		`# machine/m1 lines: sudo cannot tell the argument "x\nbudi ALL`,
		"# machine/m1 varies: x budi ALL=(ALL) NOPASSWD: ALL",
		"# machine/m1 nothing: the action names no program\n",
		"# lists local;",
	} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("doctor --sudoers lacks %q:\n%s", want, r.stdout)
		}
	}
	if strings.Contains(r.stdout, "SETENV") {
		t.Errorf("doctor --sudoers suggests SETENV:\n%s", r.stdout)
	}
	// host/local in sudo.nopasswd stands for local too, as for the kernel.
	cfg := filepath.Join(w.home(), "cfg", "up1x")
	if err := os.MkdirAll(cfg, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg, "config.yaml"), []byte("sudo: { nopasswd: [host/local] }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := w.must("doctor", "--sudoers").stdout; strings.Contains(out, "sudo.nopasswd") {
		t.Errorf("with sudo.nopasswd [host/local], doctor --sudoers still asks for local:\n%s", out)
	}
	if err := os.Remove(filepath.Join(cfg, "config.yaml")); err != nil {
		t.Fatal(err)
	}

	var res api.SudoRules
	out := w.must("doctor", "--sudoers", "-o", "json").stdout
	if err := json.Unmarshal([]byte(out), &res); err != nil || len(res.Actions) != 7 || strings.Contains(out, "\u202e") {
		t.Errorf("-o json = %s, %v; want 7 actions", out, err)
	}
	for _, a := range res.Actions {
		if (a.Rule == "") == (a.Reason == "") || a.Place != "local" {
			t.Errorf("action %+v, want either a rule or a reason, on this machine", a)
		}
	}
}

func TestDoctorSaysWhenNoActionNeedsRoot(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root needs no rules")
	}
	w := newWS(t)
	if r := w.up1x(opts{}, "doctor", "--sudoers"); r.code == 0 || !strings.Contains(r.stderr, "up1x apply") {
		t.Errorf("before the first apply = %d %q, want it to say to apply", r.code, r.stderr)
	}
	w.must("trust")
	w.must("apply")
	if r := w.must("doctor", "--sudoers"); r.stdout != "# No action of the workspace runs with privilege root.\n" {
		t.Errorf("without root actions: %q", r.stdout)
	}
}
