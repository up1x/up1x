package plugin_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/tools"
)

// The tests here need a kernel that runs as root, so they run only in the
// container of make test-root.

func rootEnv(t *testing.T, o envOptions) *env {
	t.Helper()
	if os.Getuid() != 0 || os.Getenv("UP1X_TEST_ROOT") == "" {
		t.Skip("needs root in the container of make test-root")
	}
	e := newEnv(t, o)
	// Others may reach and execute the program, but not list its folders.
	if err := os.Chmod(e.spec.Program, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{filepath.Dir(e.spec.Program), filepath.Dir(filepath.Dir(e.spec.Program))} {
		if err := os.Chmod(d, 0o711); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

// status returns the lines of /proc/self/status of the instance, by name.
func status(t *testing.T, i *plugin.Instance) map[string]string {
	t.Helper()
	res, err := invoke(t.Context(), i, map[string]any{"do": "procstatus"})
	if err != nil {
		t.Fatal(err)
	}
	s, _ := res.Outputs["status"].(string)
	out := map[string]string{}
	for line := range strings.Lines(s) {
		k, v, _ := strings.Cut(strings.TrimSpace(line), ":")
		out[k] = strings.Join(strings.Fields(v), " ")
	}
	return out
}

func TestRootKernelRunsPluginsAsRunAs(t *testing.T) {
	t.Parallel()
	// env.allow may name variables that the kernel sets itself for an
	// instance that runs as runAs; they do not reach it.
	host := plugin.HostEnv{Home: "/home/budi", User: "budi", Path: "/home/budi/bin:/usr/bin:/bin", Allowed: map[string]string{
		"HOME": "/home/budi", "TMPDIR": "/home/budi/tmp", "USER": "budi", "PATH": "/home/budi/bin", "FOO": "bar",
	}}
	e := rootEnv(t, envOptions{runAs: "nobody", perms: []string{plugin.PermissionPrivileged, plugin.PermissionHostEnv}, host: host})
	// A folder of the PATH of root that others may write is left out of the
	// PATH of both instances: /run/wrappers/bin, where it is not there
	// already.
	open := ""
	if _, err := os.Lstat("/run/wrappers/bin"); errors.Is(err, os.ErrNotExist) {
		open = "/run/wrappers/bin"
		if err := os.MkdirAll(open, 0o755); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll("/run/wrappers") })
		chmod(t, open, 0o777)
	}
	var rootDirs []string
	for _, d := range []string{"/run/wrappers/bin", "/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin"} {
		if rootOnlyByMode(d) {
			rootDirs = append(rootDirs, d)
		}
	}
	wantPath := strings.Join(rootDirs, ":")
	i := e.get()
	st := status(t, i)
	want := map[string]string{"Uid": "65534 65534 65534 65534", "Gid": "65534 65534 65534 65534", "Groups": "", "CapPrm": "0000000000000000", "CapEff": "0000000000000000", "CapAmb": "0000000000000000", "NoNewPrivs": "1"}
	for k, v := range want {
		if st[k] != v {
			t.Errorf("%s = %q, want %q", k, st[k], v)
		}
	}
	env := envOf(t, i)
	home, _ := env["HOME"].(string)
	tmp, _ := env["TMPDIR"].(string)
	// Its PATH is that of root, never one of the user, which would find
	// programs that the user may change, such as ~/bin/ls.
	if env["USER"] != "nobody" || env["PATH"] != wantPath || env["FOO"] != "bar" ||
		filepath.Dir(home) != filepath.Dir(tmp) || filepath.Base(home) != "home" || filepath.Base(tmp) != "tmp" {
		t.Errorf("env = %v, want the PATH %s of root, FOO of the user, USER nobody and a HOME and TMPDIR of its own", env, wantPath)
	}
	if f := i.Process().Forwarded; strings.Join(f, ",") != "FOO" {
		t.Errorf("forwarded = %v, want FOO only", f)
	}
	// Root keeps the folder of the instance, which nobody may only pass
	// through, and nobody owns its HOME and TMPDIR.
	for p, want := range map[string]struct {
		uid  uint32
		mode os.FileMode
	}{filepath.Dir(home): {0, 0o711}, home: {65534, 0o700}, tmp: {65534, 0o700}} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if uid := info.Sys().(*syscall.Stat_t).Uid; uid != want.uid || info.Mode().Perm() != want.mode {
			t.Errorf("%s: owner %d, mode %04o, want %d and %04o", p, uid, info.Mode().Perm(), want.uid, want.mode)
		}
	}

	root, err := e.m.GetRoot(t.Context(), "widgets")
	if err != nil {
		t.Fatal(err)
	}
	if root == i || !root.Root() || i.Root() {
		t.Fatalf("GetRoot = %p (root %t), Get = %p (root %t): want two instances", root, root.Root(), i, i.Root())
	}
	if st := status(t, root); !strings.HasPrefix(st["Uid"], "0 ") || st["NoNewPrivs"] != "0" {
		t.Errorf("root instance: Uid %q, NoNewPrivs %q", st["Uid"], st["NoNewPrivs"])
	}
	// It reads no file and finds no program of the user: it has the HOME
	// and USER of root and a PATH of folders of root, as sudo sets them.
	// Its TMPDIR is a folder of its own, which root owns, even when
	// env.allow names TMPDIR.
	env = envOf(t, root)
	rootTmp, _ := env["TMPDIR"].(string)
	if env["HOME"] != "/root" || env["USER"] != "root" || env["FOO"] != "bar" || rootTmp == "/home/budi/tmp" || filepath.Base(rootTmp) != "tmp" ||
		env["PATH"] != wantPath {
		t.Errorf("root instance env = %v, want the HOME, USER and PATH %s of root, a TMPDIR of its own and FOO of the user", env, wantPath)
	}
	if path, _ := env["PATH"].(string); open != "" && slices.Contains(filepath.SplitList(path), open) {
		t.Errorf("PATH %s holds %s, which others may write", env["PATH"], open)
	}
	if info, err := os.Stat(rootTmp); err != nil || info.Sys().(*syscall.Stat_t).Uid != 0 {
		t.Errorf("TMPDIR of the root instance %s: %v, want a folder of root", rootTmp, err)
	}
	if f := root.Process().Forwarded; strings.Join(f, ",") != "FOO" {
		t.Errorf("root instance forwarded = %v, want FOO only", f)
	}

	// The folder of the instance that ran as nobody goes with it.
	e.m.Stop(t.Context())
	if _, err := os.Stat(filepath.Dir(home)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the folder of the instance is still there: %v", err)
	}
}

