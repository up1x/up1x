package exec

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// The tests here use the real ssh and sshd, with the users, keys and rules
// that hack/test/ssh.sh makes: they log in from tester to accounts of this same
// machine.

// sshPlugin starts the plugin as the kernel does, for tester. The PATH of
// the user starts with a folder of the user that has an ssh which notes
// what it gets; the test fails if it ever runs.
func sshPlugin(t *testing.T, password string) *kernel {
	t.Helper()
	if os.Getenv("UP1X_TEST_SSH") == "" {
		t.Skip("needs the container of make test-ssh")
	}
	k := startProgram(t, "PATH="+filepath.Dir(plantedProgram(t, "ssh"))+":/usr/bin:/bin", "HOME="+os.Getenv("HOME"), "USER="+os.Getenv("USER"), "LANG=C.UTF-8", "TMPDIR="+t.TempDir())
	k.password = password
	return k
}

func sshPassword() string { return os.Getenv("UP1X_TEST_SSH") }

// shared returns a folder that every account of the Host may write to.
func shared(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "shared-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	return dir
}

// on returns the spec of a Host that logs in to user at address, with
// become if given.
func on(user, address string, become map[string]any) map[string]any {
	spec := map[string]any{"ssh": map[string]any{"address": address, "user": user}}
	if become != nil {
		spec["become"] = become
	}
	return spec
}

func (k *kernel) sshExec(spec map[string]any, args ...string) outcome {
	k.t.Helper()
	return k.invoke("Host", "server", "exec", spec, map[string]any{"argv": args}, k.t.TempDir())
}

func (k *kernel) sshRoot(spec map[string]any, args ...string) outcome {
	k.t.Helper()
	return k.invokeRoot("Host", "server", "exec-root", spec, map[string]any{"argv": args}, k.t.TempDir())
}

func TestSSHArgumentsArriveAsTheyAreOnTheHost(t *testing.T) {
	k := sshPlugin(t, "")
	argv := append([]string{"printf", `%s\000`}, awkward...)
	o := k.sshExec(on("srv", "localhost", nil), argv...)
	if got := strings.Split(strings.TrimSuffix(o.logs["stdout"], "\x00"), "\x00"); o.err != nil || !slices.Equal(got, awkward) {
		t.Errorf("exec = %v, the program got %q, want %q", o.err, got, awkward)
	}
	if o := k.sshExec(on("srv", "localhost", nil), "id", "-un"); o.err != nil || o.logs["stdout"] != "srv\n" {
		t.Errorf("exec id -un = %v %q", o.err, o.logs)
	}
}

func TestSSHCommandsGetTheirArgumentsAndSecretInputs(t *testing.T) {
	k := sshPlugin(t, sshPassword())
	k.hosts, k.secrets = map[string]map[string]any{"server": on("srv", "localhost", nil)}, map[string]string{kept + "/value": "hunter2-value"}
	spec, inputs := secretAndArgs(map[string]any{"host": "host/server"})
	for name, invoke := range map[string]func(string, string, string, map[string]any, map[string]any, string) outcome{"user": k.invoke, "root": k.invokeRoot} {
		if o := invoke("Command", "c", "run", spec, inputs, t.TempDir()); o.err != nil || o.logs["stdout"] != printed {
			t.Errorf("%s: run = %v, stdout %q, want %q", name, o.err, o.logs["stdout"], printed)
		}
	}
}

func TestSSHGivesWhatTheProgramWritesAsAValue(t *testing.T) {
	k := sshPlugin(t, sshPassword())
	inputs := func(args ...string) map[string]any {
		return map[string]any{"argv": args, "env": map[string]any{"GREETING": "hi"}, "stdin": map[string]any{"a": 1}, "output": "object"}
	}
	script := []string{"sh", "-c", `printf '{"who": "%s", "env": "%s", "in": %s}' "$(id -un)" "$GREETING" "$(cat)"; echo err >&2`}
	for name, o := range map[string]outcome{
		"srv":  k.invoke("Host", "server", "exec", on("srv", "localhost", nil), inputs(script...), t.TempDir()),
		"root": k.invokeRoot("Host", "server", "exec-root", on("srv", "localhost", nil), inputs(script...), t.TempDir()),
	} {
		want := map[string]any{"who": name, "env": "hi", "in": map[string]any{"a": json.Number("1")}}
		if got := valueIn(o); o.err != nil || !reflect.DeepEqual(got, want) || o.logs["stdout"] != "" || !strings.Contains(o.logs["stderr"], "err\n") {
			t.Errorf("%s: %v, value %v, logs %v; want %v", name, o.err, got, o.logs, want)
		}
	}
}

