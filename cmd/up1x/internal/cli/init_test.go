package cli_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/cmd/up1x/internal/bundled"
	"github.com/up1x/up1x/cmd/up1x/internal/cli"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/storeloc"
)

// newEmpty makes a folder named name for the commands of w to run in, in place of
// its workspace.
func (w *ws) newEmpty(name string) {
	w.t.Helper()
	w.dir = filepath.Join(w.home(), name)
	if err := os.Mkdir(w.dir, 0o700); err != nil {
		w.t.Fatal(err)
	}
}

// names returns the names in the folder dir.
func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func TestFromAnEmptyFolderToTheFirstCommand(t *testing.T) {
	w := newWSInProcess(t)
	w.newEmpty("Toko Kopi")
	// up1x keeps nothing in the folders that these name.
	for _, name := range []string{"XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		t.Setenv(name, filepath.Join(w.home(), "xdg"))
	}

	// Without a workspace the commands name init.
	if r := w.up1x(opts{}, "status"); r.code != cli.ExitUsage || !strings.Contains(r.stderr, "no workspace found") || !strings.Contains(r.stderr, "up1x init") {
		t.Errorf("status in an empty folder = %d %q, want up1x init named", r.code, r.stderr)
	}
	state := names(t, filepath.Join(w.home(), ".up1x", "stores"))
	r := w.up1x(opts{env: []string{"CLAUDECODE=1"}}, "init")
	if r.code != 0 || !strings.HasSuffix(r.stdout, "\n  up1x apply\n  up1x run hello\n") || r.stderr != "" {
		t.Fatalf("init = %d %q %q, want the commands to run next", r.code, r.stdout, r.stderr)
	}
	if got := names(t, w.dir); len(got) != 1 || got[0] != "up1x.yaml" {
		t.Errorf("init wrote %q, want up1x.yaml alone", got)
	}
	if got := names(t, filepath.Join(w.home(), ".up1x", "stores")); len(got) != len(state) {
		t.Errorf("init left %q in the stores, which had %q", got, state)
	}

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	start := func(dir string) {
		t.Helper()
		loc, err := storeloc.Find(dir)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
		done := make(chan error, 1)
		go func() {
			done <- daemon.Run(ctx, daemon.Options{Dir: dir, Entry: "up1x.yaml", Version: "1.0.0", Program: self, Keyring: secret.NoKeyring{}, Bundles: bundled.Packages()})
		}()
		t.Cleanup(func() {
			cancel()
			if err := <-done; err != nil {
				t.Errorf("kernel: %v", err)
			}
		})
		for deadline := time.Now().Add(time.Minute); ; time.Sleep(10 * time.Millisecond) {
			if _, ok, _ := daemon.ReadInfo(loc.Dir); ok {
				break
			}
			if time.Now().After(deadline) || len(done) > 0 {
				t.Fatal("the kernel does not start")
			}
		}
	}
	start(w.dir)
	// Of the first apply the user is asked once, at a terminal.
	if r := w.up1x(opts{terminal: true, stdin: "y\n"}, "apply"); r.code != 0 {
		t.Fatalf("apply = %d %q %q, want it done after a yes", r.code, r.stdout, r.stderr)
	}
	if r := w.must("check"); r.stdout != "✓ no errors\n" {
		t.Errorf("check = %q, want nothing", r.stdout)
	}
	if r := w.must("run", "command/hello"); r.stdout != "hello from up1x\n" {
		t.Errorf("run = %q %q, want its output without an approval", r.stdout, r.stderr)
	}

	// The example that is a comment is a workspace too without the marks.
	file := filepath.Join(w.dir, "up1x.yaml")
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	head, example, ok := strings.Cut(string(data), "# services:\n")
	if !ok {
		t.Fatalf("up1x.yaml is\n%s\nwant a Service as a comment", data)
	}
	text := head + "services:\n"
	for line := range strings.Lines(example) {
		text += strings.TrimPrefix(line, "# ")
	}
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	w.must("trust")
	if r := w.must("check"); r.stdout != "✓ no errors\n" {
		t.Errorf("check of\n%s\n= %q, want no error", text, r.stdout)
	}
	if out := w.must("expand").stdout; !strings.Contains(out, "kind: Service") {
		t.Errorf("expand = %q, want the Service", out)
	}

	// The workspace of the user starts the same way, from any folder.
	if r := w.up1x(opts{}, "status", "-g"); r.code != cli.ExitUsage || !strings.Contains(r.stderr, "up1x -g init") {
		t.Errorf("status -g = %d %q, want up1x -g init named", r.code, r.stderr)
	}
	if r := w.must("init", "-g"); !strings.HasSuffix(r.stdout, "\n  up1x -g apply\n  up1x -g run hello\n") {
		t.Errorf("init -g = %q, want the commands to run next", r.stdout)
	}
	start(filepath.Join(w.home(), ".up1x", "global"))
	w.must("trust", "-g")
	w.must("apply", "-g")
	if r := w.must("run", "-g", "hello"); r.stdout != "hello from up1x\n" {
		t.Errorf("run -g = %q %q, want the output of the command", r.stdout, r.stderr)
	}
	for _, name := range names(t, w.home()) {
		if name == "xdg" || name == ".config" || name == ".local" || name == ".cache" {
			t.Errorf("up1x made %s in the home folder", name)
		}
	}
}

