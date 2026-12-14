package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// The tests here run the real sudo, with the user and the sudoers that
// test/sudo.sh makes.

// sudoPlugin starts the plugin as the kernel does, with nothing in its
// environment that env.allow would name, and gives its root actions
// password.
func sudoPlugin(t *testing.T, password string) *kernel {
	t.Helper()
	if os.Getenv("UP1X_TEST_SUDO_PASSWORD") == "" {
		t.Skip("needs the container of make test-sudo")
	}
	k := startProgram(t, "PATH=/usr/bin:/bin", "HOME="+os.Getenv("HOME"), "USER="+os.Getenv("USER"), "LANG=C.UTF-8", "TMPDIR="+t.TempDir())
	k.password = password
	return k
}

func rightPassword() string { return os.Getenv("UP1X_TEST_SUDO_PASSWORD") }

func (k *kernel) execRoot(args ...string) outcome {
	k.t.Helper()
	return k.invokeRoot("Host", "local", "exec-root", nil, map[string]any{"args": args}, k.t.TempDir())
}

func TestSudoRunsAsRootAndUserProgramsCannot(t *testing.T) {
	k := sudoPlugin(t, rightPassword())
	o := k.execRoot("id", "-u")
	if o.err != nil || o.logs["stdout"] != "0\n" || o.asked != 1 || o.accepted != 1 {
		t.Fatalf("exec-root id -u = %v, logs %v, asked %d, accepted %d", o.err, o.logs, o.asked, o.accepted)
	}
	if b, _ := json.Marshal(o.logs); bytes.Contains(b, []byte(rightPassword())) {
		t.Errorf("the password is in the log: %s", b)
	}
	// A user program of the same plugin cannot use sudo at all: what stops
	// it here is no_new_privs. That sudo kept no credentials either, which
	// is what counts where there is no no_new_privs, is checked below.
	if o := k.invoke("Host", "local", "exec", nil, map[string]any{"args": []string{"sudo", "-n", "id", "-u"}}, t.TempDir()); reason(o) != "ExitCode" || o.logs["stdout"] != "" {
		t.Errorf("exec sudo -n id -u = %v, logs %v, want a failure", o.err, o.logs)
	}
	o = k.execRoot("sh", "-c", "ls /run/sudo/ts/* 2>/dev/null | wc -l")
	if o.err != nil || strings.TrimSpace(o.logs["stdout"]) != "0" {
		t.Errorf("records of sudo = %v %v, want none", o.err, o.logs)
	}
}

func TestSudoRefusesAWrongPassword(t *testing.T) {
	const wrong = "not-the-password-5512"
	k := sudoPlugin(t, wrong)
	ran := filepath.Join(t.TempDir(), "ran")
	o := k.execRoot("touch", ran)
	if reason(o) != "SudoPasswordWrong" || o.accepted != 0 {
		t.Errorf("exec-root with a wrong password = %v, accepted %d", o.err, o.accepted)
	}
	if b, _ := json.Marshal([]any{o.err, o.logs}); bytes.Contains(b, []byte(wrong)) {
		t.Errorf("the password is in the log or the error: %s", b)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the program ran")
	}
}

func TestSudoPassesTheInputsOfACommand(t *testing.T) {
	k := sudoPlugin(t, rightPassword())
	value := "line 1\nit's \"$HOME\" a=b"
	o := k.invokeRoot("Command", "c", "run", map[string]any{
		"argv": []string{"sh", "-c", `printf '%s|%s|%s' "$UP1X_INPUT_VERSI" "$EXTRA" "$(id -u)"`},
		"env":  map[string]any{"EXTRA": "yes"},
	}, map[string]any{"versi": value}, t.TempDir())
	if want := value + "|yes|0"; o.err != nil || o.logs["stdout"] != want {
		t.Errorf("run = %v, stdout %q, want %q", o.err, o.logs["stdout"], want)
	}
}

func TestSudoRuleWithoutSetenvDeniesInputs(t *testing.T) {
	k := sudoPlugin(t, "")
	argv := map[string]any{"argv": []string{"/usr/bin/id", "-un"}}
	if o := k.invokeRoot("Command", "c", "run", argv, nil, t.TempDir()); o.err != nil || o.logs["stdout"] != "root\n" {
		t.Errorf("command of a NOPASSWD rule = %v, logs %v", o.err, o.logs)
	}
	o := k.invokeRoot("Command", "c", "run", argv, map[string]any{"versi": "1"}, t.TempDir())
	if reason(o) != "SudoEnvDenied" || o.logs["stdout"] != "" {
		t.Errorf("the same with inputs = %v, logs %v, want SudoEnvDenied", o.err, o.logs)
	}
}