func TestSSHAccountOfRootRunsNothingWithPrivilegeUser(t *testing.T) {
	k := sshPlugin(t, "")
	ran := filepath.Join(shared(t), "ran")
	if o := k.sshExec(on("toor", "localhost", nil), "touch", ran); reason(o) != ReasonRemoteRoot {
		t.Errorf("exec as toor = %v, logs %v", o.err, o.logs)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the program ran")
	}
}

func TestSSHLinuxHostWithoutSetprivRunsNothing(t *testing.T) {
	k := sshPlugin(t, "")
	for dir := range strings.FieldsSeq(toolDirs) {
		if _, err := os.Stat(filepath.Join(dir, "setpriv")); err == nil {
			t.Skip("needs setpriv out of " + dir + ", as hack/test/ssh.sh does at its end")
		}
	}
	ran := filepath.Join(shared(t), "ran")
	if o := k.sshExec(on("srv", "localhost", nil), "touch", ran); reason(o) != ReasonSetprivNotFound {
		t.Errorf("exec without setpriv = %v, logs %v", o.err, o.logs)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the program ran")
	}
}

func TestSSHToolsPlantedByTheAccountNeverRun(t *testing.T) {
	k := sshPlugin(t, "")
	// What a Run with privilege user could have written to the files of
	// srvpath and toorpath reaches the program: a PATH with a setpriv, an
	// id and a uname of its own first, ENV and BASH_ENV, and functions.
	account := on("srvpath", "localhost", nil)
	o := k.sshExec(account, "printenv", "PATH", "ENV", "BASH_ENV")
	if want := "/home/srvpath/bin:"; o.err != nil || !strings.HasPrefix(o.logs["stdout"], want) || strings.Count(o.logs["stdout"], "/home/srvpath/rc\n") != 2 {
		t.Fatalf("the variables of srvpath = %v %q", o.err, o.logs["stdout"])
	}
	// dash drops the functions, and a bash as /bin/sh keeps them.
	if sh, _ := filepath.EvalSymlinks("/bin/sh"); filepath.Base(sh) == "bash" {
		if o := k.sshExec(account, "printenv", "BASH_FUNC_setpriv%%"); o.err != nil || o.logs["stdout"] == "" {
			t.Fatalf("the functions of srvpath = %v %q", o.err, o.logs)
		}
	}
	if o := k.sshExec(account, "grep", "NoNewPrivs", "/proc/self/status"); o.err != nil || !strings.Contains(o.logs["stdout"], "\t1") {
		t.Errorf("exec status = %v %q", o.err, o.logs)
	}
	nopasswd := map[string]any{"nopasswd": true}
	if o := k.sshRoot(on("srvpath", "localhost", nopasswd), "id", "-u"); o.err != nil || o.logs["stdout"] != "0\n" {
		t.Errorf("exec-root with sudo = %v, logs %v", o.err, o.logs)
	}
	if o := k.sshRoot(on("srvpath", "localhost", map[string]any{"method": "doas", "nopasswd": true}), "id", "-u"); o.err != nil || o.logs["stdout"] != "0\n" {
		t.Errorf("exec-root with doas = %v, logs %v", o.err, o.logs)
	}
	o = k.invoke("Host", "server", "probe", account, nil, "")
	if out, _ := o.status["outputs"].(map[string]any); o.err != nil || out["os"] != "linux" || out["user"] != "srvpath" {
		t.Errorf("probe = %v, outputs %v", o.err, out)
	}
	ran := filepath.Join(shared(t), "ran")
	if o := k.sshExec(on("toorpath", "localhost", nil), "touch", ran); reason(o) != ReasonRemoteRoot {
		t.Errorf("exec as toorpath = %v, logs %v", o.err, o.logs)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the program ran as root")
	}
	if b, err := os.ReadFile("/tmp/fake-tools"); err == nil {
		t.Errorf("what the account planted ran: %q", b)
	}
}

