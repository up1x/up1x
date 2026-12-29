package exec

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/up1x/up1x/sdk"
)

// serveCommand makes the test binary serve as the plugin.
const serveCommand = "__serve"

func TestMain(m *testing.M) {
	// Programs of user actions run through the test binary on Linux, as
	// they do through up1x.
	if len(os.Args) > len(ownArgs) && slices.Equal(os.Args[1:1+len(ownArgs)], ownArgs) {
		os.Exit(Main("test", os.Args[1+len(ownArgs):]))
	}
	if len(os.Args) > 1 && os.Args[1] == serveCommand {
		// The stand-in for ssh of fakeSSH, which no plugin outside the
		// tests can be given.
		if fake := os.Getenv("UP1X_TEST_FAKE_SSH"); fake != "" {
			findSSH = func() (string, error) { return fake, nil }
			// No program that it runs is given it.
			_ = os.Unsetenv("UP1X_TEST_FAKE_SSH")
		}
		os.Exit(newServer("test").Main())
	}
	os.Exit(m.Run())
}

// kernel is the kernel end of a connection to the plugin under test.
type kernel struct {
	t   *testing.T
	in  io.WriteCloser
	out *bufio.Scanner
	id  int
	// password is what the kernel gives an action with privilege root, if
	// anything.
	password string
	// onLog, when set, sees each piece of the log as it comes.
	onLog func(stream, data string)
	// secrets are the values of the references {secret, key} the kernel
	// gives, by "secret/key", and hosts the specs of the Hosts it gives
	// with object/get, by name.
	secrets map[string]string
	hosts   map[string]map[string]any
}

func start(t *testing.T) *kernel {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	go func() {
		_ = newServer("test").Serve(t.Context(), inR, outW)
		_ = outW.Close()
	}()
	return handshake(t, inW, outR)
}

// startProgram starts the plugin as a program of its own, with only env as
// its environment.
func startProgram(t *testing.T, env ...string) *kernel {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), self, serveCommand)
	cmd.Env, cmd.Stderr = env, os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Wait() })
	return handshake(t, in, out)
}

func handshake(t *testing.T, in io.WriteCloser, out io.Reader) *kernel {
	t.Helper()
	t.Cleanup(func() { _ = in.Close() })
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	k := &kernel{t: t, in: in, out: sc}
	res, _ := k.call("initialize", map[string]any{
		"protocolVersions": []string{"1"}, "kernel": "0.1.0",
		"grantedPermissions": []string{"exec", "host-env", "privileged"}, "project": "p",
	})
	if res == nil {
		t.Fatal("initialize failed")
	}
	return k
}

func (k *kernel) send(m map[string]any) {
	k.t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		k.t.Fatal(err)
	}
	if _, err := k.in.Write(append(b, '\n')); err != nil {
		k.t.Fatal(err)
	}
}

func (k *kernel) recv() map[string]any {
	k.t.Helper()
	if !k.out.Scan() {
		k.t.Fatalf("read: %v", k.out.Err())
	}
	var m map[string]any
	d := json.NewDecoder(strings.NewReader(k.out.Text()))
	d.UseNumber()
	if err := d.Decode(&m); err != nil {
		k.t.Fatal(err)
	}
	return m
}

// outcome is what one invoke did.
type outcome struct {
	result map[string]any
	err    map[string]any
	logs   map[string]string
	status map[string]any
	// asked and accepted count the calls for the password of a privilege.
	asked, accepted int
}