func TestSudoGivesAScriptWholeToItsInterpreter(t *testing.T) {
	script := "first line\nsecond line\n"
	for name, tt := range map[string]struct {
		interpreter []string
		password    string
		asked       int
	}{
		"without a password": {[]string{"cat"}, rightPassword(), 0},
		"with a password":    {[]string{"env", "cat"}, rightPassword(), 1},
	} {
		t.Run(name, func(t *testing.T) {
			k := sudoPlugin(t, tt.password)
			o := k.invokeRoot("Command", "c", "run", map[string]any{"script": script, "interpreter": tt.interpreter}, nil, t.TempDir())
			if o.err != nil || o.logs["stdout"] != script || o.asked != tt.asked {
				t.Errorf("run = %v, stdout %q, asked %d times", o.err, o.logs["stdout"], o.asked)
			}
		})
	}
}

func TestSudoThatAsksUnexpectedlyRunsNothing(t *testing.T) {
	k := sudoPlugin(t, "")
	ran := filepath.Join(t.TempDir(), "ran")
	if o := k.execRoot("touch", ran); reason(o) != "SudoPasswordRequired" || o.asked != 0 {
		t.Errorf("exec-root = %v, asked %d times, want SudoPasswordRequired", o.err, o.asked)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the program ran")
	}
}

func TestSudoSaysWhyItRunsNothing(t *testing.T) {
	k := sudoPlugin(t, rightPassword())
	if o := k.execRoot("/usr/bin/false"); reason(o) != "SudoNotAllowed" || o.accepted != 0 {
		t.Errorf("a program sudoers forbids = %v", o.err)
	}
	if o := k.execRoot("no-such-program"); reason(o) != "StartFailed" {
		t.Errorf("no program = %v", o.err)
	}
	// Outside the PATH of the user, sudo still finds it in its own.
	if o := k.execRoot("useradd", "--help"); o.err != nil {
		t.Errorf("a program of /usr/sbin = %v", o.err)
	}
	if o := k.execRoot("sh", "-c", "echo sudo: no >&2; exit 4"); reason(o) != "ExitCode" {
		t.Errorf("exit code 4 = %v", o.err)
	}
}

func TestSudoShowsNoSecretInProcessArguments(t *testing.T) {
	const value = "input-value-77120"
	k := sudoPlugin(t, rightPassword())
	seen := 0
	var once sync.Once
	k.onLog = func(stream, _ string) {
		if stream != "stdout" {
			return
		}
		once.Do(func() {
			files, err := filepath.Glob("/proc/[0-9]*/cmdline")
			if err != nil {
				t.Error(err)
			}
			for _, f := range files {
				args, _ := os.ReadFile(f)
				if bytes.Contains(args, []byte("--preserve-env=UP1X_INPUT_V")) {
					seen++
				}
				if bytes.Contains(args, []byte(value)) || bytes.Contains(args, []byte(rightPassword())) {
					t.Errorf("%s = %q", f, args)
				}
			}
		})
	}
	o := k.invokeRoot("Command", "c", "run", map[string]any{"argv": []string{"sh", "-c", "echo started; sleep 2"}}, map[string]any{"v": value}, t.TempDir())
	if o.err != nil || seen == 0 {
		t.Errorf("run = %v, sudo seen %d times", o.err, seen)
	}
}

func TestSudoIsStoppedWithItsProgram(t *testing.T) {
	k := sudoPlugin(t, rightPassword())
	// The program ignores SIGTERM and has a child.
	const script = `trap '' TERM; sleep 987 & echo started; wait; wait; sleep 988`
	k.onLog = func(stream, _ string) {
		if stream == "stdout" {
			k.send(map[string]any{"jsonrpc": "2.0", "method": "action/cancel", "params": map[string]any{"runToken": "token-under-test", "reason": "stop"}})
		}
	}
	begin := time.Now()
	o := k.execRoot("sh", "-c", script)
	if reason(o) != "Cancelled" || time.Since(begin) > 30*time.Second {
		t.Errorf("cancelled run = %v after %s", o.err, time.Since(begin))
	}
	time.Sleep(3 * time.Second) // sudo with a pty ends its program itself
	files, err := filepath.Glob("/proc/[0-9]*/cmdline")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if args, _ := os.ReadFile(f); bytes.HasPrefix(args, []byte("sleep\x0098")) {
			t.Errorf("%s = %q still runs; stderr %q", f, args, o.logs["stderr"])
		}
	}
}
