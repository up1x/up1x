package sdk

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSudoIsNeverTakenFromThePATHOfTheUser(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"sudo", "ssh", "sh"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	for _, name := range []string{"sudo", "ssh", "sh"} {
		got, err := SystemProgram(name)
		if strings.HasPrefix(got, dir) {
			t.Errorf("SystemProgram(%s) = %s, the one in the PATH of the user", name, got)
		}
		// One of the system, where there is one, is found.
		if err != nil && inSystemDirs(name) {
			t.Errorf("SystemProgram(%s) = %v, want the one of the system", name, err)
		}
	}
	if got, _ := realSystem().sudo(); strings.HasPrefix(got, dir) {
		t.Errorf("Sudo runs %s, the sudo in the PATH of the user", got)
	}
}

// inSystemDirs reports whether a file name is in a folder of SystemDirs.
func inSystemDirs(name string) bool {
	for dir := range strings.FieldsSeq(SystemDirs) {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			return true
		}
	}
	return false
}

func TestSystemProgramsAreOnlyThoseRootAloneCanChange(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root owns the files it makes")
	}
	dir := t.TempDir()
	mine := filepath.Join(dir, "tool")
	if err := os.WriteFile(mine, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	sh, err := SystemProgram("sh")
	if err != nil {
		t.Fatal(err)
	}
	// A link that the user may replace leads to a file of root.
	link := filepath.Join(dir, "link")
	if err := os.Symlink(sh, link); err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]string{"a file of the user": mine, "a link in a folder of the user": link} {
		if got, err := rootOnly(p); err == nil {
			t.Errorf("%s: rootOnly = %s, want an error", name, got)
		}
	}
	if got, err := rootOnly(sh); err != nil || got != sh {
		t.Errorf("rootOnly(%s) = %s, %v", sh, got, err)
	}
	if _, err := SystemProgram("up1x-no-such-program"); err == nil || !strings.Contains(err.Error(), SystemDirs) {
		t.Errorf("a missing program = %v, want an error naming the folders", err)
	}
}

func TestRootProgramsGetTheEnvironmentOfRoot(t *testing.T) {
	env := map[string]string{}
	for _, kv := range rootEnv() {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}
	if env["USER"] != "root" || env["HOME"] == "" || env["HOME"] == os.Getenv("HOME") && os.Geteuid() != 0 {
		t.Errorf("rootEnv = %v, want USER root and the home of root", env)
	}
	// PATH holds the folders of SystemDirs that only root can change, in
	// their order.
	path := filepath.SplitList(env["PATH"])
	if !slices.Contains(path, "/usr/bin") {
		t.Errorf("PATH %s lacks /usr/bin", env["PATH"])
	}
	all := strings.Fields(SystemDirs)
	for i, d := range path {
		resolved, err := filepath.EvalSymlinks(d)
		if err == nil {
			err = rootFolders(resolved)
		}
		if err != nil || !slices.Contains(all, d) || i > 0 && slices.Index(all, d) < slices.Index(all, path[i-1]) {
			t.Errorf("PATH %s has %s: %v", env["PATH"], d, err)
		}
	}
	t.Setenv("PATH", t.TempDir())
	if p, err := lookSystem("sh"); err != nil || !strings.HasSuffix(p, "/sh") || !strings.HasPrefix(p, "/") {
		t.Errorf("lookSystem(sh) = %s, %v", p, err)
	}
	if p, err := lookSystem("./x"); err != nil || p != "./x" {
		t.Errorf("lookSystem(./x) = %s, %v", p, err)
	}
}

// rootSudoWorld is the kernel end of a plugin that runs as root, whose one
// action runs c through Sudo, which then runs it without sudo.
func rootSudoWorld(t *testing.T, c SudoCommand) *sudoWorld {
	t.Helper()
	if os.Geteuid() != 0 || os.Getenv("UP1X_TEST_ROOT") == "" {
		t.Skip("needs root in the container of make test-root")
	}
	s := NewServer(Info{Name: "test", Kinds: []string{"Widget"}})
	s.Action("Widget", "root", func(ctx context.Context, r *Request) (*Result, error) {
		code, err := runSudo(ctx, r, c, realSystem())
		if err != nil {
			return nil, err
		}
		return &Result{Outputs: map[string]any{"exitCode": json.Number(itoa(code))}}, nil
	})
	return &sudoWorld{t: t, dir: t.TempDir(), k: start(t, s)}
}

func TestRootRunsProgramsWithTheEnvironmentOfRootAndNotThatOfThePlugin(t *testing.T) {
	// The plugin has the variables of a user, as it would where env.allow
	// named them, and a folder of the user first in PATH with a program
	// of the same name as one of the system.
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "id"), []byte("#!/bin/sh\necho planted\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", "/home/budi/tmp")
	t.Setenv("HOME", "/home/budi")
	t.Setenv("USER", "budi")
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	w := rootSudoWorld(t, SudoCommand{
		Argv: []string{"sh", "-c", `printf '%s|%s|%s|%s|%s|' "${TMPDIR-none}" "$HOME" "$USER" "$PATH" "$A"; id -u`},
		Env:  map[string]string{"A": "from-run"},
	})
	want := "none|/root|root|" + SystemPath() + "|from-run|0\n"
	if o := w.invoke(); o.reason != "" || o.stdout != want {
		t.Errorf("outcome = %+v, want stdout %q", o, want)
	}
}

func TestRootLooksForProgramsOnlyWhereRootAloneCanChangeThem(t *testing.T) {
	if os.Geteuid() != 0 || os.Getenv("UP1X_TEST_ROOT") == "" {
		t.Skip("needs root in the container of make test-root")
	}
	// The first folder has one that another user may change, the next one
	// that only root may.
	name := "up1x-probe-" + itoa(os.Getpid()%10)
	mine, theirs := filepath.Join("/usr/sbin", name), filepath.Join("/usr/local/sbin", name)
	for p, uid := range map[string]int{mine: 0, theirs: 65534} {
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Remove(p) })
		if err := os.Chown(p, uid, uid); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := lookSystem(name); err != nil || got != mine {
		t.Errorf("lookSystem(%s) = %s, %v; want %s", name, got, err, mine)
	}
	if err := os.Chown(mine, 65534, 65534); err != nil {
		t.Fatal(err)
	}
	if got, err := lookSystem(name); err == nil {
		t.Errorf("lookSystem(%s) = %s with only copies others can change, want an error", name, got)
	}
}