// rootOnlyByMode reports whether root alone may change the folder d and
// each folder above it, with every link resolved, by owner and mode.
func rootOnlyByMode(d string) bool {
	p, err := filepath.EvalSymlinks(d)
	if err != nil {
		return false
	}
	for ; ; p = filepath.Dir(p) {
		info, err := os.Stat(p)
		if err != nil || info.Sys().(*syscall.Stat_t).Uid != 0 || info.Mode().Perm()&0o022 != 0 && info.Mode()&os.ModeSticky == 0 {
			return false
		}
		if p == "/" {
			return true
		}
	}
}

func TestRootKernelDropsRootEvenWithoutPrivileged(t *testing.T) {
	t.Parallel()
	e := rootEnv(t, envOptions{runAs: "65534"})
	if _, err := e.m.GetRoot(t.Context(), "widgets"); !errors.Is(err, plugin.ErrNotPrivileged) {
		t.Errorf("GetRoot of a plugin without privileged = %v, want it refused", err)
	}
	// The refusal is no fault: the plugin serves other calls at once.
	if st := status(t, e.get()); st["Uid"] != "65534 65534 65534 65534" || st["NoNewPrivs"] != "1" {
		t.Errorf("Uid %q, NoNewPrivs %q", st["Uid"], st["NoNewPrivs"])
	}
	// Without host-env, its PATH is the folders of the system that only
	// root can change.
	if env := envOf(t, e.get()); env["PATH"] != "/usr/bin:/bin:/usr/sbin:/sbin" {
		t.Errorf("PATH = %v, want the folders of the system", env["PATH"])
	}
	if st := e.status(); st.RestartCount != 0 || st.LastError != "" {
		t.Errorf("status = %+v, want no fault", st)
	}
}