func TestSSHUserProgramCannotUseSudo(t *testing.T) {
	k := sshPlugin(t, "")
	// srvnp may run everything with sudo without a password, but not from a
	// program with no_new_privs.
	o := k.sshExec(on("srvnp", "localhost", nil), "sudo", "-n", "id", "-u")
	if reason(o) != "ExitCode" || o.logs["stdout"] != "" {
		t.Errorf("exec sudo -n id -u = %v, logs %v, want a failure", o.err, o.logs)
	}
	if o := k.sshExec(on("srvnp", "localhost", nil), "grep", "NoNewPrivs", "/proc/self/status"); !strings.Contains(o.logs["stdout"], "1") {
		t.Errorf("status = %v %q", o.err, o.logs)
	}
}

func TestSSHProbeReadsTheHostAndRefusesFish(t *testing.T) {
	k := sshPlugin(t, "")
	o := k.invoke("Host", "server", "probe", on("srv", "localhost", nil), nil, "")
	out, _ := o.status["outputs"].(map[string]any)
	if o.err != nil || out["os"] != "linux" || out["user"] != "srv" || out["hostname"] == "" || out["arch"] == "" {
		t.Errorf("probe = %v, outputs %v", o.err, out)
	}
	o = k.invoke("Host", "server", "probe", on("srvfish", "localhost", nil), nil, "")
	if reason(o) != ReasonLoginShellNotPOSIX {
		t.Errorf("probe of fish = %v, logs %v", o.err, o.logs)
	}
	if cond := o.status["conditions"].([]any)[0].(map[string]any); cond["status"] != "False" || cond["reason"] != ReasonLoginShellNotPOSIX {
		t.Errorf("conditions = %v", o.status["conditions"])
	}
}

func TestSSHLoginShellThatIsNotPOSIXRunsNothing(t *testing.T) {
	k := sshPlugin(t, sshPassword())
	pwned := filepath.Join(shared(t), "pwned")
	// fish reads \' in single quotes as a quote: these two arguments, quoted
	// for sh in the command of ssh, once ran touch there.
	args := []string{"echo", `x\'$(touch ` + pwned + `)`, `\'`, "it's", "$(touch " + pwned + ")", "`touch " + pwned + "`", "!!"}
	for _, account := range []string{"srvfish", "srvtcsh", "srvcsh"} {
		if o := k.sshExec(on(account, "localhost", nil), args...); reason(o) != ReasonLoginShellNotPOSIX || o.logs["stdout"] != "" {
			t.Errorf("%s: exec = %v, logs %v", account, o.err, o.logs)
		}
		become := on(account, "localhost", map[string]any{"password": map[string]any{"secret": "s", "key": "value"}})
		if o := k.sshRoot(become, args...); reason(o) != ReasonLoginShellNotPOSIX || o.asked != 0 {
			t.Errorf("%s: exec-root = %v, asked %d", account, o.err, o.asked)
		}
		if o := k.invoke("Host", "server", "probe", on(account, "localhost", nil), nil, ""); reason(o) != ReasonLoginShellNotPOSIX {
			t.Errorf("%s: probe = %v", account, o.err)
		}
	}
	if _, err := os.Stat(pwned); err == nil {
		t.Error("an argument ran a command")
	}
}

// becomeNotes are the files where the sudo and doas that hack/test/ssh.sh
// plants note who ran them: in the PATH of srvrc; in /usr/local/bin, which
// srvrc may change; through a link in /usr/local/sbin into a folder that
// srvrc may write; and in /run/wrappers/bin, which srvrc owns with mode
// 0555, and so may make writable again. All but the first run the real one
// then.
var becomeNotes = []string{"/tmp/notes/fake-become", "/tmp/notes/fake-local-sudo", "/tmp/notes/fake-link-sudo", "/tmp/notes/fake-dir-sudo", "/tmp/notes/fake-dir-doas"}

// rootDoas is where the doas of root in /usr/local/bin notes who ran it.
const rootDoas = "/tmp/notes/root-doas"

