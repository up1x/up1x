package plugin_test

import (
	"errors"
	"testing"

	"github.com/up1x/up1x/kernel/plugin"
)

func TestAPluginOfAnotherUp1xIsNotUsedAndIsNoCrash(t *testing.T) {
	t.Parallel()
	told := 0
	e := newEnv(t, envOptions{manager: func(o *plugin.ManagerOptions) { o.Replaced = func() { told++ } }})
	good := e.get().Initialized().Plugin.Version
	if e.m.Unchecked("widgets", false) {
		t.Error("a plugin that no version is asked of is to be checked")
	}
	e.spec.Version = good
	if e.m.Unchecked("widgets", false) {
		t.Error("a plugin that runs is to be checked")
	}
	e.m.Retire("widgets")
	if !e.m.Unchecked("widgets", false) || !e.m.Unchecked("widgets", true) {
		t.Error("a plugin that does not run is not to be checked")
	}
	before := e.status()
	e.spec.Version = good + "-other"
	for range 2 {
		// No backoff follows the first.
		if _, err := e.m.Get(t.Context(), "widgets"); !errors.Is(err, plugin.ErrReplaced) {
			t.Fatalf("Get = %v, want ErrReplaced", err)
		}
	}
	if after := e.status(); told != 2 || after.RestartCount != before.RestartCount || after.LastError != before.LastError {
		t.Errorf("told %d times, status = %+v; want 2, and no fault", told, after)
	}
	e.spec.Version = good
	if v := e.get().Initialized().Plugin.Version; v != good {
		t.Errorf("version = %q, want %q", v, good)
	}
}