func TestRootKernelRefusesARunAsThatCannotBeUsed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, runAs string }{
		{"missing user", "up1x-no-such-user"},
		{"root", "root"},
		{"root by id", "0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := rootEnv(t, envOptions{runAs: tc.runAs})
			_, err := e.m.Get(t.Context(), "widgets")
			if de, ok := errors.AsType[*plugin.DropError](err); !ok || de.RunAs != tc.runAs {
				t.Fatalf("Get = %v, want a DropError", err)
			}
			if ps, _ := e.store.Processes(t.Context()); len(ps) != 0 {
				t.Errorf("processes = %v, want none started", ps)
			}
			// Not a fault of the plugin: it is neither stopped nor waiting.
			if st := e.status(); st.RestartCount != 0 || st.LastError != "" {
				t.Errorf("status = %+v", st)
			}
		})
	}
	for _, tc := range []struct {
		name string
		path func(program string) string
	}{
		{"program closed to the user", func(p string) string { return p }},
		{"folder closed to the user", filepath.Dir},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := rootEnv(t, envOptions{runAs: "nobody"})
			if err := os.Chmod(tc.path(e.spec.Program), 0o700); err != nil {
				t.Fatal(err)
			}
			_, err := e.m.Get(t.Context(), "widgets")
			if _, ok := errors.AsType[*plugin.DropError](err); !ok || !strings.Contains(err.Error(), tc.path(e.spec.Program)+", mode 0700, is closed to user nobody") {
				t.Errorf("Get = %v", err)
			}
		})
	}
}