// call sends a request and answers what the plugin asks until its answer.
func (k *kernel) call(method string, params map[string]any) (map[string]any, outcome) {
	k.t.Helper()
	k.id++
	k.send(map[string]any{"jsonrpc": "2.0", "id": k.id, "method": method, "params": params})
	o := outcome{logs: map[string]string{}}
	for {
		m := k.recv()
		switch m["method"] {
		case "run/log":
			p := m["params"].(map[string]any)
			o.logs[p["stream"].(string)] += p["data"].(string)
			if k.onLog != nil {
				k.onLog(p["stream"].(string), p["data"].(string))
			}
			continue
		case "secret/resolve":
			p := m["params"].(map[string]any)
			if p["privilege"] != true {
				v, ok := k.secrets[fmt.Sprint(p["secret"], "/", p["key"])]
				if !ok {
					k.send(map[string]any{"jsonrpc": "2.0", "id": m["id"], "error": map[string]any{"code": -32010, "message": "not referenced", "data": map[string]any{"reason": "SecretNotReferenced"}}})
					continue
				}
				k.send(map[string]any{"jsonrpc": "2.0", "id": m["id"], "result": map[string]any{"value": v}})
				continue
			}
			o.asked++
			k.send(map[string]any{"jsonrpc": "2.0", "id": m["id"], "result": map[string]any{"value": k.password}})
			continue
		case "object/get":
			ref := m["params"].(map[string]any)["object"].(map[string]any)
			spec, ok := k.hosts[ref["name"].(string)]
			if !ok || ref["kind"] != "Host" {
				k.send(map[string]any{"jsonrpc": "2.0", "id": m["id"], "error": map[string]any{"code": -32010, "message": "not referenced", "data": map[string]any{"reason": "ObjectNotReferenced"}}})
				continue
			}
			k.send(map[string]any{"jsonrpc": "2.0", "id": m["id"], "result": map[string]any{"object": map[string]any{
				"apiVersion": ref["apiVersion"], "kind": "Host", "metadata": map[string]any{"name": ref["name"]}, "spec": spec,
			}}})
			continue
		case "privilege/accepted":
			o.accepted++
			k.send(map[string]any{"jsonrpc": "2.0", "id": m["id"], "result": map[string]any{}})
			continue
		case "object/status":
			o.status = m["params"].(map[string]any)["status"].(map[string]any)
			k.send(map[string]any{"jsonrpc": "2.0", "id": m["id"], "result": map[string]any{"resourceVersion": "2"}})
			continue
		}
		if m["id"] != json.Number(itoa(k.id)) {
			k.t.Fatalf("unexpected message %v", m)
		}
		o.result, _ = m["result"].(map[string]any)
		o.err, _ = m["error"].(map[string]any)
		return o.result, o
	}
}

func itoa(i int) string { b, _ := json.Marshal(i); return string(b) }

func (k *kernel) invoke(kind, name, action string, spec, inputs map[string]any, workspace string) outcome {
	k.t.Helper()
	if spec == nil {
		spec = map[string]any{}
	}
	if inputs == nil {
		inputs = map[string]any{}
	}
	_, o := k.call("action/invoke", invokeParams(kind, name, action, spec, inputs, workspace))
	return o
}

// ended reports whether the error of o says that nothing of the action runs any more.
func ended(o outcome) bool {
	data, _ := o.err["data"].(map[string]any)
	details, _ := data["details"].(map[string]any)
	return details["ended"] == true
}

// invokeRoot invokes an action whose effective traits have the privilege
// root.
func (k *kernel) invokeRoot(kind, name, action string, spec, inputs map[string]any, workspace string) outcome {
	k.t.Helper()
	if spec == nil {
		spec = map[string]any{}
	}
	if inputs == nil {
		inputs = map[string]any{}
	}
	p := invokeParams(kind, name, action, spec, inputs, workspace)
	p["traits"].(map[string]any)["privilege"] = "root"
	p["privilege"] = map[string]any{"password": k.password != ""}
	_, o := k.call("action/invoke", p)
	return o
}

// invokeFor invokes an action whose program comes from an agent, with the traits
// privilege.
func (k *kernel) invokeFor(privilege, kind, name, action string, spec, inputs map[string]any, workspace string) outcome {
	k.t.Helper()
	if inputs == nil {
		inputs = map[string]any{}
	}
	p := invokeParams(kind, name, action, spec, inputs, workspace)
	p["fromAgent"] = true
	if privilege == "root" {
		p["traits"].(map[string]any)["privilege"] = "root"
		p["privilege"] = map[string]any{"password": k.password != ""}
	}
	_, o := k.call("action/invoke", p)
	return o
}

func invokeParams(kind, name, action string, spec, inputs map[string]any, workspace string) map[string]any {
	return map[string]any{
		"runToken": "token-under-test", "run": "r1", "action": action, "attempt": 1,
		"idempotencyKey": "run/r1", "fencingToken": 1, "fencingScope": "scope",
		"deadline": time.Now().Add(time.Minute).UTC().Format(time.RFC3339),
		"object": map[string]any{
			"apiVersion": "exec.up1x.dev/v1alpha1", "kind": kind,
			"metadata": map[string]any{"name": name}, "spec": spec,
		},
		"traits":    map[string]any{"effect": "write", "reversibility": "irreversible", "idempotent": false, "dryRun": false, "privilege": "user"},
		"inputs":    inputs,
		"workspace": workspace,
	}
}

