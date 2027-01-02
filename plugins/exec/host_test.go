package exec

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// valueIn returns the output value of o.
func valueIn(o outcome) any {
	outputs, _ := o.result["outputs"].(map[string]any)
	return outputs["value"]
}

func TestWhatAProgramWritesIsReadAsTheTypeOfOutput(t *testing.T) {
	t.Parallel()
	k := start(t)
	n := func(s string) json.Number { return json.Number(s) }
	schema := map[string]any{"type": "array", "items": map[string]any{"type": "integer"}}
	for _, tt := range []struct {
		output      any
		wrote, want any
	}{
		{"string", "a b\n", "a b"},
		{"string", "a\nb\r\n\n", "a\nb"},
		{"string", "12\n", "12"},
		{"string", "", ""},
		{map[string]any{"type": "string", "pattern": "^v"}, "12", "12"},
		{"integer", "12\n", n("12")},
		{"integer", "\"12\"", "12"},
		{"number", " 1.5\n", n("1.5")},
		{"boolean", "true\n", true},
		{"object", `{"a": [1, "<b>"]}`, map[string]any{"a": []any{n("1"), "<b>"}}},
		{"array", "[1,\n2]\n", []any{n("1"), n("2")}},
		{schema, "[1]", []any{n("1")}},
		// The kernel says that these are not of the type.
		{"integer", "twelve\n", "twelve"},
		{"integer", "12 13\n", "12 13"},
		{"integer", "", ""},
		{"object", "{} }", "{} }"},
	} {
		o := k.invoke("Host", "local", "exec", nil, map[string]any{"argv": []any{"printf", "%s", tt.wrote}, "output": tt.output}, t.TempDir())
		if got := valueIn(o); o.err != nil || !reflect.DeepEqual(got, tt.want) || o.logs["stdout"] != "" {
			t.Errorf("%q as %v = %#v %v, log %q; want %#v and an empty log", tt.wrote, tt.output, got, o.err, o.logs["stdout"], tt.want)
		}
	}
	o := k.invoke("Host", "local", "exec", nil, map[string]any{"argv": []any{"sh", "-c", "echo only >&2"}, "output": "string"}, t.TempDir())
	if valueIn(o) != "" || o.logs["stderr"] != "only\n" {
		t.Errorf("what writes on standard error alone = %v, logs %v; want an empty value", valueIn(o), o.logs)
	}
	o = k.invoke("Host", "local", "exec", nil, map[string]any{"argv": []any{"echo", "a"}}, t.TempDir())
	if outputs, _ := o.result["outputs"].(map[string]any); len(outputs) != 1 || o.logs["stdout"] != "a\n" {
		t.Errorf("without output = %v, logs %v; want the log alone", outputs, o.logs)
	}
}

func TestAProgramThatFailedHasWhatItWroteInTheLog(t *testing.T) {
	t.Parallel()
	o := start(t).invoke("Host", "local", "exec", nil, map[string]any{"argv": []any{"sh", "-c", "echo why; exit 3"}, "output": "integer"}, t.TempDir())
	if reason(o) != "ExitCode" || o.logs["stdout"] != "why\n" {
		t.Errorf("exec = %v, logs %v; want ExitCode, and why", o.err, o.logs)
	}
}

func TestAProgramThatWritesTooMuchHasNoValue(t *testing.T) {
	t.Parallel()
	k := start(t)
	writes := func(n string) outcome {
		return k.invoke("Host", "local", "exec", nil, map[string]any{"argv": []any{"sh", "-c", "head -c " + n + " /dev/zero | tr '\\0' x"}, "output": "string"}, t.TempDir())
	}
	if o := writes("1048576"); o.err != nil || len(valueIn(o).(string)) != maxCaptured {
		t.Errorf("1 MiB = %v, want it as the value", o.err)
	}
	o := writes("9000000")
	if msg, _ := o.err["message"].(string); reason(o) != ReasonInvalidOutput || !strings.Contains(msg, "wrote more than 1024 KiB") || strings.Contains(o.logs["stdout"], "xx") {
		t.Errorf("9 MB = %v, %d bytes in the log; want it refused with the limit, and nothing that was cut in the log", o.err, len(o.logs["stdout"]))
	}
	var c captured
	for range 40 {
		if n, err := c.Write(make([]byte, 100<<10)); n != 100<<10 || err != nil {
			t.Fatal(n, err)
		}
	}
	if len(c.b) != maxCaptured || cap(c.b) > 2*maxCaptured || !c.more {
		t.Errorf("it holds %d of %d bytes, more %t; want no more than %d", len(c.b), cap(c.b), c.more, maxCaptured)
	}
}