func TestRootKernelStartsOnlyProgramsThatOnlyRootChanges(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// change makes the program of e unsafe, or not, and returns the
		// path the plugin names, and what the error says, if any.
		change func(t *testing.T, program string) (path, want string)
		// rootOnly says that only the instance that keeps root is checked
		// so, as the interpreter of a script runs as the script does.
		rootOnly bool
	}{
		{name: "program written by its group", change: func(t *testing.T, p string) (string, string) {
			chmod(t, p, 0o775)
			return p, p + ", mode 0775, may be written by group or others"
		}},
		{name: "program written by others", change: func(t *testing.T, p string) (string, string) {
			chmod(t, p, 0o757)
			return p, "may be written by group or others"
		}},
		{name: "program of another user", change: func(t *testing.T, p string) (string, string) {
			if err := os.Chown(p, 65534, 65534); err != nil {
				t.Fatal(err)
			}
			return p, p + " belongs to user 65534, not root"
		}},
		{name: "folder written by others", change: func(t *testing.T, p string) (string, string) {
			chmod(t, filepath.Dir(p), 0o777)
			return p, filepath.Dir(p) + ", mode 0777, may be written by group or others"
		}},
		{name: "sticky folder written by others", change: func(t *testing.T, p string) (string, string) {
			chmod(t, filepath.Dir(p), 0o777|os.ModeSticky)
			return p, ""
		}},
		{name: "link to a safe program", change: func(t *testing.T, p string) (string, string) {
			// The link may be in a folder that others write: the program
			// starts by its real path.
			dir := t.TempDir()
			chmod(t, dir, 0o777)
			link := filepath.Join(dir, "plugin")
			if err := os.Symlink(p, link); err != nil {
				t.Fatal(err)
			}
			return link, ""
		}},
		{name: "script with an interpreter of root", change: func(t *testing.T, p string) (string, string) {
			return rootScript(t, p, "#!/bin/sh\nexec "+p+"\n"), ""
		}},
		{name: "script with an interpreter of another user", change: func(t *testing.T, p string) (string, string) {
			interp := filepath.Join(t.TempDir(), "sh")
			if err := os.Symlink("/bin/sh", interp); err != nil {
				t.Fatal(err)
			}
			if err := os.Lchown(interp, 65534, 65534); err != nil {
				t.Fatal(err)
			}
			s := rootScript(t, p, "#!"+interp+"\nexec "+p+"\n")
			return s, "the interpreter of the script " + s + ": the symbolic link " + interp + " belongs to user 65534"
		}, rootOnly: true},
		{name: "script that env starts a program of another user for", change: func(t *testing.T, p string) (string, string) {
			found := rootScript(t, "/usr/bin/up1x-probe", "#!/bin/sh\n")
			t.Cleanup(func() { _ = os.Remove(found) })
			name := filepath.Base(found)
			if err := os.Chown(found, 65534, 65534); err != nil {
				t.Fatal(err)
			}
			s := rootScript(t, p, "#!/usr/bin/env "+name+"\n")
			return s, "the program that the script " + s + " starts through /usr/bin/env: the file " + found + " belongs to user 65534"
		}, rootOnly: true},
		{name: "scripts too deep", change: func(t *testing.T, p string) (string, string) {
			s := p
			for range 5 {
				s = rootScript(t, s, "#!"+s+"\n")
			}
			return s, "leads through more than 4 scripts"
		}, rootOnly: true},
		{name: "link to a program in a folder others write", change: func(t *testing.T, p string) (string, string) {
			chmod(t, filepath.Dir(p), 0o777)
			dir := t.TempDir()
			chmod(t, dir, 0o711)
			link := filepath.Join(dir, "plugin")
			if err := os.Symlink(p, link); err != nil {
				t.Fatal(err)
			}
			return link, "may be written by group or others"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := rootEnv(t, envOptions{runAs: "nobody", perms: []string{plugin.PermissionPrivileged}})
			var want string
			e.spec.Program, want = tc.change(t, e.spec.Program)
			gets := []func(context.Context, string) (*plugin.Instance, error){e.m.Get, e.m.GetRoot}
			if tc.rootOnly {
				gets = gets[1:]
			}
			for _, get := range gets {
				_, err := get(t.Context(), "widgets")
				if want == "" {
					if err != nil {
						t.Errorf("start = %v, want it started", err)
					}
					continue
				}
				if _, ok := errors.AsType[*plugin.UnsafeProgramError](err); !ok || !strings.Contains(err.Error(), want) {
					t.Errorf("start = %v, want an UnsafeProgramError saying %q", err, want)
				}
			}
			if want == "" {
				return
			}
			if ps, _ := e.store.Processes(t.Context()); len(ps) != 0 {
				t.Errorf("processes = %v, want none started", ps)
			}
			if st := e.status(); st.RestartCount != 0 {
				t.Errorf("status = %+v, want no fault", st)
			}
		})
	}
}

func TestRootKernelChecksTheInterpreterOnlyOfTheInstanceThatKeepsRoot(t *testing.T) {
	t.Parallel()
	// A plugin that runs as runAs may have an interpreter that someone else
	// owns, such as a python3 of the user that env finds: it runs as runAs
	// too. The instance that keeps root would run it as root.
	e := rootEnv(t, envOptions{runAs: "nobody", perms: []string{plugin.PermissionPrivileged}})
	found := rootScript(t, "/usr/bin/up1x-probe", "#!/bin/sh\nexec "+e.spec.Program+"\n")
	t.Cleanup(func() { _ = os.Remove(found) })
	if err := os.Chown(found, 65534, 65534); err != nil {
		t.Fatal(err)
	}
	e.spec.Program = rootScript(t, e.spec.Program, "#!/usr/bin/env -S A=1 "+filepath.Base(found)+" -u\n")
	if st := status(t, e.get()); st["Uid"] != "65534 65534 65534 65534" {
		t.Errorf("Uid %q, want the plugin to run as nobody", st["Uid"])
	}
	_, err := e.m.GetRoot(t.Context(), "widgets")
	if _, ok := errors.AsType[*plugin.UnsafeProgramError](err); !ok || !strings.Contains(err.Error(), "the file "+found+" belongs to user 65534") {
		t.Errorf("GetRoot = %v, want an UnsafeProgramError naming %s", err, found)
	}
}

// rootScript writes a script of root beside the program next, with content,
// and returns its path.
func rootScript(t *testing.T, next, content string) string {
	t.Helper()
	f, err := os.CreateTemp(filepath.Dir(next), "script-")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(content); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	chmod(t, f.Name(), 0o755)
	return f.Name()
}