func reason(o outcome) string {
	if o.err == nil {
		return ""
	}
	d, _ := o.err["data"].(map[string]any)
	s, _ := d["reason"].(string)
	return s
}

func TestExecRunsArgvWithoutAShell(t *testing.T) {
	t.Parallel()
	k := start(t)
	o := k.invoke("Host", "local", "exec", nil, map[string]any{"args": []string{"printf", "%s", "a b; echo $HOME"}}, t.TempDir())
	if o.err != nil {
		t.Fatalf("exec = %v", o.err)
	}
	if o.logs["stdout"] != "a b; echo $HOME" {
		t.Errorf("stdout = %q", o.logs["stdout"])
	}
	if o.result["outputs"].(map[string]any)["exitCode"] != json.Number("0") {
		t.Errorf("result = %v", o.result)
	}
}

// brokenText is a script that writes a character in two pieces, and bytes that are
// no UTF-8 within text; brokenLog is its log.
const (
	brokenText = `printf 'a\303'; sleep 0.2; printf '\251b\n'; sleep 0.2; printf 'c\377d\n'`
	brokenLog  = "aéb\nc\uFFFDd\n"
)

func TestTheLogHoldsWhatIsNotWholeUTF8(t *testing.T) {
	t.Parallel()
	k := start(t)
	o := k.invoke("Host", "local", "exec", nil, map[string]any{"args": []string{"sh", "-c", brokenText}}, t.TempDir())
	if o.err != nil || o.logs["stdout"] != brokenLog {
		t.Errorf("exec = %v, stdout %q, want %q", o.err, o.logs["stdout"], brokenLog)
	}
}

func TestProbeWritesTheFactsOfTheMachine(t *testing.T) {
	t.Parallel()
	k := start(t)
	o := k.invoke("Host", "local", "probe", nil, nil, "")
	if o.err != nil {
		t.Fatal(o.err)
	}
	out := o.status["outputs"].(map[string]any)
	if out["os"] != runtime.GOOS || out["arch"] != runtime.GOARCH || out["hostname"] == "" || out["user"] == "" {
		t.Errorf("outputs = %v", out)
	}
	cond := o.status["conditions"].([]any)[0].(map[string]any)
	if cond["type"] != "Ready" || cond["status"] != "True" {
		t.Errorf("conditions = %v", o.status["conditions"])
	}
}

func TestAHostOtherThanLocalNeedsSSH(t *testing.T) {
	t.Parallel()
	k := start(t)
	if o := k.invoke("Host", "faraway", "exec", nil, map[string]any{"args": []string{"true"}}, t.TempDir()); reason(o) != "UnsupportedHost" {
		t.Errorf("exec on another host = %v", o.err)
	}
	ssh := map[string]any{"ssh": map[string]any{"address": "server"}}
	if o := k.invoke("Host", "local", "exec", ssh, map[string]any{"args": []string{"true"}}, t.TempDir()); reason(o) != "InvalidHost" {
		t.Errorf("exec on host/local with ssh = %v", o.err)
	}
}

