package daemon_test

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
)

// pluginPIDs returns the PIDs of the plugins that run.
func (w *ws) pluginPIDs() []int {
	w.t.Helper()
	var pids []int
	w.withStore(func(s *store.Store) {
		ps, err := s.Processes(w.t.Context())
		if err != nil {
			w.t.Fatal(err)
		}
		for _, p := range ps {
			pids = append(pids, p.PID)
		}
	})
	return pids
}

// pluginStatus returns the status of the plugin of the Package dev.
func (w *ws) pluginStatus() kinds.PluginStatus {
	w.t.Helper()
	var st kinds.PluginStatus
	w.withStore(func(s *store.Store) {
		rec, err := s.Get(w.t.Context(), plugin.Key("dev"))
		if err != nil {
			w.t.Fatal(err)
		}
		if err := value.UnmarshalValue(value.Clone(rec.Object.Status), &st); err != nil {
			w.t.Fatal(err)
		}
	})
	return st
}

// configure changes the configuration of the plugin of w.
func (w *ws) configure(more map[string]any) {
	w.t.Helper()
	cfg := map[string]any{"kinds": []string{"Host"}, "actions": []string{"deploy", "remove"}}
	maps.Copy(cfg, more)
	data, err := json.Marshal(cfg)
	if err != nil {
		w.t.Fatal(err)
	}
	w.write("pkgs/dev/bin/plugin.json", string(data))
}

func TestAPluginWithNothingToDoStopsUntilItIsNeeded(t *testing.T) {
	w := newDeployWS(t)
	converges := w.apply()
	const idle = 500 * time.Millisecond
	w.start(daemon.Options{PluginIdle: idle})
	w.awaitSucceeded(converges...)
	w.await("the idle plugin to stop", func() bool { return len(w.pluginPIDs()) == 0 })
	file := filepath.Join(t.TempDir(), "go")
	running := w.deploying(file)
	pids := w.pluginPIDs()
	// A Run that is Running keeps it.
	time.Sleep(2 * idle)
	if now := w.pluginPIDs(); len(pids) != 1 || len(now) != 1 || now[0] != pids[0] {
		t.Errorf("plugins = %v, then %v, want the one that runs the action to stay", pids, now)
	}
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	w.awaitSucceeded(running)
	w.await("the plugin to stop again", func() bool { return len(w.pluginPIDs()) == 0 })
	if st := w.pluginStatus(); st.RestartCount != 0 {
		t.Errorf("status = %+v, want no fault", st)
	}
}

func TestAPluginOfAControllerDoesNotStopAsIdle(t *testing.T) {
	w := newWS(t)
	log := filepath.Join(t.TempDir(), "reconciles.jsonl")
	w.write("pkgs/dev/up1x-package.yaml", strings.Replace(files["pkgs/dev/up1x-package.yaml"],
		"roles: { kinds: [Host], actions: true }", "roles: { kinds: [Host], actions: true, controllers: [Host] }", 1))
	w.configure(map[string]any{"controllers": []string{"Host"}, "reconcileLog": log})
	converges := w.apply()
	const idle = 500 * time.Millisecond
	w.start(daemon.Options{PluginIdle: idle})
	w.awaitSucceeded(converges...)
	w.await("the first reconcile", func() bool { _, err := os.Stat(log); return err == nil })
	pids := w.pluginPIDs()
	time.Sleep(2 * idle)
	if now := w.pluginPIDs(); len(pids) != 1 || len(now) != 1 || now[0] != pids[0] {
		t.Errorf("plugins = %v, then %v, want the one of the controller to stay", pids, now)
	}
}

func TestAPluginThatStopsAnsweringHealthChecksIsKilled(t *testing.T) {
	w := newWS(t)
	w.configure(map[string]any{"ignoreHealth": true})
	w.apply()
	w.start(daemon.Options{HealthInterval: 20 * time.Millisecond, HealthTimeout: 50 * time.Millisecond})
	w.await("the plugin to be killed", func() bool {
		return strings.Contains(w.pluginStatus().LastError, "3 health checks failed in a row")
	})
}

func TestAKernelStopsThoughAPluginHoldsUpItsHealthCheck(t *testing.T) {
	w := newWS(t)
	seen := filepath.Join(t.TempDir(), "seen")
	w.configure(map[string]any{"ignoreHealth": true, "healthSeen": seen})
	converges := w.apply()
	k := w.start(daemon.Options{HealthInterval: 20 * time.Millisecond, HealthTimeout: time.Hour})
	w.awaitSucceeded(converges...)
	// Nothing answers the check that is under way then.
	w.await("the health check", func() bool { _, err := os.Stat(seen); return err == nil })
	began := time.Now()
	if err := w.call(daemon.MethodShutdown, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := k.stopped(t); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(began); d > plugin.DefaultShutdownGrace {
		t.Errorf("the kernel took %s to stop, want less than the grace of a plugin", d)
	}
	if st := w.pluginStatus(); st.RestartCount != 0 {
		t.Errorf("status = %+v, want no fault", st)
	}
}