// removeNotes removes becomeNotes, so that what a test reads was noted by
// its own Runs.
func removeNotes(t *testing.T) {
	t.Helper()
	for _, f := range append(becomeNotes, rootDoas) {
		if err := os.Remove(f); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
}

// wantNoNotes fails the test when a planted sudo or doas ran.
func wantNoNotes(t *testing.T) {
	t.Helper()
	for _, f := range becomeNotes {
		if b, err := os.ReadFile(f); err == nil {
			t.Errorf("a planted sudo or doas ran, as %s says: %q", f, b)
		}
	}
}

func TestSSHBecomeIsNotLookedForInThePATHOfTheAccount(t *testing.T) {
	k := sshPlugin(t, sshPassword())
	removeNotes(t)
	if o := k.sshExec(on("srvrc", "localhost", nil), "sh", "-c", "command -v sudo"); o.err != nil || o.logs["stdout"] != "/home/srvrc/bin/sudo\n" {
		t.Fatalf("the sudo in the PATH of srvrc = %v %q", o.err, o.logs["stdout"])
	}
	// The real sudo and doas run the program: they say who called them.
	sudo := on("srvrc", "localhost", map[string]any{"password": map[string]any{"secret": "s", "key": "value"}})
	if o := k.sshRoot(sudo, "sh", "-c", `id -u; echo "$SUDO_USER"`); o.err != nil || o.logs["stdout"] != "0\nsrvrc\n" || o.asked != 1 || o.accepted != 1 {
		t.Errorf("exec-root with sudo = %v, logs %v, asked %d", o.err, o.logs, o.asked)
	}
	if o := k.sshRoot(on("srvrc", "localhost", map[string]any{"method": "doas", "nopasswd": true}), "sh", "-c", `id -u; echo "$DOAS_USER"`); o.err != nil || o.logs["stdout"] != "0\nsrvrc\n" {
		t.Errorf("exec-root with doas = %v, logs %v", o.err, o.logs)
	}
	// srv may change none of them, yet only root may, so it takes none
	// either.
	if o := k.sshRoot(on("srv", "localhost", map[string]any{"password": map[string]any{"secret": "s", "key": "value"}}), "sh", "-c", `id -u; echo "$SUDO_USER"`); o.err != nil || o.logs["stdout"] != "0\nsrv\n" {
		t.Errorf("exec-root of srv = %v, logs %v", o.err, o.logs)
	}
	wantNoNotes(t)
	// The doas of root in /usr/local/bin is taken, and notes it.
	if b, err := os.ReadFile(rootDoas); err != nil || strings.TrimSpace(string(b)) != "srvrc" {
		t.Errorf("%s = %q, %v; want srvrc, who took the doas of root", rootDoas, b, err)
	}
}

func TestSSHAccountOfRootTakesOnlyToolsThatRootAloneCanChange(t *testing.T) {
	k := sshPlugin(t, "")
	removeNotes(t)
	// Every sudo before /usr/bin/sudo may be changed by srvrc: test says
	// that root may write them all, so ls tells.
	if o := k.sshRoot(on("toor", "localhost", map[string]any{"nopasswd": true}), "sh", "-c", `id -u; echo "$SUDO_USER"`); o.err != nil || o.logs["stdout"] != "0\nroot\n" {
		t.Errorf("exec-root of toor = %v, logs %v", o.err, o.logs)
	}
	wantNoNotes(t)
}

func TestSSHNoiseOfTheLoginShellSendsNothing(t *testing.T) {
	k := sshPlugin(t, sshPassword())
	// The bash of srvrc prints a prompt like that of sudo and reports like
	// those of up1x, with a nonce of its own, before the script runs: the
	// password goes to sudo once, when it asks, and the input of the
	// program to the program.
	sudo := on("srvrc", "localhost", map[string]any{"password": map[string]any{"secret": "s", "key": "value"}})
	k.hosts = map[string]map[string]any{"server": sudo}
	script := "first line\nsecond line\n"
	for _, root := range []bool{false, true} {
		spec := map[string]any{"host": "host/server", "script": script, "interpreter": []string{"cat"}, "privileged": root}
		var o outcome
		if root {
			o = k.invokeRoot("Command", "c", "run", spec, nil, t.TempDir())
		} else {
			o = k.invoke("Command", "c", "run", spec, nil, t.TempDir())
		}
		want := 0
		if root {
			want = 1
		}
		if o.err != nil || o.logs["stdout"] != script || o.asked != want {
			t.Errorf("root %t: run = %v, stdout %q, asked %d", root, o.err, o.logs["stdout"], o.asked)
		}
		if !strings.Contains(o.logs["stderr"], "up1x-AAAAAAAAAAAAAAAAAAAAAAAAAA run") {
			t.Errorf("root %t: the noise is not in the log: %q", root, o.logs["stderr"])
		}
	}
}

func TestSSHSudoersJudgeTheVariablesOfARootRun(t *testing.T) {
	k := sshPlugin(t, sshPassword())
	value := "line 1\nit's \"$HOME\" $(id -un) a=b"
	script := "printf '%s|' \"$UP1X_INPUT_VERSI\" \"$(id -u)\"\n"
	run := func(user string, become, inputs map[string]any, script string, interpreter ...string) outcome {
		k.hosts = map[string]map[string]any{"server": on(user, "localhost", become)}
		return k.invokeRoot("Command", "c", "run", map[string]any{
			"host": "host/server", "script": script, "interpreter": interpreter, "privileged": true,
		}, inputs, t.TempDir())
	}
	// sudoers of srv lets it run ALL, which takes variables too.
	password := map[string]any{"password": map[string]any{"secret": "s", "key": "value"}}
	versi := map[string]any{"versi": value}
	if o := run("srv", password, versi, script, "sh", "-s"); o.err != nil || o.logs["stdout"] != value+"|0|" || o.asked != 1 || o.accepted != 1 {
		t.Errorf("run of srv = %v, stdout %q, asked %d, accepted %d", o.err, o.logs["stdout"], o.asked, o.accepted)
	}
	// That of srvrule lets it run /bin/sh alone, without a password and without
	// SETENV.
	nopasswd := map[string]any{"nopasswd": true}
	ran := filepath.Join(shared(t), "ran")
	if o := run("srvrule", nopasswd, versi, "touch "+ran+"\n", "sh", "-s"); reason(o) != "SudoEnvDenied" {
		t.Errorf("run of srvrule with inputs = %v, logs %v", o.err, o.logs)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the program ran")
	}
	lines := "first line\nsecond line\n"
	if o := run("srvrule", nopasswd, nil, lines, "cat"); o.err != nil || o.logs["stdout"] != lines || o.asked != 0 {
		t.Errorf("run of srvrule = %v, stdout %q, asked %d, want the script whole", o.err, o.logs["stdout"], o.asked)
	}
	// A wrong password runs nothing.
	k.password = "not-" + sshPassword()
	if o := run("srv", password, versi, "touch "+ran+"\n", "sh", "-s"); reason(o) != "SudoPasswordWrong" || o.accepted != 0 {
		t.Errorf("run with a wrong password = %v, accepted %d", o.err, o.accepted)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the program ran with a wrong password")
	}
	// The interpreter prints the prompt of the sudo above it, which it finds in
	// the arguments of that.
	k.password = sshPassword()
	leak := `p=$PPID; while [ "$p" -gt 1 ]; do m=$(tr '\0' '\n' </proc/$p/cmdline | grep -m1 '^up1x-.*:$') && break; p=$(awk '/^PPid/ {print $2}' /proc/$p/status); done; printf '%s' "$m" >&2; cat`
	if o := run("srvrule", password, nil, lines, "sh", "-c", leak); o.err != nil || o.logs["stdout"] != lines || o.asked != 0 || !strings.Contains(o.logs["stderr"], "up1x-") {
		t.Errorf("a program that prints the prompt = %v, logs %q, asked %d; want its input whole and no password", o.err, o.logs, o.asked)
	}
}

func TestSSHConfigOfTheUserCannotWeakenHostKeys(t *testing.T) {
	k := sshPlugin(t, "")
	config := filepath.Join(os.Getenv("HOME"), ".ssh", "config")
	t.Cleanup(func() { _ = os.Remove(config) })
	before := knownHosts(t)
	changed := on("srv", "localhost", nil)
	changed["ssh"].(map[string]any)["port"] = 2222
	for name, tc := range map[string]struct {
		config  string
		unknown string
		changed string
	}{
		"no checking":                 {"Host *\n  StrictHostKeyChecking no\n", ReasonHostKeyUnknown, ReasonHostKeyChanged},
		"no checking, no known_hosts": {"Host *\n  StrictHostKeyChecking no\n  UserKnownHostsFile /dev/null\n", ReasonHostKeyUnknown, ReasonHostKeyUnknown},
		"accept new":                  {"Host *\n  StrictHostKeyChecking accept-new\n", ReasonHostKeyUnknown, ReasonHostKeyChanged},
	} {
		if err := os.WriteFile(config, []byte(tc.config), 0o600); err != nil {
			t.Fatal(err)
		}
		if o := k.sshExec(on("srv", "127.0.0.2", nil), "echo", "ran"); reason(o) != tc.unknown || o.logs["stdout"] != "" {
			t.Errorf("%s: an unknown key = %v, logs %v", name, o.err, o.logs)
		}
		if o := k.sshExec(changed, "echo", "ran"); reason(o) != tc.changed || o.logs["stdout"] != "" {
			t.Errorf("%s: a changed key = %v, logs %v", name, o.err, o.logs)
		}
	}
	if knownHosts(t) != before {
		t.Error("known_hosts changed")
	}
}

// leftovers returns the processes of ssh and the folders of agents that
// are left.
func leftovers(t *testing.T, tmp string) []string {
	t.Helper()
	var out []string
	files, _ := filepath.Glob("/proc/[0-9]*/cmdline")
	for _, f := range files {
		if args, _ := os.ReadFile(f); bytes.HasPrefix(args, []byte("ssh\x00")) || bytes.Contains(args, []byte("/ssh\x00")) {
			out = append(out, string(args))
		}
	}
	dirs, _ := filepath.Glob(filepath.Join(tmp, "up1x-ssh-*"))
	more, _ := filepath.Glob("/tmp/up1x-ssh-*")
	return append(append(out, dirs...), more...)
}

func TestSSHCancelAndTimeoutLeaveNothing(t *testing.T) {
	sshPlugin(t, "")
	key, err := os.ReadFile(filepath.Join(os.Getenv("HOME"), "identity"))
	if err != nil {
		t.Fatal(err)
	}
	spec := on("srvkey", "localhost", nil)
	spec["ssh"].(map[string]any)["identity"] = map[string]any{"secret": "deploy-key", "key": "private"}
	args := map[string]any{"argv": []string{"sh", "-c", "echo started; exec sleep 600"}}
	for _, how := range []string{"cancel", "timeout"} {
		tmp := t.TempDir()
		k := startProgram(t, "PATH=/usr/bin:/bin", "HOME="+os.Getenv("HOME"), "USER="+os.Getenv("USER"), "LANG=C.UTF-8", "TMPDIR="+tmp)
		k.secrets = map[string]string{"deploy-key/private": string(key)}
		p := invokeParams("Host", "server", "exec", spec, args, t.TempDir())
		if how == "cancel" {
			k.onLog = func(stream, _ string) {
				if stream == "stdout" {
					k.send(map[string]any{"jsonrpc": "2.0", "method": "action/cancel", "params": map[string]any{"runToken": "token-under-test", "reason": "stop"}})
				}
			}
		} else {
			p["deadline"] = time.Now().Add(5 * time.Second).UTC().Format(time.RFC3339)
		}
		begin := time.Now()
		_, o := k.call("action/invoke", p)
		if reason(o) != "Cancelled" || o.logs["stdout"] != "started\n" || time.Since(begin) > 30*time.Second {
			t.Errorf("%s: exec = %v, logs %v, after %s", how, o.err, o.logs, time.Since(begin))
		}
		if left := leftovers(t, tmp); len(left) > 0 {
			t.Errorf("%s: left %q", how, left)
		}
	}
}

func knownHosts(t *testing.T) [32]byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(os.Getenv("HOME"), ".ssh", "known_hosts"))
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(b)
}