func TestCommandScriptReadsStdinAndInputsFromTheEnvironment(t *testing.T) {
	t.Parallel()
	k := start(t)
	ws := t.TempDir()
	if err := os.Mkdir(filepath.Join(ws, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	o := k.invoke("Command", "release", "run", map[string]any{
		"script":      `echo "v=$UP1X_INPUT_VERSI n=$UP1X_INPUT_BUILD_NUMBER x=$EXTRA"; pwd`,
		"interpreter": []string{"sh"},
		"workdir":     "sub",
		"env":         map[string]any{"EXTRA": "yes"},
	}, map[string]any{"versi": "1.2; rm -rf /", "build-number": json.Number("7")}, ws)
	if o.err != nil {
		t.Fatal(o.err)
	}
	resolved, _ := filepath.EvalSymlinks(filepath.Join(ws, "sub"))
	want := "v=1.2; rm -rf / n=7 x=yes\n" + resolved + "\n"
	if o.logs["stdout"] != want {
		t.Errorf("stdout = %q, want %q", o.logs["stdout"], want)
	}
}

// secretToken are spec.secrets with the variable TOKEN alone.
var secretToken = map[string]any{"TOKEN": map[string]any{"secret": "gh", "key": "value"}}

func TestACommandGetsTheValuesOfItsSecretsInItsEnvironment(t *testing.T) {
	t.Parallel()
	k := start(t)
	file := filepath.Join(t.TempDir(), "ran")
	spec := map[string]any{"argv": []string{"sh", "-c", `echo "$TOKEN $A"; : >"$1"`, "sh", file}, "env": map[string]any{"A": "a"}, "secrets": secretToken}
	if o := k.invoke("Command", "c", "run", spec, nil, t.TempDir()); reason(o) != "SecretNotReferenced" {
		t.Errorf("run without the value = %v, want the refusal of the kernel", o.err)
	}
	if _, err := os.Stat(file); err == nil {
		t.Error("the program ran without its secret")
	}
	k.secrets = map[string]string{"gh/value": "hunter2"}
	if o := k.invoke("Command", "c", "run", spec, nil, t.TempDir()); o.err != nil || o.logs["stdout"] != "hunter2 a\n" {
		t.Errorf("run = %v, logs %v", o.err, o.logs)
	}
	if _, why := k.privilegedArgv("Command", "c", "run", map[string]any{"argv": []string{"/bin/ls"}, "secrets": secretToken}); !strings.Contains(why, "its secrets") {
		t.Errorf("privilegedArgv says %q, want no rule for a Command with secrets", why)
	}

	spec["env"] = map[string]any{"TOKEN": "x"}
	if o := k.invoke("Command", "c", "run", spec, nil, t.TempDir()); reason(o) != "InvalidSpec" {
		t.Errorf("run with TOKEN in env and secrets = %v, want it refused", o.err)
	}
	ps, err := commandValidate(t.Context(), sdk.Object{Spec: spec}, nil)
	if err != nil || len(ps) != 1 || ps[0].Field != "/spec/secrets/TOKEN" {
		t.Errorf("validate = %v, %v; want TOKEN refused", ps, err)
	}

	// The input api-token has the same variable.
	named := map[string]any{"argv": []string{"true"}, "secrets": map[string]any{"UP1X_INPUT_API_TOKEN": secretToken["TOKEN"]}}
	ps, err = commandValidate(t.Context(), sdk.Object{Spec: named}, nil)
	if err != nil || len(ps) != 1 || ps[0].Field != "/spec/secrets/UP1X_INPUT_API_TOKEN" {
		t.Errorf("validate = %v, %v; want the variable of an input refused", ps, err)
	}
	if o := k.invoke("Command", "c", "run", named, map[string]any{"api-token": "x"}, t.TempDir()); reason(o) != "InvalidSpec" {
		t.Errorf("run with an input in place of a secret = %v, want it refused", o.err)
	}
}

func TestAScriptWithoutAnInterpreterIsReadBySh(t *testing.T) {
	t.Parallel()
	o := start(t).invoke("Command", "hi", "run", map[string]any{"script": `echo "$0 ${NONE:-none}"`}, nil, t.TempDir())
	if o.err != nil || o.logs["stdout"] != "sh none\n" {
		t.Errorf("run = %v, logs %v; want sh to read the script", o.err, o.logs)
	}
}

func TestCommandArgvAndStderr(t *testing.T) {
	t.Parallel()
	k := start(t)
	o := k.invoke("Command", "warn", "run", map[string]any{"argv": []string{"sh", "-c", "echo oops >&2"}}, nil, t.TempDir())
	if o.err != nil || o.logs["stderr"] != "oops\n" {
		t.Errorf("run = %v, logs %v", o.err, o.logs)
	}
}

// printMark prints the variable that marks the programs of an agent, and how often it is
// in the environment.
var printMark = []string{"sh", "-c", `printf '%s ' "$UP1X_AGENT"; env | grep -c '^UP1X_AGENT='; true`}

func TestAProgramFromAnAgentIsMarkedAsItsWhateverTheSpecSays(t *testing.T) {
	// An agent that runs the tests may be marked itself.
	t.Setenv(sdk.AgentEnv, "")
	if err := os.Unsetenv(sdk.AgentEnv); err != nil {
		t.Fatal(err)
	}
	k := start(t)
	ws := t.TempDir()
	for name, env := range map[string]map[string]any{
		"no variable of the spec":          nil,
		"one that takes the mark away":     {"UP1X_AGENT": ""},
		"one that says something else":     {"UP1X_AGENT": "0"},
		"one whose name ends the name":     {"UP1X_AGENT=": "x"},
		"one whose name holds a value too": {"UP1X_AGENT=0": "", "A": "1"},
	} {
		if o := k.invokeFor("user", "Command", "c", "run", map[string]any{"argv": printMark, "env": env}, nil, ws); o.err != nil || o.logs["stdout"] != "1 1\n" {
			t.Errorf("%s: a Command of an agent sees %q (%v), want the mark once", name, o.logs["stdout"], o.err)
		}
	}
	if o := k.invokeFor("user", "Host", "local", "exec", map[string]any{}, map[string]any{"args": printMark}, ws); o.err != nil || o.logs["stdout"] != "1 1\n" {
		t.Errorf("exec of an agent sees %q (%v), want the mark once", o.logs["stdout"], o.err)
	}
	// What a person has it run is not marked, and what they write in the spec stays.
	if o := k.invoke("Command", "c", "run", map[string]any{"argv": printMark}, nil, ws); o.err != nil || o.logs["stdout"] != " 0\n" {
		t.Errorf("a Command of a person sees %q (%v), want no mark", o.logs["stdout"], o.err)
	}
	if o := k.invoke("Command", "c", "run", map[string]any{"argv": printMark, "env": map[string]any{"UP1X_AGENT": "0"}}, nil, ws); o.err != nil || o.logs["stdout"] != "0 1\n" {
		t.Errorf("a Command of a person that sets the variable sees %q (%v), want its own", o.logs["stdout"], o.err)
	}
}

func TestWorkdirMayNotLeaveTheWorkspace(t *testing.T) {
	t.Parallel()
	k := start(t)
	parent := t.TempDir()
	ws := filepath.Join(parent, "ws")
	outside := filepath.Join(parent, "outside")
	for _, d := range []string{ws, outside} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(ws, "link")); err != nil {
		t.Fatal(err)
	}
	for _, workdir := range []string{"../outside", "/tmp", "link"} {
		o := k.invoke("Command", "c", "run", map[string]any{"argv": []string{"true"}, "workdir": workdir}, nil, ws)
		if reason(o) != "WorkdirOutsideWorkspace" {
			t.Errorf("workdir %s = %v", workdir, o.err)
		}
	}
}

func TestACommandRunsInTheFolderThatItIsCalledFrom(t *testing.T) {
	t.Parallel()
	k := start(t)
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ws, caller, outside := filepath.Join(parent, "ws"), filepath.Join(parent, "caller"), filepath.Join(parent, "outside")
	for _, d := range []string{ws, filepath.Join(caller, "sub"), outside} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(caller, "link")); err != nil {
		t.Fatal(err)
	}
	invoke := func(callerDir, workdir, runIn string) outcome {
		p := invokeParams("Command", "c", "run", map[string]any{"argv": []string{"pwd", "-P"}, "workdir": workdir, "runIn": runIn}, map[string]any{}, ws)
		p["callerDir"] = callerDir
		_, o := k.call("action/invoke", p)
		return o
	}
	for _, tt := range []struct{ callerDir, workdir, runIn, want string }{
		{caller, "", "caller", caller},
		{caller, "sub", "caller", filepath.Join(caller, "sub")},
		{caller, "", "workspace", ws},
	} {
		if o := invoke(tt.callerDir, tt.workdir, tt.runIn); o.err != nil || o.logs["stdout"] != tt.want+"\n" {
			t.Errorf("runIn %s with workdir %q = %q %v, want %s", tt.runIn, tt.workdir, o.logs["stdout"], o.err, tt.want)
		}
	}
	for _, workdir := range []string{"../outside", outside, "link"} {
		if o := invoke(caller, workdir, "caller"); reason(o) != "WorkdirOutsideCallerDir" {
			t.Errorf("workdir %s = %v, want it refused", workdir, o.err)
		}
	}
	// The folder is without links when it is approved, so one that is a link was changed since.
	if o := invoke(filepath.Join(caller, "link"), "", "caller"); reason(o) != "FolderChanged" {
		t.Errorf("a folder that is a link now = %q %v, want it refused", o.logs["stdout"], o.err)
	}
	if o := invoke(filepath.Join(parent, "gone"), "", "caller"); reason(o) != "FolderNotFound" {
		t.Errorf("a folder that is gone = %v", o.err)
	}
}

