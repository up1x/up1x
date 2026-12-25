package cli_test

import (
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/object"
)

// save stores the Machine name with size through the API, as the web does.
func (w *ws) save(name string, size int64) {
	w.t.Helper()
	loc, err := w.location()
	if err != nil {
		w.t.Fatal(err)
	}
	c, err := daemon.Dial(w.t.Context(), loc)
	if err != nil {
		w.t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if err := c.Call(w.t.Context(), api.MethodHello, api.HelloParams{Surface: "web"}, nil); err != nil {
		w.t.Fatal(err)
	}
	m := object.Object{APIVersion: "machines.example.com/v1", Kind: "Machine", Metadata: object.Meta{Name: name}, Spec: map[string]any{"size": size}}
	if err := c.Call(w.t.Context(), api.MethodApply, api.ApplyParams{Objects: []object.Object{m}, SaveOnly: true}, &apply.Result{}); err != nil {
		w.t.Fatal(err)
	}
}

func TestHistoryAndRevertOfAnObjectOfTheFiles(t *testing.T) {
	t.Parallel()
	w := applied(t)
	w.write("up1x.yaml", strings.Replace(files()["up1x.yaml"], "size: 1", "size: 2", 1), 0o600)
	if r := w.up1x(opts{env: []string{"CLAUDECODE=1"}}, "apply"); r.code != 0 {
		t.Fatalf("apply as an agent = %d %q", r.code, r.stderr)
	}
	lines := strings.Split(w.must("history", "m/m1").stdout, "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[0], "REVISION   PRINCIPAL") ||
		!strings.HasPrefix(lines[1], "1          user:") || !strings.HasPrefix(lines[2], "2          agent:") || !strings.Contains(lines[2], "up1x.yaml") {
		t.Errorf("history printed\n%s\nwant a revision of the user, then one of the agent", strings.Join(lines, "\n"))
	}
	out := w.must("history", "m/m1", "--revision", "1").stdout
	if !strings.Contains(out, "spec:\n") || !strings.Contains(out, "size: 1\n") || out != w.must("history", "m/m1", "--revision", "1", "-o", "yaml").stdout {
		t.Errorf("history --revision 1 printed\n%s\nwant the spec of size 1", out)
	}
	r := w.up1x(opts{}, "revert", "m/m1", "--to", "1")
	if r.code != 2 || !strings.Contains(r.stderr, "change the file, or git revert it") || !strings.Contains(r.stderr, "/spec/size") {
		t.Errorf("revert of a field of up1x.yaml = %d %q, want 2 and what to do", r.code, r.stderr)
	}
	r = w.up1x(opts{}, "revert", "project/shop", "--to", "1")
	if r.code != 3 || !strings.Contains(r.stderr, "change the file, or git revert it") {
		t.Errorf("revert of the Project = %d %q, want 3 and what to do", r.code, r.stderr)
	}
}

func TestRevertWaitsForItsConverge(t *testing.T) {
	t.Parallel()
	w := applied(t)
	w.save("m2", 1)
	w.save("m2", 2)
	if r := w.must("revert", "m/m2", "--to", "1", "--save-only"); r.stdout != "update Machine/m2\n  replace /size 1\n" {
		t.Errorf("revert --save-only printed %q, want no Run", r.stdout)
	}
	r := w.must("revert", "m/m2", "--to", "2")
	if !strings.HasPrefix(r.stdout, "update Machine/m2 (apply)\n  replace /size 2\nMachine/m2 apply Succeeded in ") || !strings.Contains(r.stdout, "Succeeded") {
		t.Errorf("revert printed %q, want the converge Succeeded", r.stdout)
	}
	if out := w.must("get", "m/m2").stdout; !strings.Contains(out, "m2     2      ") {
		t.Errorf("after the revert, get printed\n%s\nwant size 2", out)
	}
	for _, args := range [][]string{
		{"history"},
		{"history", "m/"},
		{"revert", "m/", "--to", "1"},
		{"history", "m/m2", "--revision", "x"},
		{"history", "m/m2", "--revision", "99"},
		{"revert", "m/m2"},
		{"revert", "m/m2", "--to", "0"},
		{"revert", "m/m2", "--to", "99"},
	} {
		if r := w.up1x(opts{}, args...); r.code != 2 {
			t.Errorf("up1x %s = %d %q, want 2", strings.Join(args, " "), r.code, r.stderr)
		}
	}
}
