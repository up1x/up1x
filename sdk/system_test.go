package sdk

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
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
	if p, err := SystemProgramPath("sh"); err != nil || filepath.Base(p) != "sh" {
		t.Errorf("SystemProgramPath(sh) = %s, %v, want a path that keeps the name", p, err)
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

func TestADotDotInALinkIsTakenAfterTheLinkBeforeIt(t *testing.T) {
	// hop leads into a folder that the check refuses, and a .. after it
	// stays there, whatever the text of the path says; via leads into one
	// it accepts. The paths are joined by hand, as filepath.Join would
	// take the .. away.
	base := t.TempDir()
	for _, d := range []string{"evil/inner", "good/inner"} {
		if err := os.MkdirAll(filepath.Join(base, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"prog", "evil/prog", "good/prog"} {
		if err := os.WriteFile(filepath.Join(base, f), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{
		"hop": "evil/inner", "via": "good/inner",
		"entry": "hop/../prog", "fine": "via/../prog", "abs": base + "/hop/../prog",
	} {
		if err := os.Symlink(target, filepath.Join(base, link)); err != nil {
			t.Fatal(err)
		}
	}
	refuseEvil := func(p string, _ fs.FileInfo) error {
		if strings.Contains(p, "evil") {
			return errors.New(p + " is refused")
		}
		return nil
	}
	for _, name := range []string{"entry", "abs"} {
		if got, _, err := resolveRootOnly(filepath.Join(base, name), refuseEvil); err == nil {
			t.Errorf("%s resolves to %s, want the refused folder of hop", name, got)
		}
	}
	want, err := filepath.EvalSymlinks(filepath.Join(base, "fine"))
	if err != nil {
		t.Fatal(err)
	}
	if got, _, err := resolveRootOnly(filepath.Join(base, "fine"), refuseEvil); err != nil || got != want || !strings.HasSuffix(got, "/good/prog") {
		t.Errorf("fine resolves to %s, %v; want %s", got, err, want)
	}
	if _, _, err := resolveRootOnly(base+"/prog/..", refuseEvil); err == nil {
		t.Error("a .. after a file resolves")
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
		_, _, err := resolveRootOnly(d, rootOwned)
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
	} else if !strings.Contains(err.Error(), mine+" belongs to user 65534") || !strings.Contains(err.Error(), theirs+" belongs to user 65534") {
		t.Errorf("lookSystem(%s) = %v, want it to name each copy passed over and why", name, err)
	}
}

func TestRootFollowsLinksAsTheSystemDoesBeforeTrustingThem(t *testing.T) {
	if os.Geteuid() != 0 || os.Getenv("UP1X_TEST_ROOT") == "" {
		t.Skip("needs root in the container of make test-root")
	}
	// A folder of another user, under /tmp, holds a program; one of root
	// of the same name is where the text of the path leads.
	evil := filepath.Join(t.TempDir(), "evil")
	if err := os.MkdirAll(filepath.Join(evil, "inner"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(evil, 65534, 65534); err != nil {
		t.Fatal(err)
	}
	n := itoa(os.Getpid() % 10)
	at := func(name string) string { return filepath.Join("/usr/local/sbin", "up1x-"+name+"-"+n) }
	files := map[string]string{at("real"): "", filepath.Join(evil, "up1x-real-"+n): ""}
	links := map[string]string{
		at("hop"): filepath.Join(evil, "inner"),
		// The .. follows hop into the folder of the other user.
		at("dotdot"): "up1x-hop-" + n + "/../up1x-real-" + n,
		at("theirs"): "up1x-real-" + n,
	}
	for p := range files {
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Remove(p) })
	}
	for p, target := range links {
		if err := os.Symlink(target, p); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Remove(p) })
	}
	// A link that another user owns, as in a folder with the sticky bit.
	if err := os.Lchown(at("theirs"), 65534, 65534); err != nil {
		t.Fatal(err)
	}
	if got, err := lookSystem("up1x-real-" + n); err != nil || got != at("real") {
		t.Errorf("lookSystem of a program of root = %s, %v", got, err)
	}
	for _, name := range []string{"dotdot", "theirs"} {
		if got, err := lookSystem("up1x-" + name + "-" + n); err == nil {
			t.Errorf("lookSystem through the link %s = %s, want an error", name, got)
		} else if !strings.Contains(err.Error(), "belongs to user 65534") {
			t.Errorf("lookSystem through the link %s: %v, want it to say who owns what it passed over", name, err)
		}
	}
}

func TestRootChecksTheInterpreterOfAScriptAsTheScriptItself(t *testing.T) {
	if os.Geteuid() != 0 || os.Getenv("UP1X_TEST_ROOT") == "" {
		t.Skip("needs root in the container of make test-root")
	}
	n := itoa(os.Getpid() % 10)
	at := func(dir, name string) string { return filepath.Join(dir, "up1x-"+name+"-"+n) }
	write := func(p, content string, uid int) {
		t.Helper()
		if err := os.WriteFile(p, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Remove(p) })
		if err := os.Chown(p, uid, uid); err != nil {
			t.Fatal(err)
		}
	}
	// An interpreter that another user may change, and a script in the
	// first folder that names it; a script of the same name in a later
	// folder names one of root.
	theirs := filepath.Join(t.TempDir(), "interp")
	write(theirs, "#!/bin/sh\n", 65534)
	write(at("/usr/local/sbin", "script"), "#!"+theirs+"\n", 0)
	write(at("/usr/sbin", "script"), "#!/bin/sh -e\n", 0)
	// A script that env starts a program of another user for.
	write(at("/usr/local/sbin", "env"), "#!/usr/bin/env up1x-tool-"+n+"\n", 0)
	write(at("/usr/local/bin", "tool"), "#!/bin/sh\n", 65534)
	// Scripts, each the interpreter of the next, one too many.
	chain := "/bin/sh"
	for i := range 5 {
		p := at("/usr/local/sbin", "chain"+itoa(i))
		write(p, "#!"+chain+"\n", 0)
		chain = p
	}
	if got, err := lookSystem("up1x-script-" + n); err != nil || got != at("/usr/sbin", "script") {
		t.Errorf("lookSystem = %s, %v; want %s, passing over the script whose interpreter others may change", got, err, at("/usr/sbin", "script"))
	}
	for name, want := range map[string]string{
		"chain3": "",
		"chain4": "leads through more than 4 scripts",
		"env":    "starts through /usr/bin/env: " + at("/usr/local/bin", "tool") + " belongs to user 65534",
	} {
		got, err := lookSystem("up1x-" + name + "-" + n)
		switch {
		case want == "" && err != nil:
			t.Errorf("lookSystem(%s) = %v", name, err)
		case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
			t.Errorf("lookSystem(%s) = %s, %v; want an error saying %s", name, got, err, want)
		}
	}
	if err := os.Remove(at("/usr/sbin", "script")); err != nil {
		t.Fatal(err)
	}
	if _, err := SystemProgram("up1x-script-" + n); err == nil || !strings.Contains(err.Error(), "the interpreter of the script "+at("/usr/local/sbin", "script")+": "+theirs+" belongs to user 65534") {
		t.Errorf("SystemProgram = %v, want it to say why the script was passed over", err)
	}
}
