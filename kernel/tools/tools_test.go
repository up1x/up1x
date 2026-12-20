package tools_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/tools"
)

// program writes a program named name into dir that prints out.
func program(t *testing.T, dir, name, out string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	script := "#!/bin/sh\nprintf '%s\\n' '" + out + "'\n"
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// checker returns a Checker over path, with path as HOME.
func checker(path string) *tools.Checker {
	return tools.New(tools.Options{Path: path, Home: path})
}

// problem returns the one problem of checking tool, or nil.
func problem(t *testing.T, c *tools.Checker, tool kinds.Tool) *tools.Error {
	t.Helper()
	ps, err := c.Problems(t.Context(), []kinds.Tool{tool})
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) > 1 {
		t.Fatalf("problems = %v, want one at most", ps)
	}
	if len(ps) == 0 {
		return nil
	}
	return ps[0]
}

func TestAToolOlderThanItsRequirementDoesNotMatch(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	program(t, dir, "docker", "Docker version 23.0.1, build ce12230")
	p := problem(t, checker(dir), kinds.Tool{Name: "docker", Version: ">=24"})
	if p == nil || p.Reason != tools.ReasonVersionMismatch || !strings.Contains(p.Msg, "version 23.0.1, which does not match >=24") {
		t.Fatalf("problem = %+v, want %s for 23.0.1", p, tools.ReasonVersionMismatch)
	}
	program(t, dir, "docker", "Docker version 27.3.1, build ce12230")
	if p := problem(t, checker(dir), kinds.Tool{Name: "docker", Version: ">=24"}); p != nil {
		t.Fatalf("problem = %+v, want none for 27.3.1", p)
	}
}

func TestOnlyAnExecutableInAnAbsoluteFolderOfThePathIsATool(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	elsewhere := t.TempDir()
	program(t, elsewhere, "docker", "Docker version 27.3.1")
	if err := os.WriteFile(filepath.Join(dir, "plain"), []byte("#!/bin/sh\necho 1.0.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(mustGetwd(t), elsewhere)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, path string
		tool       kinds.Tool
	}{
		{"not on the path", dir, kinds.Tool{Name: "docker", Version: ">=24"}},
		{"not executable", dir, kinds.Tool{Name: "plain", Version: "1"}},
		{"in a relative folder", rel, kinds.Tool{Name: "docker"}},
		{"named by a path", dir, kinds.Tool{Name: filepath.Join(elsewhere, "docker")}},
		{"named relative", elsewhere, kinds.Tool{Name: "./docker"}},
	}
	for _, tt := range tests {
		c := checker(tt.path)
		if p := problem(t, c, tt.tool); p == nil || p.Reason != tools.ReasonMissing {
			t.Errorf("%s: problem of %s = %+v, want %s", tt.name, tt.tool, p, tools.ReasonMissing)
		}
		if c.Runs() != 0 {
			t.Errorf("%s: runs = %d, want none", tt.name, c.Runs())
		}
	}
}

func mustGetwd(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return wd
}

func TestAToolThatFailsButPrintsItsVersionMatches(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tool"), []byte("#!/bin/sh\necho 'tool 3.1.0'\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if p := problem(t, checker(dir), kinds.Tool{Name: "tool", Version: "^3.1"}); p != nil {
		t.Fatalf("problem = %+v, want none", p)
	}
}

