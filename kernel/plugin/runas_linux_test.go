package plugin_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/up1x/up1x/kernel/plugin"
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
	e := rootEnv(t, envOptions{runAs: "nobody", perms: []string{plugin.PermissionPrivileged, plugin.PermissionHostEnv}, host: plugin.HostEnv{Home: "/root", User: "root", Path: "/usr/bin:/bin"}})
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
	if env["USER"] != "nobody" || home == "/root" || env["PATH"] != "/usr/bin:/bin" {
		t.Errorf("env = %v, want the PATH of the user, USER nobody and a HOME of its own", env)
	}
	if err := os.WriteFile(filepath.Join(home, "probe"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(home); err != nil || info.Sys().(*syscall.Stat_t).Uid != 65534 {
		t.Errorf("HOME %s is not nobody's: %v", home, err)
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
	if env := envOf(t, root); env["HOME"] != "/root" || env["USER"] != "root" {
		t.Errorf("root instance env = %v, want the HOME and USER of the user", env)
	}

	// The folder of the instance that ran as nobody goes with it.
	e.m.Stop(t.Context())
	if _, err := os.Stat(filepath.Dir(home)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the folder of the instance is still there: %v", err)
	}
}

func TestRootKernelDropsRootEvenWithoutPrivileged(t *testing.T) {
	t.Parallel()
	e := rootEnv(t, envOptions{runAs: "65534"})
	if st := status(t, e.get()); st["Uid"] != "65534 65534 65534 65534" || st["NoNewPrivs"] != "1" {
		t.Errorf("Uid %q, NoNewPrivs %q", st["Uid"], st["NoNewPrivs"])
	}
	if _, err := e.m.GetRoot(t.Context(), "widgets"); err == nil || !strings.Contains(err.Error(), plugin.PermissionPrivileged) {
		t.Errorf("GetRoot of a plugin without privileged = %v, want it refused", err)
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