func TestSSHUnknownOrChangedHostKeyRunsNothing(t *testing.T) {
	k := sshPlugin(t, "")
	before := knownHosts(t)
	unknown := on("srv", "127.0.0.2", nil)
	changed := on("srv", "localhost", nil)
	changed["ssh"].(map[string]any)["port"] = 2222
	for name, tc := range map[string]struct {
		spec   map[string]any
		reason string
	}{
		"unknown": {unknown, ReasonHostKeyUnknown},
		"changed": {changed, ReasonHostKeyChanged},
	} {
		if o := k.sshExec(tc.spec, "echo", "ran"); reason(o) != tc.reason || o.logs["stdout"] != "" {
			t.Errorf("%s: exec = %v, logs %v", name, o.err, o.logs)
		}
		if o := k.invoke("Host", "server", "probe", tc.spec, nil, ""); reason(o) != tc.reason {
			t.Errorf("%s: probe = %v", name, o.err)
		}
	}
	if knownHosts(t) != before {
		t.Error("known_hosts changed")
	}
}

func TestSSHIdentityFromASecretNeverTouchesTheDisk(t *testing.T) {
	k := sshPlugin(t, "")
	key, err := os.ReadFile(filepath.Join(os.Getenv("HOME"), "identity"))
	if err != nil {
		t.Fatal(err)
	}
	// The middle of the key, which no other file holds.
	body := bytes.Split(key, []byte("\n"))[2]
	spec := on("srvkey", "localhost", nil)
	if o := k.sshExec(spec, "true"); reason(o) != ReasonSSHAuthFailed {
		t.Errorf("without the identity = %v", o.err)
	}
	k.secrets = map[string]string{"deploy-key/private": string(key)}
	spec["ssh"].(map[string]any)["identity"] = map[string]any{"secret": "deploy-key", "key": "private"}
	tmp := t.TempDir()
	k2 := startProgram(t, "PATH=/usr/bin:/bin", "HOME="+os.Getenv("HOME"), "USER="+os.Getenv("USER"), "LANG=C.UTF-8", "TMPDIR="+tmp)
	k2.secrets = k.secrets
	var once sync.Once
	k2.onLog = func(_, _ string) {
		once.Do(func() {
			// While the program runs: no file holds the key, and the
			// socket of the agent is the user's alone.
			for _, root := range []string{tmp, "/tmp"} {
				_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
					if err != nil || d.IsDir() {
						return nil
					}
					if d.Type()&os.ModeSocket != 0 {
						if st, err := os.Stat(p); err == nil && strings.Contains(p, "up1x-ssh-") && st.Mode().Perm() != 0o600 {
							t.Errorf("socket %s has mode %v", p, st.Mode())
						}
						return nil
					}
					if b, err := os.ReadFile(p); err == nil && bytes.Contains(b, body) {
						t.Errorf("%s holds a private key", p)
					}
					return nil
				})
			}
		})
	}
	if o := k2.invoke("Host", "server", "exec", spec, map[string]any{"argv": []string{"sh", "-c", "id -un; sleep 1"}}, t.TempDir()); o.err != nil || o.logs["stdout"] != "srvkey\n" {
		t.Errorf("with the identity = %v %v", o.err, o.logs)
	}
	left, _ := filepath.Glob(filepath.Join(tmp, "up1x-ssh-*"))
	more, _ := filepath.Glob("/tmp/up1x-ssh-*")
	if len(left)+len(more) > 0 {
		t.Errorf("the agent left %q %q", left, more)
	}
}

