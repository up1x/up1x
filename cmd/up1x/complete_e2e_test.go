package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// completes returns what up1x offers a shell for the last of args, each with its
// description after a tab.
func (w *world) completes(args ...string) []string {
	w.t.Helper()
	r := w.must(append([]string{"__complete"}, args...)...)
	// The scripts read the last line, which says that these are no names of files, and
	// leave out standard error, where Cobra repeats it.
	out, ok := strings.CutSuffix(r.stdout, ":4\n")
	if !ok || r.stderr != "Completion ended with directive: ShellCompDirectiveNoFileComp\n" {
		w.t.Fatalf("the completion of %q is %q and says %q, want names of objects alone", args, r.stdout, r.stderr)
	}
	return strings.Split(strings.TrimSuffix(out, "\n"), "\n")
}

func (w *world) wantCompletes(want []string, args ...string) {
	w.t.Helper()
	if got := w.completes(args...); !slices.Equal(got, want) {
		w.t.Errorf("the completion of %q is %q, want %q", args, got, want)
	}
}

// everyFile returns the path of each file and folder in the home folder of w.
func (w *world) everyFile() []string {
	w.t.Helper()
	var out []string
	err := filepath.WalkDir(filepath.Dir(w.repo), func(p string, _ fs.DirEntry, err error) error {
		out = append(out, p)
		return err
	})
	if err != nil {
		w.t.Fatal(err)
	}
	return out
}

func TestTabCompletesTheNamesOfWhatTheFilesDeclare(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.newFolder("shop", map[string]string{
		"up1x.yaml": "up1x: 1\nproject: { name: shop }\ninclude: [\"more/*.yaml\"]\nlamps: { desk: { lit: true } }\n" +
			"commands:\n  hello: { description: \"Say\\thello.\\nTwice.\", argv: [echo, hi] }\n  held: { argv: [echo, held] }\n  retry: { argv: [echo, again] }\n" +
			"workflows:\n  held: { steps: [{ name: one, target: command/hello, action: run }] }\n  nightly: { steps: [{ name: one, target: command/hello, action: run }] }\n" +
			"services:\n  web: { backend: process, command: [sleep, \"60\"] }\n",
		"more/db.yaml": "apiVersion: runtime.up1x.dev/v1alpha1\nkind: Service\nmetadata: { name: db }\nspec: { backend: process, command: [sleep, \"60\"] }\n---\n" +
			commandManifest("job") + "---\napiVersion: lamps.example.com/v1\nkind: Lamp\nmetadata: { name: floor }\nspec: {}\n---\n" + overlayManifest("hello"),
	})
	before := w.everyFile()

	const retry = "retry\tRun again what a Run that did not succeed ran"
	w.wantCompletes([]string{retry, "held", "hello\tSay hello.", "job", "nightly"}, "run", "")
	w.wantCompletes([]string{"held", "hello\tSay hello."}, "run", "he")
	w.wantCompletes([]string{"cmd/held", "cmd/hello\tSay hello."}, "run", "cmd/he")
	w.wantCompletes([]string{"command/retry"}, "run", "command/r")
	w.wantCompletes([]string{""}, "run", "we")
	for _, command := range []string{"get", "logs", "cancel", "delete", "stop", "start", "history"} {
		w.wantCompletes([]string{"service/db", "service/web"}, command, "service/")
		w.wantCompletes([]string{"service/db", "service/web"}, command, "se")
	}
	w.wantCompletes([]string{"svc/web"}, "get", "svc/w")
	w.wantCompletes([]string{"overlay/patch-hello"}, "get", "over")
	w.wantCompletes([]string{""}, "get", "lamp")
	w.wantCompletes([]string{""}, "get", "nothing/")
	w.wantCompletes([]string{"service/web"}, "delete", "service/db", "service/")

	// What follows the name is no object: a shell offers files, as before.
	if r := w.must("__complete", "run", "hello", "--", ""); r.stdout != ":0\n" {
		t.Errorf("the completion after -- is %q, want that of the shell", r.stdout)
	}
	// The objects of a server are not those of these files.
	if r := w.must("__complete", "--context", "team", "run", "he"); r.stdout != ":4\n" {
		t.Errorf("the completion with --context is %q, want nothing", r.stdout)
	}
	if after := w.everyFile(); !slices.Equal(after, before) {
		t.Errorf("the completions left %q, want what was there: %q", after, before)
	}
}

func TestTabCompletesFromTheWorkspaceThatTheFlagsChoose(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	command := func(name string) string {
		return "up1x: 1\nproject: { name: " + name + " }\ncommands: { of-" + name + ": { argv: [echo] } }\n"
	}
	home := filepath.Dir(w.cfg)
	for _, dir := range []string{"global", "projects/lamps"} {
		if err := os.MkdirAll(filepath.Join(home, dir), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, dir, "up1x.yaml"), []byte(command(filepath.Base(dir))), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	w.newFolder("shop", map[string]string{"up1x.yaml": command("shop"), "other.yaml": command("other"), "sub/up1x.yaml": command("sub")})
	before := w.everyFile()
	for flags, want := range map[string]string{"": "of-shop", "-g": "of-global", "-p lamps": "of-lamps", "-C sub": "of-sub", "-f other.yaml": "of-other"} {
		w.wantCompletes([]string{want}, append(strings.Fields(flags), "run", "o")...)
		w.wantCompletes([]string{"command/" + want}, append(append([]string{"get"}, strings.Fields(flags)...), "command/")...)
	}
	if after := w.everyFile(); !slices.Equal(after, before) {
		t.Errorf("the completions left %q, want what was there: %q", after, before)
	}
}

func TestTabOffersNothingWithoutAWorkspaceThatLoads(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.newFolder("broken", map[string]string{"up1x.yaml": "up1x: 1\nproject: { name: shop }\ncommands: { hello: { argv: [\n"})
	before := w.everyFile()
	w.wantCompletes([]string{""}, "run", "h")
	w.wantCompletes([]string{""}, "get", "command/")
	w.wantCompletes([]string{""}, "-p", "nobody", "run", "h")
	w.ws = filepath.Dir(w.ws)
	w.wantCompletes([]string{""}, "run", "h")
	if after := w.everyFile(); !slices.Equal(after, before) {
		t.Errorf("the completions left %q, want what was there: %q", after, before)
	}
}

func TestTabCompletesTheCommandThatInitWrote(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.newFolder("shop", nil)
	w.must("init")
	w.wantCompletes([]string{"hello\tSay hello."}, "run", "h")
	if _, err := os.Stat(filepath.Join(w.ws, ".up1x")); err == nil {
		t.Error("the completion started a kernel")
	}
}
