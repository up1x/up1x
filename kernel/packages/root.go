package packages

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// Root returns the folder that the local Packages of the workspace in dir
// must be inside: the top of the git repository that holds dir, as git
// rev-parse --show-toplevel gives it, or dir itself when dir is in no
// repository or git is not installed. Both paths have their symbolic links
// resolved.
//
// Git runs without the GIT_* variables of the environment, which could send
// it to another repository. A top other than the closest folder at or above
// dir with a .git entry, as a core.worktree setting can make it, is not
// trusted, and dir is used instead.
func Root(ctx context.Context, dir string) (string, error) {
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", fmt.Errorf("resolve the workspace folder: %w", err)
	}
	cmd := exec.CommandContext(ctx, "git", "rev-parse", "--show-toplevel")
	cmd.Dir = resolved
	cmd.Env = gitEnv()
	out, err := cmd.Output()
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", ctxErr
	}
	switch {
	case errors.Is(err, exec.ErrNotFound):
		return resolved, nil
	case errors.As(err, new(*exec.ExitError)):
		// Not in a repository, or one git refuses to use.
		return resolved, nil
	case err != nil:
		return "", fmt.Errorf("find the git repository of %s: %w", dir, err)
	}
	top, err := filepath.EvalSymlinks(strings.TrimSuffix(string(out), "\n"))
	if err != nil || top != nearestRepository(resolved) {
		return resolved, nil
	}
	return top, nil
}

// gitEnv returns the environment without its GIT_* variables.
func gitEnv() []string {
	return slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "GIT_") })
}

// nearestRepository returns the closest folder at or above dir that has a
// .git entry, or an empty string when there is none.
func nearestRepository(dir string) string {
	for {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// within reports whether the clean absolute path p is base or below it,
// compared one path element at a time.
func within(base, p string) bool {
	if p == base || base == string(filepath.Separator) {
		return true
	}
	return strings.HasPrefix(p, base+string(filepath.Separator))
}
