package apply_test

import (
	"maps"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
)

// fromGit is a workspace whose Packages come from git, with their hosts and the
// files of the latest version of each, by its name.
type fromGit struct {
	*wsEnv
	git      *kerneltest.GitHost
	releases *kerneltest.ReleaseHost
	pkgs     map[string]map[string]string
}

var localItem = regexp.MustCompile(`\./pkgs/([a-z]+)`)

// newFromGit is newWorkspace of files, with each Package pkgs/<name> of them in the
// repository github.com/acme/<name> at version 1.0.0, and in the entry file named
// there.
func newFromGit(t *testing.T, files map[string]string) *fromGit {
	t.Helper()
	e := &fromGit{git: kerneltest.NewGitHost(t), releases: kerneltest.NewReleaseHost(t), pkgs: map[string]map[string]string{}}
	root := map[string]string{}
	for name, content := range files {
		rest, ok := strings.CutPrefix(name, "pkgs/")
		if !ok {
			root[name] = inGit(content)
			continue
		}
		pkg, file, _ := strings.Cut(rest, "/")
		if e.pkgs[pkg] == nil {
			e.pkgs[pkg] = map[string]string{}
		}
		if !strings.HasPrefix(file, "bin/") {
			e.pkgs[pkg][file] = content
		}
	}
	e.wsEnv = newWorkspace(t, root)
	e.ws.Cache, e.ws.Releases = filepath.Join(t.TempDir(), "cache"), e.releases
	for name := range e.pkgs {
		e.tag(name, "1.0.0", nil)
	}
	return e
}

// inGit returns the entry file content with the Packages of newFromGit in place of
// the local ones.
func inGit(content string) string {
	return localItem.ReplaceAllString(content, "github.com/acme/$1@^1")
}

// tag tags version of the Package name, with the files of changed in place of those
// of the version before, and publishes its program.
func (e *fromGit) tag(name, version string, changed map[string]string) {
	e.t.Helper()
	maps.Copy(e.pkgs[name], changed)
	files := maps.Clone(e.pkgs[name])
	files["up1x-package.yaml"] = strings.Replace(files["up1x-package.yaml"], "version: 1.0.0", "version: "+version, 1)
	e.git.Commit("acme/"+name, files, "v"+version)
	e.releases.Release("acme/"+name, "v"+version, name, version, kerneltest.Archive(e.t, kerneltest.Program("bin/plugin", "#!/bin/sh\n# "+version+"\n")), kerneltest.System)
}