func TestAProgramThatLeavesAnotherOneStillGivesItsValue(t *testing.T) {
	t.Parallel()
	began := time.Now()
	o := start(t).invoke("Host", "local", "exec", nil, map[string]any{"argv": []any{"sh", "-c", "sleep 20 & echo 5"}, "output": "integer"}, t.TempDir())
	if o.err != nil || valueIn(o) != json.Number("5") || !strings.Contains(o.logs["stderr"], "still runs") || time.Since(began) > 15*time.Second {
		t.Errorf("exec = %v %v after %s, logs %v; want 5 at once, and a word on the other", valueIn(o), o.err, time.Since(began), o.logs)
	}
}

func TestExecTakesVariablesInputAndAFolder(t *testing.T) {
	t.Parallel()
	k, ws := start(t), t.TempDir()
	if err := os.Mkdir(filepath.Join(ws, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/", filepath.Join(ws, "link")); err != nil {
		t.Fatal(err)
	}
	run := func(more map[string]any) outcome {
		in := map[string]any{"argv": []any{"sh", "-c", `printf '%s|%s|%s' "$GREETING" "$(cat)" "$(basename "$(pwd)")"`}, "output": "string"}
		maps.Copy(in, more)
		return k.invoke("Host", "local", "exec", nil, in, ws)
	}
	for _, tt := range []struct {
		more map[string]any
		want string
	}{
		{map[string]any{"env": map[string]any{"GREETING": "hi $HOME"}, "stdin": "a\nb", "workdir": "sub"}, "hi $HOME|a\nb|sub"},
		{map[string]any{"stdin": map[string]any{"a": []any{1, "x&y"}}, "workdir": "sub/."}, `|{"a":[1,"x&y"]}|sub`},
		{map[string]any{"stdin": true, "workdir": "./sub"}, "|true|sub"},
	} {
		if o := run(tt.more); o.err != nil || valueIn(o) != tt.want {
			t.Errorf("exec with %v = %q %v, want %q", tt.more, valueIn(o), o.err, tt.want)
		}
	}
	for dir, want := range map[string]string{"..": "WorkdirOutsideWorkspace", "/tmp": "WorkdirOutsideWorkspace", "link": "WorkdirOutsideWorkspace", "none": "WorkdirNotFound"} {
		o := run(map[string]any{"workdir": dir})
		if msg, _ := o.err["message"].(string); reason(o) != want || !strings.HasPrefix(msg, "workdir "+dir) {
			t.Errorf("workdir %s = %v, want %s", dir, o.err, want)
		}
	}
}

func TestWriteMakesAFileOfItsOwner(t *testing.T) {
	t.Parallel()
	k, ws, outside := start(t), t.TempDir(), t.TempDir()
	write := func(path string, content any) outcome {
		return k.invoke("Host", "local", "write", nil, map[string]any{"path": path, "content": content}, ws)
	}
	for _, tt := range []struct {
		path, at string
		content  any
		want     string
	}{
		{"a.txt", filepath.Join(ws, "a.txt"), "as it is: ${x}\n", "as it is: ${x}\n"},
		{"a.txt", filepath.Join(ws, "a.txt"), "", ""},
		{"new/deep/b.json", filepath.Join(ws, "new/deep/b.json"), map[string]any{"b": "x && y", "a": []any{1, true}}, `{"a":[1,true],"b":"x && y"}`},
		{filepath.Join(outside, "c"), filepath.Join(outside, "c"), 7, "7"},
	} {
		o := write(tt.path, tt.content)
		outputs, _ := o.result["outputs"].(map[string]any)
		got, err := os.ReadFile(tt.at)
		if o.err != nil || err != nil || string(got) != tt.want || outputs["path"] != tt.at {
			t.Fatalf("write %s = %v %v, %q %v; want %q in %s", tt.path, outputs, o.err, got, err, tt.want, tt.at)
		}
		if info, err := os.Stat(tt.at); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s has the mode %v %v, want 0600", tt.at, info.Mode(), err)
		}
	}
	// One that is there keeps who may read or run it.
	script := filepath.Join(ws, "run.sh")
	if err := os.WriteFile(script, []byte("old"), 0o700); err != nil {
		t.Fatal(err)
	}
	if o := write("run.sh", "new"); o.err != nil {
		t.Error(o.err)
	}
	if info, err := os.Stat(script); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the mode of a file that was there = %v %v, want 0700 still", info.Mode(), err)
	}
	if o := write("new", "a folder"); reason(o) != "WriteFailed" {
		t.Errorf("write of a folder = %v, want WriteFailed", o.err)
	}
}