// leaves is a script that leaves sleep in the background, tells its process id on
// standard output, and then does more.
func leaves(more string) map[string]any {
	return map[string]any{"script": "sleep 60 &\necho $!\n" + more}
}

// startedBy returns the process whose id stdout, of a script of leaves, tells first.
func startedBy(t *testing.T, stdout string) int {
	t.Helper()
	line, _, _ := strings.Cut(stdout, "\n")
	pid, err := strconv.Atoi(line)
	if err != nil || pid <= 1 {
		t.Fatalf("stdout = %q, want the id of a process", stdout)
	}
	return pid
}

func TestACommandEndsWithItsProgramAndLeavesWhatThatStarted(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ name, more, reason string }{
		{"it succeeds", "echo started", ""},
		{"it fails", "echo started; exit 3", "ExitCode"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			begin := time.Now()
			o := start(t).invoke("Command", "bg", "run", leaves(tt.more), nil, t.TempDir())
			took := time.Since(begin)
			pid := startedBy(t, o.logs["stdout"])
			t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
			if took > 30*time.Second {
				t.Errorf("the Command ended after %s, want about a second", took)
			}
			if reason(o) != tt.reason || !strings.HasSuffix(o.logs["stdout"], "\nstarted\n") {
				t.Fatalf("run = %v, logs %v; want the reason %q", o.err, o.logs, tt.reason)
			}
			if tt.reason != "" && o.err["data"].(map[string]any)["details"].(map[string]any)["exitCode"] != json.Number("3") {
				t.Errorf("error = %v, want the exit code 3", o.err)
			}
			if err := syscall.Kill(pid, 0); err != nil {
				t.Errorf("the process that it left is gone: %v", err)
			}
			if log := o.logs["stderr"]; !strings.Contains(log, "still runs") || strings.Count(log, "\n") != 1 {
				t.Errorf("stderr = %q, want one line about the process that it left", log)
			}
		})
	}
}

