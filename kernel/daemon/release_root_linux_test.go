package daemon_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/principal"
)

func TestRootKernelRunsThePluginOfAReleaseAsRunAs(t *testing.T) {
	if os.Getuid() != 0 || os.Getenv("UP1X_TEST_ROOT") == "" {
		t.Skip("needs root in the container of make test-root")
	}
	// Its up1x folder is one that UP1X_HOME names, which is closed to others.
	w := newWS(t)
	t.Setenv(principal.EnvAllowRoot, "1")
	// The program tells who runs it and from where, and then runs the test plugin, from a
	// folder that runAs reaches.
	plugin := kerneltest.TestPlugin(t, testPlugin, map[string]any{"kinds": []string{"Host"}, "actions": []string{"deploy", "remove"}})
	dir := filepath.Dir(plugin)
	ran := filepath.Join(dir, "ran")
	if err := os.WriteFile(ran, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for p, mode := range map[string]os.FileMode{
		filepath.Dir(dir): 0o711, dir: 0o755, ran: 0o666, plugin: 0o755, plugin + ".json": 0o644,
	} {
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
	}
	releases := w.released("#!/bin/sh\necho \"$(id -u) $0\" >> '" + ran + "'\nexec '" + plugin + "' \"$@\"\n")

	w.start(daemon.Options{Releases: releases})
	if err := w.call(api.MethodTrust, api.TrustParams{}, nil); err != nil {
		t.Fatal(err)
	}
	var res apply.WorkspaceResult
	if err := w.call(api.MethodApplyWorkspace, map[string]any{}, &res); err != nil || len(res.Runs) != 1 {
		t.Fatalf("apply = %+v, %v; want one Run", res, err)
	}
	w.await("the Run to end", func() bool { return w.runOf(res.Runs[0]).Status.FinishedAt != "" })
	if st := w.runOf(res.Runs[0]).Status; st.Phase != kinds.PhaseSucceeded {
		t.Errorf("Run = %+v, want it Succeeded", st)
	}
	if data, err := os.ReadFile(ran); err != nil || !strings.HasPrefix(string(data), "65534 /var/cache/up1x/") {
		t.Errorf("the plugin ran as %q, %v; want nobody, from /var/cache/up1x", data, err)
	}
}
