package api_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/api"
)

func TestCallsReadTheEntryFileTheyName(t *testing.T) {
	e := newEnv(t)
	outside := filepath.Join(t.TempDir(), "outside.yaml")
	for p, content := range map[string]string{
		// Its error tells that a call read it.
		filepath.Join(e.dir, "other.yaml"): "up1x: 2\n",
		outside:                            files()["up1x.yaml"],
	} {
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(e.dir, "link.yaml")); err != nil {
		t.Fatal(err)
	}
	up, err := filepath.Rel(e.dir, outside)
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{api.MethodApplyWorkspace, api.MethodUpdateLock, api.MethodTrust, api.MethodExpand} {
		t.Run(filepath.Base(method), func(t *testing.T) {
			c := e.connect("cli")
			var res any
			for _, entry := range []string{"", "up1x.yaml"} {
				if err := c.call(method, map[string]any{"entry": entry}, &res); err != nil {
					t.Errorf("entry %q: %v", entry, err)
				}
			}
			if err := c.call(method, map[string]any{"entry": "other.yaml"}, &res); err == nil || !strings.Contains(err.Error(), "other.yaml") {
				t.Errorf("entry other.yaml = %v, want the error in that file", err)
			}
			for _, entry := range []string{up, outside, "link.yaml"} {
				if err := c.call(method, map[string]any{"entry": entry}, &res); err == nil {
					t.Errorf("entry %q outside the workspace is taken", entry)
				}
			}
		})
	}
}