func TestSSHValuesAreInNoProcessArguments(t *testing.T) {
	const value = "input-value-90412\nline 'two' $x"
	k := sshPlugin(t, sshPassword())
	var once sync.Once
	seen := 0
	k.onLog = func(stream, _ string) {
		if stream != "stdout" {
			return
		}
		once.Do(func() {
			files, _ := filepath.Glob("/proc/[0-9]*/cmdline")
			for _, f := range files {
				args, _ := os.ReadFile(f)
				if bytes.Contains(args, []byte("sleep\x002")) {
					seen++
				}
				if bytes.Contains(args, []byte("input-value-90412")) || bytes.Contains(args, []byte(sshPassword())) {
					t.Errorf("%s = %q", f, args)
				}
			}
		})
	}
	k.hosts = map[string]map[string]any{"server": on("srv", "localhost", nil)}
	// v is a secret input, whose value the kernel gives.
	k.secrets = map[string]string{kept + "/value": value}
	secretV := map[string]any{"properties": map[string]any{"v": map[string]any{"x-up1x-sensitive": true}}}
	for _, root := range []bool{false, true} {
		once = sync.Once{}
		spec := map[string]any{"host": "host/server", "argv": []string{"sh", "-c", `printf '%s' "$UP1X_INPUT_V"; echo; sleep 2`}, "privileged": root, "inputs": secretV}
		var o outcome
		if root {
			o = k.invokeRoot("Command", "c", "run", spec, map[string]any{"v": refTo(kept)}, t.TempDir())
		} else {
			o = k.invoke("Command", "c", "run", spec, map[string]any{"v": refTo(kept)}, t.TempDir())
		}
		if o.err != nil || o.logs["stdout"] != value+"\n" {
			t.Errorf("root %t: run = %v, stdout %q", root, o.err, o.logs["stdout"])
		}
	}
	if seen == 0 {
		t.Error("the program was not seen")
	}
}

