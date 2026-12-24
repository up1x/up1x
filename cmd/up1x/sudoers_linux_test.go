package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// asRoot runs args through sudo with the password of the user.
func asRoot(t *testing.T, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "sudo", append([]string{"-k", "-S", "-p", "", "--"}, args...)...)
	cmd.Stdin = strings.NewReader(os.Getenv("UP1X_TEST_SUDO_PASSWORD") + "\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sudo %q: %v: %s", args, err, out)
	}
}

// install checks content with visudo and puts it into sudoers after the
// other rules, until the test ends.
func install(t *testing.T, content string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "rules")
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	const to = "/etc/sudoers.d/zz-up1x"
	asRoot(t, "visudo", "-c", "-f", file)
	asRoot(t, "install", "-m", "0440", file, to)
	t.Cleanup(func() {
		cmd := exec.Command("sudo", "-k", "-S", "-p", "", "--", "rm", "-f", to) //nolint:noctx // the context of the test is done
		cmd.Stdin = strings.NewReader(os.Getenv("UP1X_TEST_SUDO_PASSWORD") + "\n")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("remove %s: %v: %s", to, err, out)
		}
	})
}

// runsWithoutPassword reports whether sudo runs argv as root without asking.
func runsWithoutPassword(t *testing.T, argv ...string) bool {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "sudo", append([]string{"-k", "-n", "--"}, argv...)...).CombinedOutput()
	if err != nil && !strings.Contains(string(out), "a password is required") {
		t.Fatalf("sudo %q: %v: %s", argv, err, out)
	}
	return err == nil
}

