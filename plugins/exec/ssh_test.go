package exec

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"github.com/up1x/up1x/sdk"
)

// The tests here run the commands for remote Hosts on this machine, with
// a stand-in for ssh that runs its command with /bin/sh, as sshd runs it
// with a POSIX login shell. hack/test/ssh.sh runs them with the real ssh.

// fakeSSH starts the plugin with a stand-in for ssh, which it runs in place
// of the ssh of the system, and one for sudo. The
// stand-in for ssh writes its arguments, one a line, to the file args of
// the folder it returns, and has /bin/sh read the script on its standard
// input, with the folder sys in it, which holds the stand-in for sudo and
// that the user may not write, first among those where the script looks
// for sudo, id and the like, or, when the file dirs is in it, with the
// folders that file names instead. The stand-in for sudo asks for a password when
// the file ask is in that folder, and wants the password in it. What the
// file noise holds comes on standard error first, and what motd holds on standard
// output, as from a file that the login shell reads. With the file noenv its sudo takes no inputs and no mark of an
// agent. Its doas takes no password.
func fakeSSH(t *testing.T) (*kernel, string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("a remote program runs as root here, which privilege user refuses")
	}
	dir := t.TempDir()
	write := func(name, content string) {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write("ssh", `#!/bin/sh
d=${0%/*}
printf '%s\n' "$@" >"$d/args"
for c; do :; done
[ "$c" = "exec /bin/sh" ] || exit 99
[ -e "$d/noise" ] && cat "$d/noise" >&2
[ -e "$d/motd" ] && cat "$d/motd"
s=
while IFS= read -r l; do
	case $l in "for d in "*)
		if [ -e "$d/dirs" ]; then l="for d in $(cat "$d/dirs"); do"; else l="for d in $d/sys ${l#for d in }"; fi ;;
	"own() {"*)
		# The user of the test stands for root where it may not write
		# now, and in this folder and those above it, which it may.
		l="own() { [ \"\$1\" = 0 ] || { [ \"\$1\" = $(/usr/bin/id -u) ] && { [ ! -w \"\$2\" ] || case $(cd -P "$d" && pwd -P)/ in \"\$2\"/*) true;; *) false;; esac; }; }; }" ;;
	esac
	s=$s$l'
'
	[ "$l" = "}" ] && break
done
f=$d/in.$$
mkfifo "$f"
exec 3<&0
{ printf '%s' "$s"; exec cat <&3; } >"$f" &
p=$!
SHELL=/bin/sh /bin/sh <"$f"
r=$?
kill "$p" 2>/dev/null
rm -f "$f"
exit "$r"
`)
	write("sys/sudo", `#!/bin/sh
d=${0%/*}/..
m=$4
shift 6
[ -e "$d/noenv" ] && case $1 in *UP1X_INPUT*|*UP1X_AGENT*)
	echo "sudo: sorry, you are not allowed to set the following environment variables: ${1#*=}" >&2
	exit 1 ;;
esac
case $1 in --preserve-env=*) shift ;; esac
shift
if [ -e "$d/ask" ]; then
	printf 'lecture\n%s' "$m" >&2
	IFS= read -r pw
	if [ "$pw" != "$(cat "$d/ask")" ]; then
		printf 'Sorry, try again.\n%s' "$m" >&2
		IFS= read -r pw
		echo 'sudo: 1 incorrect password attempt' >&2
		exit 1
	fi
fi
exec "$@"
`)
	write("sys/doas", "#!/bin/sh\nshift 4\nexec \"$@\"\n")
	readOnly(t, filepath.Join(dir, "sys"))
	k := startProgram(t, "PATH="+dir+":/usr/bin:/bin:/usr/sbin:/sbin", "HOME="+dir, "LANG=C", "TMPDIR="+t.TempDir(), "UP1X_TEST_FAKE_SSH="+filepath.Join(dir, "ssh"))
	return k, dir
}