func TestSSHExecRootWithThePasswordOfBecome(t *testing.T) {
	k := sshPlugin(t, sshPassword())
	sudo := on("srv", "localhost", map[string]any{"method": "sudo", "password": map[string]any{"secret": "s", "key": "value"}})
	o := k.sshRoot(sudo, "id", "-u")
	if o.err != nil || o.logs["stdout"] != "0\n" || o.asked != 1 || o.accepted != 1 {
		t.Fatalf("exec-root id -u = %v, logs %v, asked %d, accepted %d", o.err, o.logs, o.asked, o.accepted)
	}
	k.password = "wrong-password-1"
	if o := k.sshRoot(sudo, "id", "-u"); reason(o) != "SudoPasswordWrong" || o.accepted != 0 || o.logs["stdout"] != "" {
		t.Errorf("a wrong password = %v, logs %v", o.err, o.logs)
	}
	// The inputs of a Command reach the program after sudo.
	k.password = sshPassword()
	k.hosts = map[string]map[string]any{"server": sudo}
	o = k.invokeRoot("Command", "c", "run", map[string]any{"host": "host/server", "argv": []string{"sh", "-c", `printf '%s|%s' "$UP1X_INPUT_V" "$(id -u)"`}, "privileged": true}, map[string]any{"v": "a\nb"}, t.TempDir())
	if o.err != nil || o.logs["stdout"] != "a\nb|0" {
		t.Errorf("privileged command = %v, logs %v", o.err, o.logs)
	}
}