func TestRootKernelTellsAFailedDropFromAFaultOfThePlugin(t *testing.T) {
	t.Parallel()
	// The wrapper finds, as nobody, that the program cannot use its TMPDIR.
	wrapper := filepath.Join(t.TempDir(), "wrapper")
	script(t, wrapper, "TMPDIR=/root exec '"+kerneltest.Self()+"' \"$@\"")
	e := rootEnv(t, envOptions{runAs: "nobody", manager: func(o *plugin.ManagerOptions) {
		o.Launcher = plugin.NewLauncher(plugin.LauncherOptions{Wrapper: wrapper, StateDir: t.TempDir(), RunAs: "nobody"})
	}})
	for range 2 {
		_, err := e.m.Get(t.Context(), "widgets")
		if de, ok := errors.AsType[*plugin.DropError](err); !ok || de.RunAs != "nobody" || !strings.Contains(err.Error(), "the plugin cannot use its TMPDIR /root: permission denied") {
			t.Fatalf("Get = %v, want a DropError with what the wrapper said", err)
		}
	}
	if st := e.status(); st.RestartCount != 0 || st.LastError != "" {
		t.Errorf("status = %+v, want no fault", st)
	}
	if n := e.lostCount(); n != 0 {
		t.Errorf("lost = %d", n)
	}
}

func TestRootKernelTakesNoExitOfAProgramForAFailedDrop(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, body string }{
		{"exit 1, as the wrapper", "echo 'drop root: not permitted' >&2\nexit 1"},
		{"exit 121", "exit 121"},
		{"writes to the descriptor of the wrapper", "echo 'drop root: not permitted' >&3\nexit 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := rootEnv(t, envOptions{runAs: "nobody"})
			script(t, e.spec.Program, tc.body)
			_, err := e.m.Get(t.Context(), "widgets")
			if _, ok := errors.AsType[*plugin.DropError](err); ok || err == nil {
				t.Errorf("Get = %v, want a fault of the plugin", err)
			}
			if _, err := e.m.Get(t.Context(), "widgets"); err == nil {
				t.Error("the plugin started again at once")
			} else if _, ok := errors.AsType[*plugin.BackoffError](err); !ok {
				t.Errorf("Get after the fault = %v, want a BackoffError", err)
			}
			if st := e.status(); st.RestartCount != 1 {
				t.Errorf("restartCount = %d, want 1", st.RestartCount)
			}
		})
	}
}

func TestRootKernelGivesProgramsNoDescriptorOfTheWrapper(t *testing.T) {
	t.Parallel()
	e := rootEnv(t, envOptions{runAs: "nobody"})
	wantNoExtraDescriptor(t, plugin.NewLauncher(plugin.LauncherOptions{Wrapper: kerneltest.Self(), StateDir: t.TempDir(), RunAs: "nobody"}), e.spec.Program)
}

func chmod(t *testing.T, p string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
}