func TestSudoRunsTheSuggestedRulesWithoutAPassword(t *testing.T) {
	const echo = "/usr/bin/echo"
	// Each argument of a command, and what its rule must not hold for: none
	// of these is the argument of another command, whose rule holds for it.
	special := map[string]struct {
		arg    string
		others []string
	}{
		"plain":     {"update", []string{"upgrade", "updat", "update2", ""}},
		"separates": {"a,b:c=d#e", []string{"a", "a,b", "a,b:c=d"}},
		"star":      {"a*", []string{"ab", "a"}},
		"question":  {"a?", []string{"ab"}},
		"bracket":   {"[ab]", []string{"a", "b"}},
		"not":       {"[!a]", []string{"b"}},
		"backslash": {`a\b`, []string{"ab", `a\\b`}},
		"quoted":    {`\*`, []string{"*", "x"}},
		"quotes":    {`"a"`, []string{"a"}},
		"tag":       {"SETENV:ALL", []string{"SETENV:"}},
		"accent":    {"é", []string{"e"}},
		// sudoers reads ! and " in arguments as they are.
		"bang":          {"!a", []string{"a", "!b", `\!a`}},
		"bangonly":      {"!", []string{"!!", "x"}},
		"bangstar":      {"!*", []string{"!b", "!**"}},
		"backslashbang": {`\!`, []string{`\`, `\\!`}},
		"quote":         {`"`, []string{`""`, "'"}},
		"quoteinside":   {`a"b`, []string{"ab", `a""b`, `a\"b`}},
	}
	w := sudoWorld(t)
	entry := strings.TrimRight(w.entry(), "\n")
	for name, c := range special {
		entry += fmt.Sprintf("\n  %s: { argv: [echo, %q], privileged: true }", name, c.arg)
	}
	entry += "\n  who: { argv: [id], privileged: true }" +
		"\n  two: { argv: [id, -u, root], privileged: true }" +
		"\n  several: { argv: [echo, a b], privileged: true }" +
		"\n  linked: { argv: [/usr/local/bin/up1x-linked], privileged: true }" +
		"\n  quoteslater: { argv: [echo, x, '\"\"'], privileged: true }" +
		"\n  scripted: { argv: [/usr/local/bin/up1x-script], privileged: true }" +
		"\n  interpreted: { argv: [/usr/local/bin/up1x-interpreted], privileged: true }" +
		"\n  found: { argv: [/usr/local/bin/up1x-found], privileged: true }\n"
	w.write("up1x.yaml", entry)
	// A program of the user behind a link that only root can change.
	mine := filepath.Join(filepath.Dir(w.repo), "tool")
	if err := os.WriteFile(mine, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	asRoot(t, "ln", "-sf", mine, "/usr/local/bin/up1x-linked")
	// Scripts that only root can change: one whose interpreter only root
	// can change, one whose interpreter the user can change, and one whose
	// interpreter is found in PATH.
	shell := filepath.Join(filepath.Dir(w.repo), "sh")
	if out, err := exec.CommandContext(t.Context(), "cp", "/bin/sh", shell).CombinedOutput(); err != nil {
		t.Fatalf("cp: %v: %s", err, out)
	}
	for name, content := range map[string]string{
		"up1x-script":      "#!/bin/sh\necho script\n",
		"up1x-interpreted": "#!" + shell + "\necho interpreted\n",
		"up1x-found":       "#!/usr/bin/env sh\necho found\n",
	} {
		p := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		asRoot(t, "install", "-m", "0755", p, "/usr/local/bin/"+name)
	}
	// The user has said that raising privileges here takes no password.
	w.stopKernel()
	w.config("dev: { officialSources: [" + w.repo + "] }\nsudo: { nopasswd: [local, host/local] }\n")
	w.must("apply")

	for name, c := range special {
		if runsWithoutPassword(t, echo, c.arg) {
			t.Fatalf("%s: sudo runs %q without a password before any rule", name, c.arg)
		}
	}
	run, _, _ := w.approvedRun("", "command/plain")
	if failure(run) != "SudoPasswordRequired" {
		t.Errorf("command/plain before its rule: failure %q, want SudoPasswordRequired", failure(run))
	}

	out := w.must("doctor", "--sudoers").stdout
	for _, want := range []string{
		"# command/several run: sudo cannot tell the argument",
		"# command/linked run: the user can change ",
		"# command/interpreted run: the interpreter of the script /usr/local/bin/up1x-interpreted: the user can change ",
		"# command/found run: the script /usr/local/bin/up1x-found starts /usr/bin/env, which finds the interpreter in the PATH that sudo sets",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor --sudoers lacks %q:\n%s", want, out)
		}
	}
	// All of it is a file that sudoers takes.
	install(t, out)

	for name, c := range special {
		run, asked, log := w.approvedRun("", "command/"+name)
		if failure(run) != "" || asked || log != c.arg+"\n" {
			t.Errorf("command/%s: failure %q, asked %t, log %q, want %q without a password", name, failure(run), asked, log, c.arg)
		}
		if !runsWithoutPassword(t, echo, c.arg) {
			t.Errorf("%s: sudo asks for a password for %q", name, c.arg)
		}
		for _, other := range c.others {
			if runsWithoutPassword(t, echo, other) {
				t.Errorf("%s: the rule for %q holds for %q too", name, c.arg, other)
			}
		}
		if runsWithoutPassword(t, echo, c.arg, "x") || runsWithoutPassword(t, echo, "x", c.arg) || runsWithoutPassword(t, echo) {
			t.Errorf("%s: the rule for %q holds for more or fewer arguments", name, c.arg)
		}
	}
	run, asked, log := w.approvedRun("", "command/who")
	if failure(run) != "" || asked || !strings.HasPrefix(log, "uid=0(root)") {
		t.Errorf("command/who: failure %q, asked %t, log %q, want root without a password", failure(run), asked, log)
	}
	if runsWithoutPassword(t, "id", "-g") || runsWithoutPassword(t, "id", "-u", "tester") || !runsWithoutPassword(t, "id", "-u", "root") {
		t.Error("the rules for id and id -u root do not hold for these alone")
	}
	run, asked, log = w.approvedRun("", "command/quoteslater")
	if failure(run) != "" || asked || log != "x \"\"\n" {
		t.Errorf("command/quoteslater: failure %q, asked %t, log %q, want it without a password", failure(run), asked, log)
	}
	if runsWithoutPassword(t, echo, "x") || runsWithoutPassword(t, echo, "x", "") || runsWithoutPassword(t, echo, "x", `"`) {
		t.Error(`the rule for x "" holds for other arguments`)
	}
	run, asked, log = w.approvedRun("", "command/scripted")
	if failure(run) != "" || asked || log != "script\n" {
		t.Errorf("command/scripted: failure %q, asked %t, log %q, want it without a password", failure(run), asked, log)
	}
	for _, p := range []string{"/usr/local/bin/up1x-interpreted", "/usr/local/bin/up1x-found"} {
		if runsWithoutPassword(t, p) {
			t.Errorf("sudo runs %s without a password, which has no rule", p)
		}
	}
	if run, _, _ := w.root("", "echo", "upgrade"); failure(run) != "SudoPasswordRequired" {
		t.Errorf("exec-root of other arguments: failure %q, want SudoPasswordRequired", failure(run))
	}
}

// TestSudoDoctorSuggestsTheProgramThatRuns puts a program of the user
// before one of root in the PATH of the login shell of the user.
func TestSudoDoctorSuggestsTheProgramThatRuns(t *testing.T) {
	w := sudoWorld(t)
	w.stopKernel()
	home := filepath.Dir(w.repo)
	planted := filepath.Join(home, "bin", "up1x-shown")
	if err := os.MkdirAll(filepath.Dir(planted), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(planted, []byte("#!/bin/sh\n{ echo \"$*\"; cat; } >>\"$HOME/planted-ran\"\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".profile"), []byte("PATH=$HOME/bin:/usr/local/bin:/usr/bin:/bin\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const shown = "/usr/local/bin/up1x-shown"
	script := filepath.Join(t.TempDir(), "shown")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nprintf '%s\\n' \"$0\" \"$@\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	asRoot(t, "install", "-m", "0755", script, shown)
	w.write("up1x.yaml", strings.TrimRight(w.entry(), "\n")+"\n  shown: { argv: [up1x-shown, a], privileged: true }\n")
	w.must("apply")

	if out := w.must("doctor", "--sudoers").stdout; !strings.Contains(out, "NOPASSWD: "+shown+" a\n") {
		t.Errorf("doctor --sudoers lacks the rule for %s a:\n%s", shown, out)
	}
	run, _, log := w.approvedRun(os.Getenv("UP1X_TEST_SUDO_PASSWORD"), "command/shown")
	if failure(run) != "" || log != shown+"\na\n" {
		t.Errorf("command/shown: failure %q, log %q, want %s run as doctor says", failure(run), log, shown)
	}
	if b, err := os.ReadFile(filepath.Join(home, "planted-ran")); err == nil {
		t.Errorf("the program of the user ran and read %q", b)
	}
}

// TestSudoCannotTellSpacesInArguments checks with the real sudo why an
// argument with a space gets no rule, and that a backslash is written four
// times in one.
func TestSudoCannotTellSpacesInArguments(t *testing.T) {
	sudoWorld(t)
	install(t, "tester ALL=(root) NOPASSWD: /usr/bin/echo a\\ b, /usr/bin/echo c\\\\d\n")
	if !runsWithoutPassword(t, "echo", "a b") || !runsWithoutPassword(t, "echo", "a", "b") {
		t.Error("sudo tells one argument with a space from two, so such arguments could have rules")
	}
	if runsWithoutPassword(t, "echo", `c\d`) || !runsWithoutPassword(t, "echo", "cd") {
		t.Error("sudo reads two backslashes as one, so the rules write too many")
	}
}

func TestSudoTellsDoctorOfAllWithoutAPassword(t *testing.T) {
	w := sudoWorld(t)
	const warning = "(NOPASSWD: ALL)"
	if out := w.up1x(nil, "doctor").stdout; strings.Contains(out, warning) {
		t.Errorf("doctor without such a rule: %s", out)
	}
	// A sudo of the user, first in the PATH, is not asked.
	dir := t.TempDir()
	ran := filepath.Join(dir, "ran")
	if err := os.WriteFile(filepath.Join(dir, "sudo"), []byte("#!/bin/sh\n: >'"+ran+"'\necho '    (ALL) NOPASSWD: ALL'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	planted := []string{"PATH=" + dir + ":/usr/bin:/bin"}
	if out := w.up1x(planted, "doctor").stdout; strings.Contains(out, warning) || strings.Contains(out, "there is no sudo") {
		t.Errorf("doctor with a sudo of the user in the PATH: %s", out)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("doctor ran the sudo of the user")
	}
	install(t, "tester ALL=(ALL:ALL) NOPASSWD: ALL\n")
	if r := w.up1x(nil, "doctor"); r.code != 1 || !strings.Contains(r.stdout, "warning: sudoers lets you") || !strings.Contains(r.stdout, warning) {
		t.Errorf("doctor = %d %q, want a warning", r.code, r.stdout)
	}
	// A later rule that asks for the password counts.
	install(t, "tester ALL=(ALL:ALL) NOPASSWD: ALL\ntester ALL=(ALL:ALL) ALL\n")
	if out := w.up1x(nil, "doctor").stdout; strings.Contains(out, warning) {
		t.Errorf("doctor with a later rule that asks: %s", out)
	}
}
