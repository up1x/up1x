package kerneltest

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// GitHost stands in for github.com and gitlab.com: the git configuration of
// the HOME of the test rewrites their URLs to repositories in Dir.
type GitHost struct {
	t   *testing.T
	Dir string
}

// NewGitHost makes a host without repositories and points HOME at a new
// folder whose .gitconfig leads to it, so the test cannot run in parallel.
func NewGitHost(t *testing.T) *GitHost {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := &GitHost{t: t, Dir: filepath.Join(home, "host")}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	h.Configure(fmt.Sprintf("[url \"file://%s/\"]\n\tinsteadOf = https://github.com/\n\tinsteadOf = https://gitlab.com/\n", h.Dir))
	return h
}

// Configure adds text to the .gitconfig of the HOME of the test.
func (h *GitHost) Configure(text string) {
	h.t.Helper()
	f, err := os.OpenFile(filepath.Join(os.Getenv("HOME"), ".gitconfig"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // the HOME that NewGitHost made
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := f.WriteString(text); err != nil {
		h.t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		h.t.Fatal(err)
	}
}

// Commit writes files into the repository repo, which it makes when there is
// none, commits them, puts each of tags on the commit, moving one that is
// there, and returns the id of the commit.
func (h *GitHost) Commit(repo string, files map[string]string, tags ...string) string {
	h.t.Helper()
	dir := filepath.Join(h.Dir, repo)
	if _, err := os.Stat(dir); err != nil {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			h.t.Fatal(err)
		}
		h.Git(repo, "init", "--quiet", "--initial-branch=main")
	}
	for name, content := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			h.t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			h.t.Fatal(err)
		}
	}
	h.Git(repo, "add", "--all")
	h.Git(repo, "commit", "--quiet", "--allow-empty", "--message=change")
	for _, tag := range tags {
		h.Git(repo, "tag", "--force", "--annotate", "--message=release", tag)
	}
	return h.Git(repo, "rev-parse", "HEAD")
}

// Git runs git in the repository repo and returns what it prints.
func (h *GitHost) Git(repo string, args ...string) string {
	h.t.Helper()
	args = append([]string{"-c", "user.name=Test", "-c", "user.email=test@example.com"}, args...)
	cmd := exec.CommandContext(h.t.Context(), "git", args...) //nolint:gosec // git with the arguments of a test
	cmd.Dir = filepath.Join(h.Dir, repo)
	out, err := cmd.CombinedOutput()
	if err != nil {
		h.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// WrapGit puts a git first on the PATH of the test that runs the line of
// shell do when its arguments match the shell pattern, and otherwise, or
// when do does not exit, the real git as $git.
func WrapGit(t *testing.T, pattern, do string) {
	t.Helper()
	program, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	script := fmt.Sprintf("#!/bin/sh\ngit='%s'\ncase \"$*\" in\n%s) %s ;;\nesac\nexec \"$git\" \"$@\"\n", program, pattern, do)
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o700); err != nil { //nolint:gosec // a program
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(filepath.ListSeparator)+os.Getenv("PATH"))
}