func TestAHostWithSSHGivesAValueToo(t *testing.T) {
	k, dir := fakeSSH(t)
	k.password = "hunter2"
	if err := os.WriteFile(filepath.Join(dir, "ask"), []byte("hunter2"), 0o600); err != nil {
		t.Fatal(err)
	}
	// What the login shell prints first is no part of it.
	if err := os.WriteFile(filepath.Join(dir, "motd"), []byte("Welcome!\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	in := func(script string) map[string]any {
		return map[string]any{"argv": []string{"sh", "-c", script}, "env": map[string]any{"N": "4"}, "stdin": map[string]any{"a": 1}, "output": "object"}
	}
	const script = `printf '{"n": %s, "in": %s}' "$N" "$(cat)"; echo err >&2`
	want := map[string]any{"n": json.Number("4"), "in": map[string]any{"a": json.Number("1")}}
	for name, o := range map[string]outcome{
		"exec":      k.invoke("Host", "server", "exec", server, in(script), t.TempDir()),
		"exec-root": k.invokeRoot("Host", "server", "exec-root", server, in(script), t.TempDir()),
	} {
		if got := valueIn(o); o.err != nil || !reflect.DeepEqual(got, want) || o.logs["stdout"] != "" || !strings.HasSuffix(o.logs["stderr"], "err\n") {
			t.Errorf("%s = %v %v, logs %q; want %v", name, got, o.err, o.logs, want)
		}
	}
	if o := k.invoke("Host", "server", "exec", server, in("echo why; exit 3"), t.TempDir()); reason(o) != "ExitCode" || o.logs["stdout"] != "why\n" {
		t.Errorf("what fails = %v, logs %q; want what it wrote in the log", o.err, o.logs)
	}
	if o := k.invoke("Host", "server", "exec", server, map[string]any{"argv": []string{"no-such-program"}, "output": "string"}, t.TempDir()); reason(o) != "StartFailed" || o.logs["stdout"] != "" {
		t.Errorf("what is not there = %v, logs %q", o.err, o.logs)
	}
	if o := k.invoke("Host", "server", "exec", server, map[string]any{"argv": []string{"pwd"}, "workdir": "sub"}, t.TempDir()); reason(o) != ReasonWorkdirOnRemoteHost {
		t.Errorf("exec with workdir = %v, want it refused", o.err)
	}
	if o := k.invoke("Host", "server", "write", server, map[string]any{"path": "a", "content": "b"}, t.TempDir()); reason(o) != "NotSupported" || !strings.Contains(o.err["message"].(string), "not supported yet") {
		t.Errorf("write = %v, want it refused", o.err)
	}
}
