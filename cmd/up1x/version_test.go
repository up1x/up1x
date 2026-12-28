package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/daemon"
)

func TestTheVersionOfABuildThatIsNoRelease(t *testing.T) {
	t.Parallel()
	vcs := []debug.BuildSetting{{Key: "vcs.revision", Value: "abc123"}, {Key: "vcs.modified", Value: "false"}}
	changed := []debug.BuildSetting{{Key: "vcs.revision", Value: "abc123"}, {Key: "vcs.modified", Value: "true"}}
	for _, c := range []struct {
		name            string
		info            *debug.BuildInfo
		version, commit string
		build           string
	}{
		{"installed with go install", &debug.BuildInfo{Main: debug.Module{Version: "v0.1.0-alpha.1", Sum: "h1:x"}}, "0.1.0-alpha.1", "", "0.1.0-alpha.1"},
		{"built in a working copy with a tag", &debug.BuildInfo{Main: debug.Module{Version: "v0.1.0-alpha.1"}, Settings: vcs}, "0.1.0-dev", "abc123", "0.1.0-dev+abc123"},
		{"built in a changed working copy", &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}, Settings: changed}, "0.1.0-dev", "abc123-dirty", "0.1.0-dev+abc123-dirty"},
		{"no build info", nil, "0.1.0-dev", "", "0.1.0-dev"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if v, commit := identity(c.info); v != c.version || commit != c.commit {
				t.Errorf("identity = %q, %q; want %q, %q", v, commit, c.version, c.commit)
			}
			if got := build(c.info); got != c.build {
				t.Errorf("build = %q, want %q", got, c.build)
			}
		})
	}
}

func TestVersionNeedsNoWorkspaceAndNoKernel(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	system := runtime.GOOS + "/" + runtime.GOARCH
	text := "up1x " + builtVersion + " " + system + ", commit " + builtCommit + "\n"
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"version"}, text},
		{[]string{"--version"}, text},
		{[]string{"version", "-o", "json"}, `{"arch":"` + runtime.GOARCH + `","commit":"` + builtCommit + `","os":"` + runtime.GOOS + `","version":"` + builtVersion + `"}` + "\n"},
	} {
		cmd := exec.CommandContext(t.Context(), built.up1x, c.args...)
		cmd.Dir = home
		cmd.Env = []string{"HOME=" + home}
		if out, err := cmd.CombinedOutput(); err != nil || string(out) != c.want {
			t.Errorf("up1x %v = %q, %v; want %q", c.args, out, err, c.want)
		}
	}
	// A kernel, or the search for a workspace, would leave its state here.
	if left, err := os.ReadDir(home); err != nil || len(left) != 0 {
		t.Errorf("the home folder has %v, %v; want nothing", left, err)
	}
}

func TestTheKernelReportsTheVersionOfTheProgram(t *testing.T) {
	t.Parallel()
	w := started(t)
	loc, err := w.location()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	c, err := daemon.Dial(ctx, loc)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	var st daemon.Status
	if err := c.Call(ctx, daemon.MethodStatus, nil, &st); err != nil {
		t.Fatal(err)
	}
	var v struct{ Version string }
	if err := json.Unmarshal([]byte(w.must("version", "-o", "json").stdout), &v); err != nil {
		t.Fatal(err)
	}
	if st.Version != builtVersion || v.Version != builtVersion {
		t.Errorf("the kernel is version %q and the program %q; want %q", st.Version, v.Version, builtVersion)
	}
}
