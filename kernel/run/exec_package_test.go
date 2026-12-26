package run_test

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/policy"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// execFiles are the files of a workspace that installs the Package exec of
// plugins/exec, with a stand-in for its program.
func execFiles(t *testing.T) map[string]string {
	t.Helper()
	files := map[string]string{
		"up1x.yaml":               "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/exec]\n",
		"pkgs/exec/bin/up1x-exec": "#!/bin/sh\n",
		"scripts/hello.txt":       "hello\n",
	}
	for _, f := range []string{"up1x-package.yaml", "defs/host.yaml", "defs/command.yaml", "objects/host-local.yaml"} {
		b, err := os.ReadFile(kerneltest.RepoFile(filepath.Join("plugins/exec", f)))
		if err != nil {
			t.Fatal(err)
		}
		files["pkgs/exec/"+f] = string(b)
	}
	return files
}

func TestExecPackageRunsCommandsThroughTheKernel(t *testing.T) {
	t.Parallel()
	for _, module := range []string{"plugins/exec", "sdk"} {
		if err := kerneltest.WatchModule(module); err != nil {
			t.Fatal(err)
		}
	}
	program, err := kerneltest.BuildProgram(t.Context(), "plugins/exec", ".", filepath.Join(t.TempDir(), "up1x-exec"))
	if err != nil {
		t.Fatal(err)
	}
	ws := kerneltest.Install(t, execFiles(t))
	objs := kerneltest.NewObjects(ws.Catalog)
	e := &invokeEnv{
		t: t, ws: ws, set: &policy.Set{}, objects: objs,
		store:    kerneltest.Store(t, store.Options{}),
		renderer: &render.Renderer{Catalog: ws.Catalog, Objects: objs},
	}
	var iv *run.Invoker
	e.plugins = plugin.NewManager(plugin.ManagerOptions{
		Launcher: plugin.NewLauncher(plugin.LauncherOptions{
			Wrapper: kerneltest.Self(), StateDir: t.TempDir(),
			Host: plugin.HostEnv{Home: os.Getenv("HOME"), User: "budi", Path: os.Getenv("PATH")},
		}),
		Store: e.store, Kernel: "0.1.0", Project: "shop",
		Lookup: func(name string) (plugin.Spec, bool) {
			for _, p := range ws.Packages {
				if p.Name() == name && p.Spec.Plugin != nil {
					return plugin.Spec{Name: name, Program: program, Roles: p.Spec.Plugin.Roles, Permissions: p.Spec.Plugin.Permissions}, true
				}
			}
			return plugin.Spec{}, false
		},
		Handler: jsonrpc.HandlerFunc(func(ctx context.Context, method string, params jsontext.Value) (any, error) {
			return iv.Handle(ctx, method, params)
		}),
	})
	t.Cleanup(func() { e.plugins.Stop(context.Background()) })
	iv = run.NewInvoker(run.InvokerOptions{Store: e.store, Catalog: ws.Catalog, Plugins: e.plugins, Workspace: ws.Dir})
	e.invoker = iv

	host := e.object("Host", "local")
	c := e.invoke(e.start(host, "probe", nil))
	wantPhase(t, c, kinds.PhaseSucceeded, "")
	out := e.record(host.Object.Key()).Object.Status["outputs"].(map[string]any)
	if out["os"] != runtime.GOOS || out["arch"] != runtime.GOARCH {
		t.Errorf("host outputs = %v", out)
	}

	c = e.invoke(e.start(host, "exec", map[string]any{"args": []any{"printf", "%s", "a b"}}))
	wantPhase(t, c, kinds.PhaseSucceeded, "")
	if got := logText(t, e, c); got != "a b" {
		t.Errorf("log = %q", got)
	}
	if c.Status.Outputs["exitCode"] != json.Number("0") {
		t.Errorf("outputs = %v", c.Status.Outputs)
	}

	cmd := e.objectSpec("Command", "hello", map[string]any{
		"script": `cat hello.txt; echo "$UP1X_INPUT_VERSI"`, "interpreter": []any{"sh"},
		"workdir": "scripts", "inputs": map[string]any{"type": "object", "properties": map[string]any{"versi": map[string]any{"type": "string"}}},
	})
	c = e.invoke(e.start(cmd, "run", map[string]any{"versi": "1.2"}))
	wantPhase(t, c, kinds.PhaseSucceeded, "")
	if got := logText(t, e, c); got != "hello\n1.2\n" {
		t.Errorf("log = %q", got)
	}
	if !strings.Contains(strings.Join(c.Status.ForwardedEnv, ","), "HOME") {
		t.Errorf("forwardedEnv = %v", c.Status.ForwardedEnv)
	}

	fail := e.objectSpec("Command", "three", map[string]any{"argv": []any{"sh", "-c", "exit 3"}})
	c = e.invoke(e.start(fail, "run", nil))
	wantPhase(t, c, kinds.PhaseFailed, "ExitCode")
	if d, _ := c.Status.Error.Details.(map[string]any); !strings.Contains(c.Status.Error.Message, "exit code 3") || d["exitCode"] != json.Number("3") {
		t.Errorf("error = %+v", c.Status.Error)
	}
	// The exit code stays with the Run in the Store.
	if d, _ := e.get(c.Record.Object.Metadata.Name).Status.Error.Details.(map[string]any); d["exitCode"] != json.Number("3") {
		t.Errorf("stored error details = %v", d)
	}

	out2 := e.objectSpec("Command", "outside", map[string]any{"argv": []any{"true"}, "workdir": "../luar"})
	wantPhase(t, e.invoke(e.start(out2, "run", nil)), kinds.PhaseFailed, "WorkdirOutsideWorkspace")
}

func logText(t *testing.T, e *invokeEnv, c run.Created) string {
	t.Helper()
	entries, _, err := e.store.ReadLog(t.Context(), c.Record.Object.Metadata.UID, 0, 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, en := range entries {
		if en.Stream == "stdout" {
			b.Write(en.Data)
		}
	}
	return b.String()
}
