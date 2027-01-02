package exec

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// The tests here run the real sudo, with the user and the sudoers that
// hack/test/sudo.sh makes.

// sudoPlugin starts the plugin as the kernel does, with extra in its
// environment as env.allow would name it, and gives its root actions
// password. The PATH of the user starts with a folder of the user that
// has a sudo which notes what it gets; the test fails if it ever runs.
func sudoPlugin(t *testing.T, password string, extra ...string) *kernel {
	t.Helper()
	if os.Getenv("UP1X_TEST_SUDO_PASSWORD") == "" {
		t.Skip("needs the container of make test-sudo")
	}
	planted := plantedProgram(t, "sudo")
	env := []string{"PATH=" + filepath.Dir(planted) + ":/usr/bin:/bin", "HOME=" + os.Getenv("HOME"), "USER=" + os.Getenv("USER"), "LANG=C.UTF-8", "TMPDIR=" + t.TempDir()}
	k := startProgram(t, append(env, extra...)...)
	k.password = password
	return k
}

// plantedProgram writes a program name into a folder of its own, as a
// program of the user could into a folder of the PATH of the user, and
// returns its path. It notes its arguments and its standard input, and
// the test fails if it ever ran.
func plantedProgram(t *testing.T, name string) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, name)
	script := "#!/bin/sh\n{ echo \"$0 $*\"; cat; } >>\"${0%/*}/ran\"\nexit 1\n"
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if b, err := os.ReadFile(filepath.Join(dir, "ran")); err == nil {
			t.Errorf("the %s in the PATH of the user ran and read %q", name, b)
		}
	})
	return p
}

func rightPassword() string { return os.Getenv("UP1X_TEST_SUDO_PASSWORD") }

func (k *kernel) execRoot(args ...string) outcome {
	k.t.Helper()
	return k.invokeRoot("Host", "local", "exec-root", nil, map[string]any{"argv": args}, k.t.TempDir())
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
	if o := k.invoke("Host", "local", "exec", nil, map[string]any{"argv": []string{"/usr/bin/sudo", "-n", "id", "-u"}}, t.TempDir()); reason(o) != "ExitCode" || o.logs["stdout"] != "" {
		t.Errorf("exec sudo -n id -u = %v, logs %v, want a failure", o.err, o.logs)
	}
	o = k.execRoot("sh", "-c", "ls /run/sudo/ts/* 2>/dev/null | wc -l")
	if o.err != nil || strings.TrimSpace(o.logs["stdout"]) != "0" {
		t.Errorf("records of sudo = %v %v, want none", o.err, o.logs)
	}
}

func TestSudoLogsWhatIsNotWholeUTF8(t *testing.T) {
	k := sudoPlugin(t, rightPassword())
	if o := k.execRoot("sh", "-c", brokenText); o.err != nil || o.logs["stdout"] != brokenLog {
		t.Errorf("exec-root = %v, stdout %q, want %q", o.err, o.logs["stdout"], brokenLog)
	}
}

