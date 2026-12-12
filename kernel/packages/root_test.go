package packages_test

import (
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/up1x/up1x/kernel/packages"
)

// gitInit makes dir a git repository, or skips the test without git.
func gitInit(t *testing.T, dir string, config ...string) {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	for _, args := range [][]string{{"init", "-q"}, config} {
		if len(args) == 0 {
			continue
		}
		cmd := exec.CommandContext(t.Context(), git, append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
}

func wantRoot(t *testing.T, dir, want string) {
	t.Helper()
	got, err := packages.Root(t.Context(), dir)
	if err != nil || got != want {
		t.Errorf("Root(%s) = %q, %v; want %q", dir, got, err, want)
	}
}

func TestRootIsTheTopOfTheGitRepository(t *testing.T) {
	t.Parallel()
	top := tree(t, map[string]file{"ws/up1x.yaml": {content: "x"}})
	gitInit(t, top)
	wantRoot(t, filepath.Join(top, "ws"), top)
}

func TestRootOutsideARepositoryIsTheWorkspace(t *testing.T) {
	t.Parallel()
	dir := tree(t, map[string]file{"up1x.yaml": {content: "x"}})
	wantRoot(t, dir, dir)
}

func TestRootWithoutGitIsTheWorkspace(t *testing.T) {
	top := tree(t, map[string]file{"ws/up1x.yaml": {content: "x"}})
	gitInit(t, top)
	t.Setenv("PATH", t.TempDir())
	wantRoot(t, filepath.Join(top, "ws"), filepath.Join(top, "ws"))
}

func TestRootIgnoresTheGitEnvironment(t *testing.T) {
	other := tree(t, map[string]file{"x": {content: "x"}})
	gitInit(t, other)
	dir := tree(t, map[string]file{"up1x.yaml": {content: "x"}})
	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	t.Setenv("GIT_WORK_TREE", "/")
	wantRoot(t, dir, dir)
}

func TestRootDoesNotTrustAMovedWorkTree(t *testing.T) {
	t.Parallel()
	top := tree(t, map[string]file{"ws/up1x.yaml": {content: "x"}})
	gitInit(t, top, "config", "core.worktree", "/")
	wantRoot(t, filepath.Join(top, "ws"), filepath.Join(top, "ws"))
}

func TestRootIsNotAnOuterRepositoryThatAWorkTreeSettingNames(t *testing.T) {
	t.Parallel()
	top := tree(t, map[string]file{"inner/ws/up1x.yaml": {content: "x"}})
	gitInit(t, top)
	gitInit(t, filepath.Join(top, "inner"), "config", "core.worktree", "../..")
	wantRoot(t, filepath.Join(top, "inner", "ws"), filepath.Join(top, "inner", "ws"))
}

func TestRootOfARepositoryInsideAnother(t *testing.T) {
	t.Parallel()
	top := tree(t, map[string]file{"inner/ws/up1x.yaml": {content: "x"}})
	gitInit(t, top)
	gitInit(t, filepath.Join(top, "inner"))
	wantRoot(t, filepath.Join(top, "inner", "ws"), filepath.Join(top, "inner"))
}