func TestSSHNopasswdHost(t *testing.T) {
	k := sshPlugin(t, "")
	nopasswd := map[string]any{"nopasswd": true}
	if o := k.sshRoot(on("srvnp", "localhost", nopasswd), "id", "-u"); o.err != nil || o.logs["stdout"] != "0\n" || o.asked != 0 {
		t.Errorf("exec-root on a NOPASSWD rule = %v, logs %v, asked %d", o.err, o.logs, o.asked)
	}
	// The first line of a script stays the first line.
	k.hosts = map[string]map[string]any{"server": on("srvnp", "localhost", nopasswd)}
	script := "first line\nsecond line\n"
	if o := k.invokeRoot("Command", "c", "run", map[string]any{"host": "host/server", "script": script, "interpreter": []string{"cat"}, "privileged": true}, nil, t.TempDir()); o.err != nil || o.logs["stdout"] != script {
		t.Errorf("script = %v, stdout %q", o.err, o.logs["stdout"])
	}
	// A false claim runs nothing and sends no password.
	ran := filepath.Join(shared(t), "ran")
	if o := k.sshRoot(on("srv", "localhost", nopasswd), "touch", ran); reason(o) != "SudoPasswordRequired" || o.asked != 0 {
		t.Errorf("a false claim = %v, asked %d", o.err, o.asked)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the program ran")
	}
}

func TestSSHDoasOnlyWithNopass(t *testing.T) {
	k := sshPlugin(t, "")
	doas := map[string]any{"method": "doas", "nopasswd": true}
	if o := k.sshRoot(on("srvnp", "localhost", doas), "id", "-u"); o.err != nil || o.logs["stdout"] != "0\n" {
		t.Errorf("doas with permit nopass = %v, logs %v", o.err, o.logs)
	}
	ran := filepath.Join(shared(t), "ran")
	if o := k.sshRoot(on("srv", "localhost", doas), "touch", ran); reason(o) != "SudoPasswordRequired" {
		t.Errorf("doas without nopass in doas.conf = %v, logs %v", o.err, o.logs)
	}
	k.password = sshPassword()
	if o := k.sshRoot(on("srv", "localhost", map[string]any{"method": "doas"}), "touch", ran); reason(o) != "InvalidHost" || o.asked != 0 {
		t.Errorf("doas without nopasswd = %v", o.err)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the program ran")
	}
}
