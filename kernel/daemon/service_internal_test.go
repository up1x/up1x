package daemon

import (
	"os"
	"testing"
)

func TestAKernelServiceGetsTheValuesOfEnvAllowThatTheInstallKept(t *testing.T) {
	t.Setenv("SHELL", "")
	dir := t.TempDir()
	t.Setenv("UP1X_TEST_TOKEN", "kept-value")
	t.Setenv("UP1X_ALLOW_ROOT", "1")
	if _, _, err := writeServiceEnv(dir, []string{"UP1X_TEST_TOKEN", "UP1X_ALLOW_ROOT"}); err != nil {
		t.Fatal(err)
	}
	// The service runs with the base variables only.
	t.Setenv("UP1X_TEST_TOKEN", "")
	if err := os.Unsetenv("UP1X_TEST_TOKEN"); err != nil {
		t.Fatal(err)
	}
	kept, err := readServiceEnv(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := kept["UP1X_ALLOW_ROOT"]; ok {
		t.Error("the leave to run as root is kept")
	}
	env, _ := hostEnv(t.Context(), []string{"UP1X_TEST_TOKEN"}, kept)
	if got := env.Allowed["UP1X_TEST_TOKEN"]; got != "kept-value" {
		t.Errorf("UP1X_TEST_TOKEN = %q, want the value the install kept", got)
	}
}