// readOnly takes away the right to write dir and the files in it, as for
// a folder of the system, until the test ends.
func readOnly(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		chmodTest(t, filepath.Join(dir, e.Name()), 0o500)
	}
	chmodTest(t, dir, 0o500)
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
}

func chmodTest(t *testing.T, p string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
}

var server = map[string]any{"ssh": map[string]any{"address": "server.example", "user": "deploy", "port": 2222}}

func argsOf(t *testing.T, dir string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "args"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

// awkward are arguments that a shell reads in other ways than as they are.
var awkward = []string{"", " ", "a b", "it's", `"double"`, "$HOME", "$(id)", "`id`", "line\nbreak", `back\\slash\`, "--", "-x", "*", "~", "a'\"'b", "trailing\n"}

func TestRemoteArgumentsArriveAsTheyAre(t *testing.T) {
	k, dir := fakeSSH(t)
	argv := append([]string{"printf", `%s\000`}, awkward...)
	o := k.invoke("Host", "server", "exec", server, map[string]any{"args": argv}, t.TempDir())
	if o.err != nil {
		t.Fatalf("exec = %v, logs %v", o.err, o.logs)
	}
	got := strings.Split(strings.TrimSuffix(o.logs["stdout"], "\x00"), "\x00")
	if !slices.Equal(got, awkward) {
		t.Errorf("the program got %q, want %q", got, awkward)
	}
	args := argsOf(t, dir)
	if args[len(args)-1] != remoteCommand || slices.Contains(args, "it's") {
		t.Errorf("ssh %q: want the fixed command %q alone, after the address", args, remoteCommand)
	}
	for _, want := range []string{"BatchMode=yes", "StrictHostKeyChecking=yes", "UpdateHostKeys=no", "ForwardAgent=no"} {
		if !slices.Contains(args, want) {
			t.Errorf("ssh %q lacks -o %s", args, want)
		}
	}
	i := slices.Index(args, "--")
	if i < 0 || args[i+1] != "server.example" || !slices.Contains(args[:i], "deploy") || !slices.Contains(args[:i], "2222") {
		t.Errorf("ssh %q: want -l deploy -p 2222 before -- server.example", args)
	}
}

func TestRemoteValuesPassOnStandardInputOnly(t *testing.T) {
	k, dir := fakeSSH(t)
	k.hosts, k.secrets = map[string]map[string]any{"server": server}, map[string]string{"gh/value": "hunter2"}
	value := "line 1\nit's \"$HOME\" a=b \\ ` %s %%"
	o := k.invoke("Command", "c", "run", map[string]any{
		"host": "host/server", "script": "printf '%s|%s|%s|' \"$UP1X_INPUT_VERSI\" \"$EXTRA\" \"$TOKEN\"; cat",
		"interpreter": []string{"sh", "-s"}, "env": map[string]any{"EXTRA": "x=y"}, "secrets": secretToken,
	}, map[string]any{"versi": value}, t.TempDir())
	if want := value + "|x=y|hunter2|"; o.err != nil || o.logs["stdout"] != want {
		t.Fatalf("run = %v, stdout %q, want %q", o.err, o.logs["stdout"], want)
	}
	if args := strings.Join(argsOf(t, dir), "\n"); strings.Contains(args, "line 1") || strings.Contains(args, "x=y") || strings.Contains(args, "hunter2") {
		t.Errorf("the arguments of ssh hold a value: %q", args)
	}
	// A Command on a remote Host runs in the home there, not in a folder of
	// the workspace.
	if o := k.invoke("Command", "c", "run", map[string]any{"host": "host/server", "argv": []string{"true"}, "workdir": "sub"}, nil, t.TempDir()); reason(o) != ReasonWorkdirOnRemoteHost {
		t.Errorf("workdir on a remote Host = %v", o.err)
	}
	calls := len(argsOf(t, dir))
	if o := k.invoke("Command", "c", "run", map[string]any{"host": "host/server", "argv": []string{"true"}, "runIn": "caller"}, nil, t.TempDir()); reason(o) != ReasonCallerDirOnRemoteHost || len(argsOf(t, dir)) != calls {
		t.Errorf("runIn: caller on a remote Host = %v, want it refused before ssh runs", o.err)
	}
	// A Host the kernel does not give is not reached.
	if o := k.invoke("Command", "c", "run", map[string]any{"host": "host/other", "argv": []string{"true"}}, nil, t.TempDir()); reason(o) != "ObjectNotReferenced" {
		t.Errorf("a Host the kernel refuses = %v", o.err)
	}
}

func TestRemoteSudoGetsThePasswordOnlyWhenItAsks(t *testing.T) {
	const password = "pw-7731"
	script := "first line\nsecond line\n"
	for name, tc := range map[string]struct {
		ask      bool
		password string
		asked    int
		reason   string
	}{
		"sudo asks":                    {true, password, 1, ""},
		"sudo takes no password":       {false, password, 0, ""},
		"sudo asks for none given":     {true, "", 0, "SudoPasswordRequired"},
		"sudo refuses the password":    {true, "wrong", 1, "SudoPasswordWrong"},
		"sudo needs none, none is had": {false, "", 0, ""},
	} {
		t.Run(name, func(t *testing.T) {
			k, dir := fakeSSH(t)
			if tc.ask {
				if err := os.WriteFile(filepath.Join(dir, "ask"), []byte(password), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			k.password, k.hosts = tc.password, map[string]map[string]any{"server": server}
			o := k.invokeRoot("Command", "c", "run", map[string]any{"host": "host/server", "script": script, "interpreter": []string{"cat"}, "privileged": true}, nil, t.TempDir())
			if reason(o) != tc.reason || o.asked != tc.asked {
				t.Fatalf("run = %v, asked %d times, want %q and %d", o.err, o.asked, tc.reason, tc.asked)
			}
			if tc.reason != "" {
				if o.logs["stdout"] != "" || o.accepted != 0 {
					t.Errorf("the program ran: %q, accepted %d", o.logs["stdout"], o.accepted)
				}
				return
			}
			if o.logs["stdout"] != script || o.accepted != tc.asked {
				t.Errorf("stdout %q, accepted %d", o.logs["stdout"], o.accepted)
			}
			if strings.Contains(strings.Join(argsOf(t, dir), "\n"), password) {
				t.Error("the arguments of ssh hold the password")
			}
		})
	}
}

func TestRemoteSudoJudgesTheVariablesOfTheRun(t *testing.T) {
	k, dir := fakeSSH(t)
	k.hosts = map[string]map[string]any{"server": server}
	value := "line 1\nit's \"$HOME\" $(id) \\ %s"
	spec := map[string]any{
		"host": "host/server", "script": "printf '%s|%s|' \"$UP1X_INPUT_VERSI\" \"$l$n$s$v$r$w\"; cat",
		"interpreter": []string{"sh", "-s"}, "privileged": true, "env": map[string]any{"l": "1", "n": "2", "s": "3", "v": "4", "r": "5", "w": "6"},
	}
	run := func(inputs map[string]any) outcome {
		return k.invokeRoot("Command", "c", "run", spec, inputs, t.TempDir())
	}
	if o := run(map[string]any{"versi": value}); o.err != nil || o.logs["stdout"] != value+"|123456|" {
		t.Errorf("run = %v, stdout %q, want the value whole", o.err, o.logs["stdout"])
	}
	if args := strings.Join(argsOf(t, dir), "\n"); strings.Contains(args, "line 1") {
		t.Errorf("the arguments of ssh hold a value: %q", args)
	}
	if err := os.WriteFile(filepath.Join(dir, "noenv"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if o := run(map[string]any{"versi": value}); reason(o) != "SudoEnvDenied" || o.logs["stdout"] != "" {
		t.Errorf("run under a sudo that takes no variables = %v, stdout %q", o.err, o.logs["stdout"])
	}
	if o := run(nil); o.err != nil || o.logs["stdout"] != "|123456|" {
		t.Errorf("run without inputs = %v, stdout %q, want it to run", o.err, o.logs["stdout"])
	}
}

func TestARemoteProgramThatPrintsThePromptOfSudoIsNotGivenThePassword(t *testing.T) {
	k, dir := fakeSSH(t)
	k.password, k.hosts = "pw-9917", map[string]map[string]any{"server": server}
	// The stand-in for sudo gives it the prompt, which sudo takes as an
	// argument that every user can read.
	b, err := os.ReadFile(filepath.Join(dir, "sys", "sudo"))
	if err != nil {
		t.Fatal(err)
	}
	chmodTest(t, filepath.Join(dir, "sys"), 0o700)
	chmodTest(t, filepath.Join(dir, "sys", "sudo"), 0o700)
	leaky := strings.Replace(string(b), "\nexec \"$@\"", "\nM=$m exec \"$@\"", 1)
	if err := os.WriteFile(filepath.Join(dir, "sys", "sudo"), []byte(leaky), 0o700); err != nil {
		t.Fatal(err)
	}
	readOnly(t, filepath.Join(dir, "sys"))
	o := k.invokeRoot("Command", "c", "run", map[string]any{
		"host": "host/server", "script": "first line\n", "interpreter": []string{"sh", "-c", `printf '%s' "$M" >&2; cat`}, "privileged": true,
	}, nil, t.TempDir())
	if o.err != nil || o.asked != 0 || o.logs["stdout"] != "first line\n" || !strings.Contains(o.logs["stderr"], "up1x-") {
		t.Errorf("run = %v, asked %d, logs %q; want the prompt in the log and no password", o.err, o.asked, o.logs)
	}
}

func TestRemoteProgramIsLookedForWithTheVariablesOfTheRun(t *testing.T) {
	k, _ := fakeSSH(t)
	k.hosts = map[string]map[string]any{"server": server}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "only-here"), []byte("#!/bin/sh\necho ran\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		argv   []string
		env    map[string]any
		reason string
		stdout string
	}{
		"a program in the PATH of the Command":   {[]string{"only-here"}, map[string]any{"PATH": bin + ":/usr/bin:/bin"}, "", "ran\n"},
		"a program only in the PATH of the user": {[]string{"id"}, map[string]any{"PATH": "/nonexistent"}, "StartFailed", ""},
		// The script keeps its own words where variables cannot change them.
		"variables named as those of the script": {[]string{"sh", "-c", `echo "$l $n $s $v"`}, map[string]any{"s": "/bin/echo", "n": "x", "l": "y", "v": "z"}, "", "y x /bin/echo z\n"},
	} {
		o := k.invoke("Command", "c", "run", map[string]any{"host": "host/server", "argv": tc.argv, "env": tc.env}, nil, t.TempDir())
		if reason(o) != tc.reason || o.logs["stdout"] != tc.stdout {
			t.Errorf("%s: run = %v, stdout %q", name, o.err, o.logs["stdout"])
		}
	}
}

func TestRemoteToolsComeFromFixedFoldersOnly(t *testing.T) {
	k, dir := fakeSSH(t)
	// The PATH of the account, which a Run may have changed, comes first
	// with tools that note that they ran, and so does a fixed folder that
	// the account may write, with the same tools; the other fixed folder
	// has an id, a uname that says Linux and a setpriv that marks what it
	// runs.
	for _, name := range []string{"id", "uname", "setpriv"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\necho \"$0\" >>\"${0%/*}/planted\"\necho 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	tools := map[string]string{
		"id":      "#!/bin/sh\nexec /usr/bin/id \"$@\"\n",
		"uname":   "#!/bin/sh\necho Linux\n",
		"setpriv": "#!/bin/sh\n[ \"$1 $2\" = \"--no-new-privs --\" ] || exit 97\nshift 2\nNNP=fixed exec \"$@\"\n",
	}
	for name, tc := range map[string]struct {
		missing, reason, stdout string
	}{
		"all there":  {"", "", "fixed"},
		"no setpriv": {"setpriv", ReasonSetprivNotFound, ""},
		"no id":      {"id", ReasonRemoteToolNotFound, ""},
		"no uname":   {"uname", ReasonRemoteToolNotFound, ""},
	} {
		fixed := t.TempDir()
		for tool, content := range tools {
			if tool != tc.missing {
				if err := os.WriteFile(filepath.Join(fixed, tool), []byte(content), 0o700); err != nil {
					t.Fatal(err)
				}
			}
		}
		readOnly(t, fixed)
		// The folder that the account may write comes first, with the
		// tools that note they ran; they are passed over.
		if err := os.WriteFile(filepath.Join(dir, "dirs"), []byte(dir+" "+fixed), 0o600); err != nil {
			t.Fatal(err)
		}
		o := k.invoke("Host", "server", "exec", server, map[string]any{"args": []string{"sh", "-c", `printf %s "$NNP"`}}, t.TempDir())
		if reason(o) != tc.reason || o.logs["stdout"] != tc.stdout {
			t.Errorf("%s: exec = %v, stdout %q", name, o.err, o.logs["stdout"])
		}
		if tc.missing != "" && !strings.Contains(o.err["message"].(string), tc.missing) {
			t.Errorf("%s: the message does not name %s: %v", name, tc.missing, o.err)
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, "planted")); err == nil {
		t.Errorf("a tool in the PATH of the account ran: %q", b)
	}
}

func TestRemoteDoasTakesNoVariables(t *testing.T) {
	k, dir := fakeSSH(t)
	k.hosts = map[string]map[string]any{"server": {"ssh": server["ssh"], "become": map[string]any{"method": "doas", "nopasswd": true}}}
	o := k.invokeRoot("Command", "c", "run", map[string]any{"host": "host/server", "argv": []string{"true"}, "privileged": true}, map[string]any{"v": "x"}, t.TempDir())
	if reason(o) != "SudoEnvDenied" || !strings.Contains(o.err["message"].(string), "UP1X_INPUT_V") {
		t.Errorf("doas with a variable = %v", o.err)
	}
	if _, err := os.Stat(filepath.Join(dir, "args")); err == nil {
		t.Error("ssh ran")
	}
}

func TestAProgramFromAnAgentIsMarkedOnARemoteHostToo(t *testing.T) {
	k, dir := fakeSSH(t)
	sudo, doas := map[string]any{"ssh": server["ssh"]}, map[string]any{"ssh": server["ssh"], "become": map[string]any{"method": "doas", "nopasswd": true}}
	run := func(privilege string, host, env, inputs map[string]any) outcome {
		t.Helper()
		k.hosts = map[string]map[string]any{"server": host}
		return k.invokeFor(privilege, "Command", "c", "run", map[string]any{"host": "host/server", "argv": printMark, "privileged": privilege == "root", "env": env}, inputs, t.TempDir())
	}
	for privilege, host := range map[string]map[string]any{"user": sudo, "root": sudo} {
		if o := run(privilege, host, map[string]any{"UP1X_AGENT": "0"}, nil); o.err != nil || o.logs["stdout"] != "1 1\n" {
			t.Errorf("privilege %s: it sees %q (%v), want the mark once", privilege, o.logs["stdout"], o.err)
		}
	}
	// What raises the privileges and takes no variables runs it without the mark, but not
	// without another variable.
	if err := os.WriteFile(filepath.Join(dir, "noenv"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, host := range map[string]map[string]any{"sudo without SETENV": sudo, "doas": doas} {
		if o := run("root", host, nil, nil); o.err != nil || o.logs["stdout"] != " 0\n" {
			t.Errorf("%s: it sees %q (%v), want it to run without the mark", name, o.logs["stdout"], o.err)
		}
		if o := run("root", host, nil, map[string]any{"v": "x"}); reason(o) != "SudoEnvDenied" || o.logs["stdout"] != "" {
			t.Errorf("%s with an input: %v, stdout %q, want SudoEnvDenied", name, o.err, o.logs["stdout"])
		}
	}
}

func TestRemoteNoiseBeforeTheScriptSendsNothing(t *testing.T) {
	const password = "pw-5521"
	k, dir := fakeSSH(t)
	// What a profile might print: a prompt of sudo, and reports, with
	// nonces of their own.
	noise := "[sudo] password for deploy: up1x-AAAAAAAAAAAAAAAAAAAAAAAAAA:\nup1x-AAAAAAAAAAAAAAAAAAAAAAAAAA env\nup1x-AAAAAAAAAAAAAAAAAAAAAAAAAA run\n"
	for name, content := range map[string]string{"noise": noise, "ask": password} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	k.password, k.hosts = password, map[string]map[string]any{"server": server}
	script := "first line\nsecond line\n"
	o := k.invokeRoot("Command", "c", "run", map[string]any{"host": "host/server", "script": script, "interpreter": []string{"cat"}, "privileged": true}, nil, t.TempDir())
	if o.err != nil || o.asked != 1 || o.logs["stdout"] != script {
		t.Errorf("run = %v, asked %d, stdout %q", o.err, o.asked, o.logs["stdout"])
	}
	if !strings.Contains(o.logs["stderr"], "up1x-AAAAAAAAAAAAAAAAAAAAAAAAAA run") {
		t.Errorf("the noise is not in the log as it is: %q", o.logs["stderr"])
	}
}

func TestARemoteProgramThatRunsOutOfTimeIsNotSaidToHaveEnded(t *testing.T) {
	t.Parallel()
	k, _ := fakeSSH(t)
	p := invokeParams("Host", "server", "exec", server, map[string]any{"args": []string{"sh", "-c", "echo started; exec sleep 600"}}, t.TempDir())
	p["deadline"] = time.Now().Add(5 * time.Second).UTC().Format(time.RFC3339)
	_, o := k.call("action/invoke", p)
	if reason(o) != "Cancelled" || ended(o) || !strings.Contains(o.logs["stderr"], "may still run") {
		t.Errorf("exec = %v, logs %v; want Cancelled, without a word that it ended", o.err, o.logs)
	}
}

func hostObject(name string, spec map[string]any) sdk.Object {
	return sdk.Object{APIVersion: hostAPIVersion, Kind: kindHost, Metadata: map[string]any{"name": name}, Spec: spec}
}

func TestADoasHostWithoutNopassRunsNothing(t *testing.T) {
	k, dir := fakeSSH(t)
	for name, become := range map[string]map[string]any{
		"without nopasswd":  {"method": "doas"},
		"with a password":   {"method": "doas", "nopasswd": true, "password": map[string]any{"secret": "s", "key": "value"}},
		"nopasswd is false": {"method": "doas", "nopasswd": false},
	} {
		spec := map[string]any{"ssh": server["ssh"], "become": become}
		k.password = "x"
		if o := k.invokeRoot("Host", "server", "exec-root", spec, map[string]any{"args": []string{"id", "-u"}}, t.TempDir()); reason(o) != "InvalidHost" || !strings.Contains(o.err["message"].(string), "nopass") {
			t.Errorf("%s: exec-root = %v", name, o.err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "args")); err == nil {
		t.Error("ssh ran")
	}
}

func TestHostOptionsCannotBecomeOptionsOfSSH(t *testing.T) {
	t.Parallel()
	for name, spec := range map[string]map[string]any{
		"an address like an option": {"address": "-oProxyCommand=touch /tmp/x"},
		"an option in the address":  {"address": "host -oProxyCommand=x"},
		"an address with a newline": {"address": "host\nx"},
		"an empty address":          {"address": ""},
		"a user like an option":     {"address": "host", "user": "-oProxyCommand=x"},
		"a user with a space":       {"address": "host", "user": "a b"},
	} {
		_, err := hostOf(hostObject("server", map[string]any{"ssh": spec}))
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	h, err := hostOf(hostObject("server", map[string]any{"ssh": map[string]any{"address": "fe80::1%eth0", "user": "ubuntu"}}))
	if err != nil {
		t.Fatal(err)
	}
	args := h.sshArgs(nil, "cmd")
	if i := slices.Index(args, "--"); i != len(args)-3 || args[i+1] != "fe80::1%eth0" {
		t.Errorf("ssh %q: the address must follow --", args)
	}
}

func TestTheIdentityIsServedFromMemoryToItsUserAlone(t *testing.T) {
	t.Parallel()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(key, "")
	if err != nil {
		t.Fatal(err)
	}
	a, err := serveIdentity(t.Context(), string(pem.EncodeToMemory(block)))
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]os.FileMode{a.dir: 0o700, a.socket: 0o600} {
		if st, err := os.Stat(path); err != nil || st.Mode().Perm() != want {
			t.Errorf("%s: %v %v, want mode %v", path, st.Mode(), err, want)
		}
	}
	// No file of the folder holds the private key.
	files, _ := os.ReadDir(a.dir)
	for _, f := range files {
		if b, _ := os.ReadFile(filepath.Join(a.dir, f.Name())); bytes.Contains(b, []byte("PRIVATE KEY")) {
			t.Errorf("%s holds the private key", f.Name())
		}
	}
	var d net.Dialer
	c, err := d.DialContext(t.Context(), "unix", a.socket)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := agent.NewClient(c).List()
	if err != nil || len(keys) != 1 {
		t.Errorf("keys of the agent = %v, %v", keys, err)
	}
	_ = c.Close()
	a.Stop()
	if _, err := os.Stat(a.dir); err == nil {
		t.Error("the folder of the agent is left")
	}
	if _, err := serveIdentity(t.Context(), "not a key"); err == nil {
		t.Error("a value that is no key was served")
	}
}

func TestTheReaderOfVariablesKeepsEveryByte(t *testing.T) {
	t.Parallel()
	env := map[string]string{"A": "", "B": "line\nbreak\n", "C": `\101 %s %% $x '"`, "D": "é ünïcödé", "E": "trailing\n\n"}
	block, err := envBlock(env)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(context.Background(), "/bin/sh", "-c", scriptVars+scriptRun, "up1x", "nonce", "",
		"/bin/sh", "-c", `printf '%s\0' "$A" "$B" "$C" "$D" "$E"; cat`)
	cmd.Stdin = strings.NewReader(block + "rest of input")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	want := "\x00line\nbreak\n\x00\\101 %s %% $x '\"\x00é ünïcödé\x00trailing\n\n\x00rest of input"
	if string(out) != want {
		t.Errorf("got %q, want %q", out, want)
	}
	if _, err := envBlock(map[string]string{"A-B": "x"}); err == nil {
		t.Error("a name a shell cannot export was taken")
	}
}

func FuzzQuotedWordsReadBackAsTheyAre(f *testing.F) {
	for _, a := range awkward {
		f.Add(a, "x")
	}
	f.Fuzz(func(t *testing.T, a, b string) {
		if strings.ContainsRune(a, 0) || strings.ContainsRune(b, 0) {
			t.Skip()
		}
		script := "set -- " + words([]string{a, b}) + `; printf '%s\0' "$@"`
		out, err := exec.CommandContext(context.Background(), "/bin/sh", "-c", script).Output()
		if err != nil {
			t.Fatal(err)
		}
		if want := a + "\x00" + b + "\x00"; string(out) != want {
			t.Errorf("%q read back as %q", []string{a, b}, out)
		}
	})
}
