package main

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	// Programs of user actions run through the test binary on Linux, as
	// they do through up1x-exec.
	if len(os.Args) > 1 && os.Args[1] == noNewPrivsCommand {
		os.Exit(runNoNewPrivs(os.Args[2:]))
	}
	os.Exit(m.Run())
}

// kernel is the kernel end of a connection to the plugin under test.
type kernel struct {
	t   *testing.T
	in  *io.PipeWriter
	out *bufio.Scanner
	id  int
}

func start(t *testing.T) *kernel {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	go func() {
		_ = newServer().Serve(t.Context(), inR, outW)
		_ = outW.Close()
	}()
	t.Cleanup(func() { _ = inW.Close() })
	sc := bufio.NewScanner(outR)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	k := &kernel{t: t, in: inW, out: sc}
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
	_, o := k.call("action/invoke", map[string]any{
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
	})
	return o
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

func TestOnlyHostLocalRuns(t *testing.T) {
	t.Parallel()
	k := start(t)
	if o := k.invoke("Host", "faraway", "exec", nil, map[string]any{"args": []string{"true"}}, t.TempDir()); reason(o) != "UnsupportedHost" {
		t.Errorf("exec on another host = %v", o.err)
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

func TestCommandArgvAndStderr(t *testing.T) {
	t.Parallel()
	k := start(t)
	o := k.invoke("Command", "warn", "run", map[string]any{"argv": []string{"sh", "-c", "echo oops >&2"}}, nil, t.TempDir())
	if o.err != nil || o.logs["stderr"] != "oops\n" {
		t.Errorf("run = %v, logs %v", o.err, o.logs)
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
