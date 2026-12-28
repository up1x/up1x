package runtime

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAProcessCannotGainPrivileges(t *testing.T) {
	pr := &process{argv: []string{"sleep", "300"}, log: filepath.Join(t.TempDir(), "log"), restart: "never"}
	if err := pr.launch(); err != nil {
		t.Fatal(err)
	}
	defer pr.stop()
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pr.state().pid))
	if err != nil || !strings.Contains(string(data), "NoNewPrivs:\t1\n") {
		t.Errorf("status of the process = %v\n%s, want no_new_privs", err, data)
	}
}