func TestRootKernelKeepsTheFoldersOfTheRootInstanceToRoot(t *testing.T) {
	t.Parallel()
	e := rootEnv(t, envOptions{runAs: "nobody"})
	script(t, e.spec.Program, "read -r _")
	chmod(t, e.spec.Program, 0o755)
	elsewhere := t.TempDir()
	for name, tc := range map[string]struct {
		plant func(root string)
		want  string
	}{
		"a symbolic link": {func(root string) {
			if err := os.Symlink(elsewhere, root); err != nil {
				t.Fatal(err)
			}
		}, "is a symbolic link"},
		"a folder of another user": {func(root string) {
			if err := os.Mkdir(root, 0o777); err != nil {
				t.Fatal(err)
			}
			if err := os.Chown(root, 65534, 65534); err != nil {
				t.Fatal(err)
			}
		}, "belongs to user 65534"},
		"a folder of root that others may write": {func(root string) {
			if err := os.Mkdir(root, 0o755); err != nil {
				t.Fatal(err)
			}
			chmod(t, root, 0o777)
		}, "mode 0777, may be written by group or others"},
		// The folder of state lies in a folder of another user, who may
		// rename it and put another in its place.
		"under a folder of another user": {func(root string) {
			above := filepath.Dir(filepath.Dir(filepath.Dir(root)))
			if err := os.Chown(above, 65534, 65534); err != nil {
				t.Fatal(err)
			}
		}, "belongs to user 65534, not root; run the kernel with the HOME of root (sudo -H)"},
	} {
		t.Run(name, func(t *testing.T) {
			state := filepath.Join(t.TempDir(), "above", "state")
			if err := os.MkdirAll(state, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(state, "widgets"), 0o700); err != nil {
				t.Fatal(err)
			}
			tc.plant(filepath.Join(state, "widgets", "root"))
			l := plugin.NewLauncher(plugin.LauncherOptions{Wrapper: kerneltest.Self(), StateDir: state, RunAs: "nobody"})
			proc, err := l.Start(t.Context(), plugin.Program{Plugin: "widgets", Path: e.spec.Program, Permissions: []string{plugin.PermissionPrivileged}, Root: true})
			if err == nil {
				_ = proc.Kill()
				t.Fatal("the instance that keeps root started")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Start = %v, want it to say %q", err, tc.want)
			}
			if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
				t.Errorf("the instance made %v where the link points", entries)
			}
		})
	}
}

func TestRootKernelRunsToolsAsRunAsOrNotAtAll(t *testing.T) {
	if os.Getuid() != 0 || os.Getenv("UP1X_TEST_ROOT") == "" {
		t.Skip("needs root in the container of make test-root")
	}
	dir := t.TempDir()
	for d := dir; d != "/tmp" && d != "/"; d = filepath.Dir(d) {
		if err := os.Chmod(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	marker := filepath.Join(dir, "ran")
	// The tool prints the user it runs as as its version, and leaves a
	// mark whenever it runs.
	script := "#!/bin/sh\ntouch " + marker + " 2>/dev/null\necho \"id $(/usr/bin/id -u).0.0\"\n"
	for name, mode := range map[string]os.FileMode{"whoami": 0o755, "closed": 0o700} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(dir, name), mode); err != nil {
			t.Fatal(err)
		}
	}
	check := func(runAs string, tool kinds.Tool) *tools.Error {
		l := plugin.NewLauncher(plugin.LauncherOptions{Wrapper: kerneltest.Self(), StateDir: t.TempDir(), RunAs: runAs})
		c := tools.New(tools.Options{Path: dir, Home: "/root", Command: l.Command})
		ps, err := c.Problems(t.Context(), []kinds.Tool{tool})
		if err != nil {
			t.Fatal(err)
		}
		if len(ps) == 0 {
			return nil
		}
		return ps[0]
	}
	if p := check("nobody", kinds.Tool{Name: "whoami", Version: "=65534"}); p != nil {
		t.Fatalf("whoami as nobody = %+v, want it to run as 65534", p)
	}
	_ = os.Remove(marker)
	for name, tc := range map[string]struct {
		runAs string
		tool  kinds.Tool
		want  string
	}{
		"closed to runAs":    {"nobody", kinds.Tool{Name: "closed", Version: ">=0"}, "closed to user nobody"},
		"runAs that is none": {"no-such-user-up1x", kinds.Tool{Name: "whoami", Version: ">=0"}, "runAs user no-such-user-up1x"},
		"runAs that is root": {"root", kinds.Tool{Name: "whoami", Version: ">=0"}, "which drops nothing"},
		"no runAs at all":    {"", kinds.Tool{Name: "whoami", Version: ">=0"}, "without a runAs user"},
	} {
		p := check(tc.runAs, tc.tool)
		if p == nil || p.Reason != tools.ReasonVersionMismatch || !strings.Contains(p.Msg, tc.want) {
			t.Errorf("%s: problem = %+v, want %s saying %q", name, p, tools.ReasonVersionMismatch, tc.want)
		}
		if _, err := os.Stat(marker); err == nil {
			t.Errorf("%s: the tool ran", name)
			_ = os.Remove(marker)
		}
	}
}