func TestSudoGivesWhatTheProgramWritesAsAValue(t *testing.T) {
	k := sudoPlugin(t, rightPassword())
	ws := t.TempDir()
	if err := os.Mkdir(filepath.Join(ws, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	o := k.invokeRoot("Host", "local", "exec-root", nil, map[string]any{
		"argv": []string{"sh", "-c", `printf '{"who": "%s", "env": "%s", "in": %s, "dir": "%s"}' "$(id -u)" "$GREETING" "$(cat)" "$(basename "$PWD")"; echo err >&2`},
		"env":  map[string]any{"GREETING": "hi"}, "stdin": []any{1}, "workdir": "sub", "output": "object",
	}, ws)
	want := map[string]any{"who": "0", "env": "hi", "in": []any{json.Number("1")}, "dir": "sub"}
	if got := valueIn(o); o.err != nil || !reflect.DeepEqual(got, want) || o.logs["stdout"] != "" || !strings.Contains(o.logs["stderr"], "err\n") {
		t.Errorf("exec-root = %v, value %v, logs %v; want %v", o.err, got, o.logs, want)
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

func TestSudoPassesTheArgumentsAndTheSecretInputsOfACommand(t *testing.T) {
	k := sudoPlugin(t, rightPassword())
	k.secrets = map[string]string{kept + "/value": "hunter2-value"}
	spec, inputs := secretAndArgs(nil)
	if o := k.invokeRoot("Command", "c", "run", spec, inputs, t.TempDir()); o.err != nil || o.logs["stdout"] != printed {
		t.Errorf("run = %v, stdout %q, want %q", o.err, o.logs["stdout"], printed)
	}
	script := map[string]any{"script": `for a in "$@"; do printf '%s\000' "$a"; done`, "inputs": takesArgs}
	if o := k.invokeRoot("Command", "c", "run", script, map[string]any{"args": awkward}, t.TempDir()); o.err != nil || o.logs["stdout"] != strings.Join(awkward, "\x00")+"\x00" {
		t.Errorf("script = %v, stdout %q, want its arguments", o.err, o.logs["stdout"])
	}
}

func TestSudoRunsRootProgramsWithTheVariablesOfTheRun(t *testing.T) {
	k := sudoPlugin(t, rightPassword(), "EDITOR=vi")
	k.secrets = map[string]string{"s/value": "hunter2"}
	ws := t.TempDir()
	if o := k.execRoot("printf", "%s", "a b"); o.err != nil || o.logs["stdout"] != "a b" {
		t.Errorf("exec-root = %v, logs %v", o.err, o.logs)
	}
	o := k.invokeRoot("Command", "c", "run", map[string]any{
		"script": "read x <<E\nin\nE\necho $x $UP1X_INPUT_WHO $A $S $EDITOR $(id -u)", "privileged": true,
		"env": map[string]any{"A": "a"}, "secrets": map[string]any{"S": map[string]any{"secret": "s", "key": "value"}},
	}, map[string]any{"who": "budi"}, ws)
	if o.err != nil || o.logs["stdout"] != "in budi a hunter2 vi 0\n" {
		t.Errorf("privileged script = %v, logs %v", o.err, o.logs)
	}
	if o := k.invokeRoot("Command", "c", "run", map[string]any{"argv": []string{"sh", "-c", "exit 3"}}, nil, ws); reason(o) != "ExitCode" {
		t.Errorf("exit code 3 = %v", o.err)
	}
}

func TestSudoIsGivenThePrivilegedArgv(t *testing.T) {
	k := sudoPlugin(t, rightPassword())
	tool := filepath.Join(t.TempDir(), "tool")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\nprintf '%s\\n' \"$0\" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	spec := map[string]any{"argv": []string{tool, "a,b", `c\d`}, "host": "host/local", "privileged": true}
	argv, message := k.privilegedArgv("Command", "c", "run", spec)
	if message != "" {
		t.Fatalf("argv = %q, message %q", argv, message)
	}
	o := k.invokeRoot("Command", "c", "run", spec, nil, t.TempDir())
	if want := strings.Join(argv, "\n") + "\n"; o.err != nil || o.logs["stdout"] != want {
		t.Errorf("a Run ran %v, stdout %q; want what privilegedArgv said, %q", o.err, o.logs["stdout"], want)
	}
}

func TestSudoRunsTheFirstProgramOfThePATHThatTheUserCannotChange(t *testing.T) {
	planted := plantedProgram(t, "id")
	k := sudoPlugin(t, rightPassword(), "PATH="+filepath.Dir(planted)+":/usr/bin:/bin")
	argv := map[string]any{"argv": []string{"id", "-u"}}
	if got, message := k.privilegedArgv("Command", "c", "run", argv); len(got) == 0 || got[0] != "/usr/bin/id" {
		t.Errorf("privilegedArgv = %q, message %q, want /usr/bin/id", got, message)
	}
	if o := k.invokeRoot("Command", "c", "run", argv, nil, t.TempDir()); o.err != nil || o.logs["stdout"] != "0\n" {
		t.Errorf("run id -u = %v, logs %v, want the id of the system as root", o.err, o.logs)
	}
}

func TestSudoGetsNoPasswordWhenTheUserCanChangeEachProgramOfThePATH(t *testing.T) {
	planted := plantedProgram(t, "up1x-only-mine")
	// hack/test/sudo.sh puts it there, as root, with #!/usr/bin/env sh.
	const envScript = "/usr/local/bin/up1x-env-script"
	k := sudoPlugin(t, rightPassword(), "PATH="+filepath.Dir(planted)+":/usr/local/bin:/usr/bin:/bin")
	for program, want := range map[string]string{
		"up1x-only-mine":  planted + " (the user can change ",
		"up1x-env-script": envScript + " (the script " + envScript + " starts /usr/bin/env",
	} {
		o := k.invokeRoot("Command", "c", "run", map[string]any{"argv": []string{program}}, nil, t.TempDir())
		message, _ := o.err["message"].(string)
		if reason(o) != "StartFailed" || o.asked != 0 || !strings.Contains(message, want) {
			t.Errorf("run %s = %v, asked %d times; want StartFailed with %q, and no password", program, o.err, o.asked, want)
		}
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
	// cat, which sudoers lets run without a password, writes the standard
	// input it gets, and so all that reached sudo after its own password.
	script := "first line\nsecond line\n"
	for name, tt := range map[string]struct {
		interpreter []string
		password    string
		asked       int
	}{
		"where sudo.nopasswd names the place": {[]string{"cat"}, "", 0},
		"where sudo does not ask":             {[]string{"cat"}, rightPassword(), 0},
		"with a password":                     {[]string{"env", "cat"}, rightPassword(), 1},
		// It reads the prompt from the arguments of sudo and writes it
		// on its standard error before it copies its input.
		"that prints the prompt of sudo": {[]string{"/usr/local/bin/print-prompt"}, rightPassword(), 0},
	} {
		t.Run(name, func(t *testing.T) {
			k := sudoPlugin(t, tt.password)
			o := k.invokeRoot("Command", "c", "run", map[string]any{"script": script, "interpreter": tt.interpreter}, nil, t.TempDir())
			got := o.logs["stdout"]
			if first, _, _ := strings.Cut(got, "\n"); o.err != nil || first != "first line" || got != script {
				t.Errorf("run = %v, the interpreter read %q, want the script whole from its first line", o.err, got)
			}
			if o.asked != tt.asked {
				t.Errorf("asked for the password %d times, want %d", o.asked, tt.asked)
			}
			if tt.interpreter[0] == "/usr/local/bin/print-prompt" && !strings.HasPrefix(o.logs["stderr"], "up1x-") {
				t.Errorf("stderr %q, want the prompt that the program printed", o.logs["stderr"])
			}
			if strings.Contains(got, rightPassword()) {
				t.Errorf("the password reached the standard input after sudo: %q", got)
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
	// v is a secret input, whose value the kernel gives.
	k.secrets = map[string]string{kept + "/value": value}
	o := k.invokeRoot("Command", "c", "run", map[string]any{
		"argv":   []string{"sh", "-c", `[ "$UP1X_INPUT_V" = ` + value[:5] + `"${UP1X_INPUT_V#?????}" ] && echo started; sleep 2`},
		"inputs": map[string]any{"properties": map[string]any{"v": map[string]any{"x-up1x-sensitive": true}}},
	}, map[string]any{"v": refTo(kept)}, t.TempDir())
	if o.err != nil || seen == 0 {
		t.Errorf("run = %v, sudo seen %d times", o.err, seen)
	}
}

func TestHiddenProcessesKeepThePasswordFromEveryProgram(t *testing.T) {
	if os.Getenv("UP1X_TEST_HIDEPID") == "" {
		t.Skip("needs /proc with hidepid=2, as hack/test/sudo.sh mounts it")
	}
	k := sudoPlugin(t, rightPassword())
	run := func(argv ...string) outcome {
		return k.invokeRoot("Command", "c", "run", map[string]any{"argv": argv}, nil, t.TempDir())
	}
	// Its rule takes no password, and it writes the prompt of sudo itself. id -u
	// takes one.
	for _, argv := range [][]string{{"/usr/local/bin/print-prompt"}, {"/usr/bin/id", "-u"}} {
		o := run(argv...)
		message, _ := o.err["message"].(string)
		if reason(o) != "SudoFailed" || o.asked != 0 || o.logs["stdout"] != "" || !strings.Contains(message, "hidepid") {
			t.Errorf("run %v = %v, asked %d, stdout %q; want SudoFailed that names hidepid, and no password", argv, o.err, o.asked, o.logs["stdout"])
		}
	}
	if o := run("/usr/bin/id", "-un"); o.err != nil || o.logs["stdout"] != "root\n" {
		t.Errorf("a program of a rule with NOPASSWD = %v, logs %v, want it to run", o.err, o.logs)
	}
}

func TestSudoSaysThatItsProgramEndedAtItsTimeoutOnlyWhenItSurelyDid(t *testing.T) {
	for script, want := range map[string]string{
		"echo started; exec sleep 600":                                "Timeout",
		"trap '' TERM; echo started; while :; do sleep 1; done; true": "Cancelled",
	} {
		k := sudoPlugin(t, rightPassword())
		k.onLog = func(stream, _ string) {
			if stream == "stdout" {
				k.send(map[string]any{"jsonrpc": "2.0", "method": "action/cancel", "params": map[string]any{"runToken": "token-under-test", "reason": "Timeout"}})
			}
		}
		if o := k.execRoot("sh", "-c", script); reason(o) != want || ended(o) != (want == "Timeout") || o.logs["stdout"] != "started\n" {
			t.Errorf("%s = %v, logs %v; want %s", script, o.err, o.logs, want)
		}
	}
}

func TestSudoIsStoppedWithItsProgram(t *testing.T) {
	k := sudoPlugin(t, rightPassword())
	// The program ignores SIGTERM and has a child.
	const script = `trap '' TERM; sleep 987 & echo started; wait; wait; sleep 988`
	var cancelled time.Time
	k.onLog = func(stream, _ string) {
		if stream == "stdout" {
			cancelled = time.Now()
			k.send(map[string]any{"jsonrpc": "2.0", "method": "action/cancel", "params": map[string]any{"runToken": "token-under-test", "reason": "stop"}})
		}
	}
	o := k.execRoot("sh", "-c", script)
	// The kernel kills a plugin that has not answered 10s after
	// action/cancel, and the program that runs as root would go on.
	if took := time.Since(cancelled); reason(o) != "Cancelled" || took > 8*time.Second {
		t.Errorf("cancelled run = %v %s after action/cancel, want Cancelled well within 10s", o.err, took)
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
