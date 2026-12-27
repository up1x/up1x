package packages_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
)

func TestRootKeepsProgramsWhereTheRunAsUserReachesThem(t *testing.T) {
	if os.Getenv("UP1X_TEST_ROOT") == "" {
		t.Skip("needs root; run make test-root")
	}
	g, h := newReleases(t)
	// Also when the user of root moves the up1x folder, which is closed to others.
	t.Setenv("UP1X_HOME", filepath.Join(t.TempDir(), "up1x"))
	g.opts.Cache = ""
	defer syscall.Umask(syscall.Umask(0o077))
	g.Commit("acme/tool", withPlugin("1.0.0"), "v1.0.0")
	h.Release("acme/tool", "v1.0.0", "tool", "1.0.0", archive(t, "#!/bin/sh\nid -u\n"), kerneltest.System)
	p := g.one(toolItem)
	if !strings.HasPrefix(p.Program, "/var/cache/up1x/") {
		t.Errorf("program = %s, want it under /var/cache/up1x", p.Program)
	}
	cmd := exec.CommandContext(t.Context(), p.Program)
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 65534, Gid: 65534}}
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != "65534\n" {
		t.Errorf("program as nobody = %q, %v; want it to run", out, err)
	}
}
