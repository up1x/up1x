package daemon_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
)

func TestAKernelServiceGivesGitWhatTheInstallKept(t *testing.T) {
	w := newWS(t)
	// The service runs without the variable.
	t.Setenv("SSH_AUTH_SOCK", "")
	if err := os.Unsetenv("SSH_AUTH_SOCK"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.loc.Dir, daemon.ServiceEnvFile), []byte(`{"SSH_AUTH_SOCK":"/agent"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "up1x")
	if err := os.MkdirAll(cfg, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg, "config.yaml"), []byte("env: { allow: [SSH_AUTH_SOCK] }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.write("up1x.yaml", strings.Replace(entry, "[./pkgs/dev]", `["git+ssh://git@example.com/acme/webapp@main"]`, 1))
	seen := filepath.Join(t.TempDir(), "seen")
	kerneltest.WrapGit(t, "*ls-remote*", `echo "$SSH_AUTH_SOCK" > '`+seen+`'; exit 1`)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	w.start(daemon.Options{Service: true})
	c, err := w.connect("1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	var h api.Hello
	if err := c.Call(t.Context(), api.MethodHello, api.HelloParams{Surface: "cli"}, &h); err != nil {
		t.Fatal(err)
	}
	if err := c.Call(t.Context(), api.MethodTrust, api.TrustParams{}, nil); err == nil || !strings.Contains(err.Error(), "git ls-remote") {
		t.Errorf("trust = %v, want the failure of git", err)
	}
	if got, err := os.ReadFile(seen); err != nil || string(got) != "/agent\n" {
		t.Errorf("git saw SSH_AUTH_SOCK = %q, %v; want /agent", got, err)
	}
}
