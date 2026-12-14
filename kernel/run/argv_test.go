package run_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// argvEnv runs the kinds of rootFiles on a plugin that answers
// action/privilegedArgv as argvs says.
func argvEnv(t *testing.T, argvs map[string]any) *rootEnv {
	t.Helper()
	return &rootEnv{execEnv: newExecEnvWith(t, execSetup{
		files: rootFiles(""), kinds: []string{"Box", "Job", "Tool"}, actions: []string{"sudo", "peek", "rehearse"}, argvs: argvs,
	})}
}

func (e *rootEnv) rootActions(here ...string) []run.RootAction {
	e.t.Helper()
	out, err := e.executor.RootActions(e.t.Context(), here)
	if err != nil {
		e.t.Fatal(err)
	}
	return out
}

func TestRootActionsAskThePluginForWhatItRunsOnThisMachine(t *testing.T) {
	e := argvEnv(t, map[string]any{"sudo": map[string]any{"argv": []string{"/usr/bin/apt", "update"}}})
	e.object("Box", "server", box)
	e.object("Job", "j", `{"host": "box/server"}`)
	e.object("Tool", "t", `{}`)
	const without = "its plugin does not say which program it runs as root"
	const away = "it raises its privileges at box/server, not on this machine"
	argv := []string{"/usr/bin/apt", "update"}
	want := []run.RootAction{
		// peek, which runs with privilege user, is in none of them.
		{Target: "box/server", Action: "rehearse", Place: "box/server", Why: away},
		{Target: "box/server", Action: "sudo", Place: "box/server", Why: away},
		{Target: "job/j", Action: "rehearse", Place: "box/server", Why: away},
		{Target: "job/j", Action: "sudo", Place: "box/server", Why: away},
		{Target: "tool/t", Action: "rehearse", Place: run.LocalPlace, Why: without},
		{Target: "tool/t", Action: "sudo", Place: run.LocalPlace, Argv: argv},
	}
	if diff := cmp.Diff(want, e.rootActions(run.LocalPlace)); diff != "" {
		t.Errorf("root actions (-want +got):\n%s", diff)
	}
	if got := e.rootActions(run.LocalPlace, "box/server")[1]; !cmp.Equal(got.Argv, argv) {
		t.Errorf("at a place of this machine: %+v, want %q", got, argv)
	}
	// No code of the plugin runs as root for it, and no Run is made.
	if n := e.routes.roots(); n != 0 {
		t.Errorf("the instance that keeps root was asked for %d times", n)
	}
	err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		page, err := tx.List(t.Context(), store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Run})
		if len(page.Items) != 0 {
			t.Errorf("%d Runs were made", len(page.Items))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRootActionsGiveThePluginTheEffectiveSpecAndKeepItsReason(t *testing.T) {
	e := argvEnv(t, map[string]any{"sudo": map[string]any{"message": "because of $spec"}})
	e.object("Tool", "t", `{"note": "n1"}`)
	if got := e.rootActions(run.LocalPlace)[1]; got.Argv != nil || got.Why != `because of {"note":"n1"}` {
		t.Errorf("root action = %+v, want the reason of the plugin", got)
	}
	e.routes.refuse = &plugin.DropError{Plugin: "machines", RunAs: "gone", Err: errors.New("no such user")}
	if got := e.rootActions(run.LocalPlace)[1]; !strings.Contains(got.Why, "the plugin could not be started: ") {
		t.Errorf("root action of a plugin that does not start = %+v", got)
	}
}