func TestACommandThatIsCancelledTakesWhatItStartedAlong(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"cancel", "timeout"} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			k := start(t)
			p := invokeParams("Command", "bg", "run", leaves("wait"), map[string]any{}, t.TempDir())
			if how == "timeout" {
				p["deadline"] = time.Now().Add(5 * time.Second).UTC().Format(time.RFC3339)
			} else {
				k.onLog = func(string, string) {
					k.send(map[string]any{"jsonrpc": "2.0", "method": "action/cancel", "params": map[string]any{"runToken": "token-under-test", "reason": "stop"}})
				}
			}
			_, o := k.call("action/invoke", p)
			pid := startedBy(t, o.logs["stdout"])
			// The plugin saw the program end, so it says so of one that ran out of time.
			want := "Cancelled"
			if how == "timeout" {
				want = "Timeout"
			}
			if reason(o) != want || ended(o) != (how == "timeout") || o.logs["stderr"] != "" {
				t.Errorf("run = %v, logs %v; want %s", o.err, o.logs, want)
			}
			// It is gone once whoever took it over has read how it ended.
			for end := time.Now().Add(time.Minute); syscall.Kill(pid, 0) == nil; time.Sleep(10 * time.Millisecond) {
				if time.Now().After(end) {
					_ = syscall.Kill(pid, syscall.SIGKILL)
					t.Fatal("the process that it started still runs")
				}
			}
		})
	}
}

func TestACommandWhoseProcessGoesOnPastItsTimeoutIsNotSaidToHaveEnded(t *testing.T) {
	t.Parallel()
	k := start(t)
	k.onLog = func(stream, _ string) {
		if stream == "stdout" {
			k.send(map[string]any{"jsonrpc": "2.0", "method": "action/cancel", "params": map[string]any{"runToken": "token-under-test", "reason": "Timeout"}})
		}
	}
	// With -m each job has a process group of its own, as a program that goes on as a daemon has.
	o := k.invoke("Command", "migrate", "run", map[string]any{"argv": []any{"bash", "-c", "set -m; sleep 60 & echo $!; wait"}}, nil, t.TempDir())
	pid := startedBy(t, o.logs["stdout"])
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("the process that left the group is gone: %v", err)
	}
	if reason(o) != "Cancelled" || ended(o) {
		t.Errorf("run = %v, want Cancelled, without a word that it ended", o.err)
	}
	if log := o.logs["stderr"]; !strings.Contains(log, "still runs") || strings.Count(log, "\n") != 1 {
		t.Errorf("stderr = %q, want one line about the process that goes on", log)
	}
}