func TestInitNeverChangesAnEntryFile(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	for i, name := range []string{"up1x.yaml", "up1x.yml"} {
		w.newEmpty(fmt.Sprint("w", i))
		const content = "not even a workspace\n"
		w.write(name, content, 0o600)
		if r := w.up1x(opts{}, "init"); r.code != cli.ExitUsage || !strings.Contains(r.stderr, name+" is there already") {
			t.Errorf("init beside %s = %d %q, want 2", name, r.code, r.stderr)
		}
		if data, err := os.ReadFile(filepath.Join(w.dir, name)); err != nil || string(data) != content || len(names(t, w.dir)) != 1 {
			t.Errorf("after init the folder has %q and %s holds %q (%v), want it as it was", names(t, w.dir), name, data, err)
		}
	}
	// A link that leads nowhere is not written through.
	w.newEmpty("link")
	if err := os.Symlink(filepath.Join(w.home(), "elsewhere"), filepath.Join(w.dir, "up1x.yaml")); err != nil {
		t.Fatal(err)
	}
	if r := w.up1x(opts{}, "init"); r.code != cli.ExitUsage {
		t.Errorf("init over a link = %d %q, want 2", r.code, r.stderr)
	}
	// Of two at the same time, one writes the file.
	w.newEmpty("both")
	codes := make(chan int, 2)
	for range 2 {
		go func() { codes <- w.up1x(opts{}, "init").code }()
	}
	if a, b := <-codes, <-codes; a+b != cli.ExitUsage {
		t.Errorf("two inits = %d and %d, want one to succeed", a, b)
	}
	for _, args := range [][]string{{"init", "-f", "x.yaml"}, {"init", "--context", "team"}} {
		w.newEmpty("no-" + strings.TrimLeft(args[1], "-"))
		if r := w.up1x(opts{}, args...); r.code != cli.ExitUsage || !strings.Contains(r.stderr, "cannot be given") {
			t.Errorf("%v = %d %q, want 2", args, r.code, r.stderr)
		}
		if got := names(t, w.dir); len(got) > 0 {
			t.Errorf("%v wrote %q, want nothing", args, got)
		}
	}
}

func TestInitWithinAWorkspaceWarnsAndQuotesANameThatIsANumber(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	outer := filepath.Join(w.dir, "up1x.yaml")
	w.dir = filepath.Join(w.dir, "2026")
	if err := os.Mkdir(w.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	r := w.up1x(opts{}, "init")
	if r.code != 0 || !strings.Contains(r.stderr, "warning: this folder was in the workspace of "+outer) {
		t.Errorf("init = %d %q, want a warning of the workspace around it", r.code, r.stderr)
	}
	data, err := os.ReadFile(filepath.Join(w.dir, "up1x.yaml"))
	if err != nil || !strings.Contains(string(data), `project: { name: "2026" }`) {
		t.Errorf("up1x.yaml = %q (%v), want the name as a string", data, err)
	}
}