func TestAToolRunsByTheNameItIsFoundAt(t *testing.T) {
	t.Parallel()
	// One program that answers by the name it runs as, as rustup does
	// for cargo.
	dir := t.TempDir()
	multi := filepath.Join(dir, "multi")
	script := "#!/bin/sh\ncase \"$0\" in */cargo) echo 'cargo 1.80.0' ;; *) echo 'multi 9.0.0' ;; esac\n"
	if err := os.WriteFile(multi, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(multi, filepath.Join(dir, "cargo")); err != nil {
		t.Fatal(err)
	}
	if p := problem(t, checker(dir), kinds.Tool{Name: "cargo", Version: "~1.80"}); p != nil {
		t.Fatalf("problem = %+v, want cargo 1.80.0", p)
	}
}

func TestACheckWhoseContextEndsIsNoProblemOfTheTool(t *testing.T) {
	// Not parallel: a program that hangs slows the start of the programs
	// of other tests on macOS.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "slow"), []byte("#!/bin/sh\nexec sleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	ps, err := checker(dir+string(os.PathListSeparator)+"/bin").Problems(ctx, []kinds.Tool{{Name: "slow", Version: "1"}})
	if !errors.Is(err, context.DeadlineExceeded) || ps != nil {
		t.Fatalf("Problems = %v, %v, want the error of the context", ps, err)
	}
}

func TestAToolWithoutARequirementIsOnlyLookedUp(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	program(t, dir, "docker", "no version here")
	c := checker(dir)
	if p := problem(t, c, kinds.Tool{Name: "docker"}); p != nil {
		t.Fatalf("problem = %+v, want none", p)
	}
	if c.Runs() != 0 {
		t.Errorf("runs = %d, want none", c.Runs())
	}
}

func TestAToolPrintsItsVersionWithTheArgumentsItNames(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p := filepath.Join(dir, "go")
	script := "#!/bin/sh\n[ \"$*\" = version ] || exit 2\necho 'go version go1.27.0 darwin/arm64'\n"
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	c := checker(dir)
	if p := problem(t, c, kinds.Tool{Name: "go", Version: ">=1.27", VersionArgs: []string{"version"}}); p != nil {
		t.Fatalf("problem = %+v, want none", p)
	}
	// With --version, the default, it prints nothing.
	if p := problem(t, c, kinds.Tool{Name: "go", Version: ">=1.27"}); p == nil || p.Reason != tools.ReasonVersionMismatch {
		t.Fatalf("problem = %+v, want %s", p, tools.ReasonVersionMismatch)
	}
}

func TestAToolThatPrintsNoVersionNamesWhatItPrinted(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	program(t, dir, "thing", "thing: unknown flag")
	p := problem(t, checker(dir), kinds.Tool{Name: "thing", Version: "1"})
	if p == nil || p.Reason != tools.ReasonVersionMismatch || !strings.Contains(p.Msg, `printed no version: "thing: unknown flag"`) {
		t.Fatalf("problem = %+v, want %s naming the output", p, tools.ReasonVersionMismatch)
	}
}

func TestAReplacedToolIsReadAgain(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := program(t, dir, "docker", "Docker version 23.0.1")
	c := checker(dir)
	tool := kinds.Tool{Name: "docker", Version: ">=24"}
	for range 2 {
		if p := problem(t, c, tool); p == nil {
			t.Fatal("problem = nil, want 23.0.1 to fail")
		}
	}
	if c.Runs() != 1 {
		t.Fatalf("runs = %d, want 1: an unchanged program is not run again", c.Runs())
	}
	program(t, dir, "docker", "Docker version 27.0.0")
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	if p := problem(t, c, tool); p != nil {
		t.Fatalf("problem = %+v, want the new program read", p)
	}
	if c.Runs() != 2 {
		t.Errorf("runs = %d, want 2", c.Runs())
	}
}

func TestAToolThatHangsIsStoppedAndDoesNotMatch(t *testing.T) {
	// Not parallel: a program that hangs slows the start of the programs
	// of other tests on macOS.
	if testing.Short() {
		t.Skip("waits for the timeout")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "slow"), []byte("#!/bin/sh\nexec sleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	p := problem(t, checker(dir+string(os.PathListSeparator)+"/bin"), kinds.Tool{Name: "slow", Version: "1"})
	if p == nil || p.Reason != tools.ReasonVersionMismatch || !strings.Contains(p.Msg, "no answer within") {
		t.Fatalf("problem = %+v, want no answer", p)
	}
	if d := time.Since(start); d > tools.Timeout+3*time.Second {
		t.Errorf("took %s", d)
	}
}

func TestTheFirstVersionIsCompletedToThreeNumbers(t *testing.T) {
	t.Parallel()
	tests := []struct{ out, want string }{
		{"Docker version 27.3.1, build ce12230", "27.3.1"},
		{"go version go1.27.0 darwin/arm64", "1.27.0"},
		{"systemd 255 (255.4-1ubuntu8)", "255.4.0"},
		{"k3d version v5.6.0", "5.6.0"},
		{"less 668", "668.0.0"},
		{"tool 1.2", "1.2.0"},
		{"tool 1.2.3-rc.1 (x)", "1.2.3"},
		{"gcc (Ubuntu 11.4.0-1ubuntu1~22.04) 11.4.0", "11.4.0"},
		{"Client Version: v1.29.0-eks-5e0fdde", "1.29.0"},
		{"tool 1.02.3", "1.2.3"},
	}
	for _, tt := range tests {
		v, ok := tools.FirstVersion(tt.out)
		if !ok || v.String() != tt.want {
			t.Errorf("FirstVersion(%q) = %s, %v, want %s", tt.out, v, ok, tt.want)
		}
	}
	if v, ok := tools.FirstVersion("no digits"); ok {
		t.Errorf("FirstVersion = %s, want none", v)
	}
}

func TestOneProgramUnderSeveralNamesIsReadByEachOfThem(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	multi := filepath.Join(dir, "multi")
	script := "#!/bin/sh\ncase \"$0\" in */cargo) echo 'cargo 1.80.0' ;; *) echo 'rustc 1.70.0' ;; esac\n"
	if err := os.WriteFile(multi, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"cargo", "rustc"} {
		if err := os.Symlink(multi, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	c := checker(dir)
	for name, version := range map[string]string{"cargo": "~1.80", "rustc": "~1.70"} {
		if p := problem(t, c, kinds.Tool{Name: name, Version: version}); p != nil {
			t.Errorf("%s: problem = %+v, want none", name, p)
		}
	}
}

func TestAToolWhoseNameHoldsADigitGivesItsVersion(t *testing.T) {
	t.Parallel()
	tool := kinds.Tool{Name: "k3d", Version: ">=5"}
	dir := t.TempDir()
	program(t, dir, "k3d", "k3d version v5.6.0")
	if p := problem(t, checker(dir), tool); p != nil {
		t.Errorf("problem = %+v, want none for 5.6.0", p)
	}
	dir = t.TempDir()
	program(t, dir, "k3d", "k3d version v4.4.8")
	if p := problem(t, checker(dir), tool); p == nil || p.Reason != tools.ReasonVersionMismatch || !strings.Contains(p.Msg, "4.4.8") {
		t.Errorf("problem = %+v, want %s naming 4.4.8", p, tools.ReasonVersionMismatch)
	}
}