func TestACommandThatSucceededBeforeItWasStoppedSucceeds(t *testing.T) {
	t.Parallel()
	k := start(t)
	var left int
	k.onLog = func(stream, data string) {
		if stream != "stdout" {
			return
		}
		// The script ends at once, and what it left holds its output for a second more.
		var script int
		if _, err := fmt.Sscan(data, &script, &left); err != nil {
			t.Errorf("stdout = %q: %v", data, err)
		}
		for syscall.Kill(script, 0) == nil {
			time.Sleep(time.Millisecond)
		}
		k.send(map[string]any{"jsonrpc": "2.0", "method": "action/cancel", "params": map[string]any{"runToken": "token-under-test", "reason": "Timeout"}})
	}
	o := k.invoke("Command", "bg", "run", map[string]any{"script": "sleep 60 &\necho $$ $!\n"}, nil, t.TempDir())
	if left > 1 {
		_ = syscall.Kill(left, syscall.SIGKILL)
	}
	if o.err != nil {
		t.Errorf("run = %v, want it succeeded", o.err)
	}
}

func TestTheLogHasAllThatAProgramWritesBeforeItEnds(t *testing.T) {
	t.Parallel()
	const size = 5_000_000
	o := start(t).invoke("Host", "local", "exec", nil, map[string]any{"args": []string{"sh", "-c", "head -c 5000000 /dev/zero | tr '\\0' x; echo end >&2"}}, t.TempDir())
	if o.err != nil || o.logs["stdout"] != strings.Repeat("x", size) || o.logs["stderr"] != "end\n" {
		t.Errorf("exec = %v, %d bytes and %q; want %d and only its own line", o.err, len(o.logs["stdout"]), o.logs["stderr"], size)
	}
}

func TestExitCodeFailsTheRun(t *testing.T) {
	t.Parallel()
	k := start(t)
	o := k.invoke("Command", "c", "run", map[string]any{"argv": []string{"sh", "-c", "exit 3"}}, nil, t.TempDir())
	if reason(o) != "ExitCode" {
		t.Fatalf("run = %v", o.err)
	}
	d := o.err["data"].(map[string]any)["details"].(map[string]any)
	if d["exitCode"] != json.Number("3") || !strings.Contains(o.err["message"].(string), "exit code 3") {
		t.Errorf("error = %v", o.err)
	}
}

// TestACommandRunsOnceTheProgramOfThePluginIsGone runs itself from a copy of the test
// program, which goes once the plugin runs, as when up1x is updated.
func TestACommandRunsOnceTheProgramOfThePluginIsGone(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("the plugin runs itself for a Command only on Linux")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const mark = "UP1X_TEST_COPY"
	if os.Getenv(mark) == "" {
		data, err := os.ReadFile(self)
		if err != nil {
			t.Fatal(err)
		}
		program := filepath.Join(t.TempDir(), "exec.test")
		if err := os.WriteFile(program, data, 0o700); err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), program, "-test.run=^"+t.Name()+"$")
		cmd.Env = append(os.Environ(), mark+"=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%v\n%s", err, out)
		}
		return
	}
	k := start(t)
	for name, change := range map[string]func() error{
		"another program": func() error {
			if err := os.WriteFile(self+".new", []byte("#!/bin/sh\necho the new one\n"), 0o700); err != nil {
				return err
			}
			return os.Rename(self+".new", self)
		},
		"none": func() error { return os.RemoveAll(self) },
	} {
		if err := change(); err != nil {
			t.Fatal(err)
		}
		if o := k.invoke("Command", "c", "run", map[string]any{"argv": []string{"grep", "NoNewPrivs", "/proc/self/status"}}, nil, t.TempDir()); o.err != nil || !strings.Contains(o.logs["stdout"], "NoNewPrivs:\t1") {
			t.Errorf("with %s in its place: %v %s", name, o.err, o.logs["stdout"])
		}
	}
}

func TestUserCommandCannotGainPrivileges(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("no_new_privs exists only on Linux")
	}
	k := start(t)
	o := k.invoke("Command", "c", "run", map[string]any{"argv": []string{"cat", "/proc/self/status"}}, nil, t.TempDir())
	if o.err != nil || !strings.Contains(o.logs["stdout"], "NoNewPrivs:\t1") {
		t.Errorf("status = %v %s", o.err, o.logs["stdout"])
	}
	if _, err := exec.LookPath("sudo"); err != nil {
		return
	}
	if o := k.invoke("Command", "c", "run", map[string]any{"argv": []string{"sudo", "-n", "true"}}, nil, t.TempDir()); reason(o) != "ExitCode" {
		t.Errorf("sudo = %v", o.err)
	}
}

func TestInputEnvNames(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"versi": "UP1X_INPUT_VERSI", "build-number": "UP1X_INPUT_BUILD_NUMBER"} {
		if got := InputEnv(in); got != want {
			t.Errorf("InputEnv(%s) = %s", in, got)
		}
	}
}

func TestRootProgramsKeepTheirPathAndTheVariablesOfTheUser(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root looks for programs in the folders of the system")
	}
	t.Setenv("PATH", "/usr/bin:/bin")
	for in, want := range map[string]string{"id": "/usr/bin/id", "./x": "/ws/x", "/bin/y": "/bin/y", "absent": "absent"} {
		if got, err := programPath(in, "/ws"); got != want || err != nil {
			t.Errorf("programPath(%s) = %s, %v; want %s", in, got, err, want)
		}
	}
	got := forwarded([]string{"HOME=/h", "USER=u", "PATH=/p", "TMPDIR=/t", "LANG=C", "EDITOR=vi", "X=a=b"})
	if len(got) != 2 || got["EDITOR"] != "vi" || got["X"] != "a=b" {
		t.Errorf("forwarded = %v, want only what env.allow names", got)
	}
}

func TestRootProgramsPassOverWhatTheUserCanChangeInThePATH(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root looks for programs in the folders of the system")
	}
	dir := t.TempDir()
	mine, linked, plain := filepath.Join(dir, "mine"), filepath.Join(dir, "linked"), filepath.Join(dir, "plain")
	for _, d := range []string{mine, linked, plain} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// A program of the user; a link to a program of the system in a folder
	// of the user, who can make it lead elsewhere; a file that is no program.
	if err := os.WriteFile(filepath.Join(mine, "id"), []byte("#!/bin/sh\n"), 0o500); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/usr/bin/id", filepath.Join(linked, "id")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plain, "id"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	user := strings.Join([]string{"relative", mine, linked, plain}, ":")

	t.Setenv("PATH", user+":/usr/bin:/bin")
	if got, err := programPath("id", "/ws"); got != "/usr/bin/id" || err != nil {
		t.Errorf("programPath(id) = %s, %v; want /usr/bin/id, the first that the user cannot change", got, err)
	}

	t.Setenv("PATH", user)
	got, err := programPath("id", "/ws")
	e, ok := errors.AsType[*sdk.Error](err)
	if got != "" || !ok || e.Reason != "StartFailed" {
		t.Fatalf("programPath(id) with only programs of the user = %q, %v; want StartFailed", got, err)
	}
	// Each is passed over at the first folder from / that the user can
	// change; which part of the path that is, sdk.CheckProgram tells.
	for _, want := range []string{
		filepath.Join(mine, "id") + " (the user can change ",
		filepath.Join(linked, "id") + " (the user can change ",
		filepath.Join(plain, "id") + " (the user can change ",
		"write the absolute path of the program, or install it in a folder that only root can change",
	} {
		if !strings.Contains(e.Message, want) {
			t.Errorf("the message lacks %q: %s", want, e.Message)
		}
	}
	if strings.Contains(e.Message, "relative") {
		t.Errorf("the message names a folder of PATH that is not absolute: %s", e.Message)
	}
}

func TestAHostWithDoasThatAsksForAPasswordIsRefusedAsItIsApplied(t *testing.T) {
	t.Parallel()
	k := start(t)
	validate := func(become map[string]any) []any {
		k.t.Helper()
		res, o := k.call("object/validate", map[string]any{"object": map[string]any{
			"apiVersion": "exec.up1x.dev/v1alpha1", "kind": "Host", "metadata": map[string]any{"name": "server"},
			"spec": map[string]any{"ssh": map[string]any{"address": "server"}, "become": become},
		}})
		if o.err != nil {
			t.Fatalf("object/validate = %v", o.err)
		}
		problems, _ := res["problems"].([]any)
		return problems
	}
	for name, become := range map[string]map[string]any{
		"without nopasswd": {"method": "doas"},
		"with a password":  {"method": "doas", "nopasswd": true, "password": map[string]any{"secret": "s", "key": "k"}},
	} {
		p := validate(become)
		if len(p) != 1 || p[0].(map[string]any)["field"] != "/spec/become" {
			t.Errorf("%s: problems = %v, want one at /spec/become", name, p)
		}
	}
	for name, become := range map[string]map[string]any{
		"doas nopass":   {"method": "doas", "nopasswd": true},
		"sudo password": {"password": map[string]any{"secret": "s", "key": "k"}},
	} {
		if p := validate(become); len(p) != 0 {
			t.Errorf("%s: problems = %v, want none", name, p)
		}
	}
}
