package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"runtime/debug"
	"strings"
	"text/template"

	"github.com/up1x/up1x/kernel/semver"
)

// release is what the notes of a release are made from.
type release struct {
	// Component is up1x or the name of a plugin.
	Component, Version string
	// Label is the kind of a pre-release, such as alpha.
	Label string
	// Changes is the section of the version in the changelog.
	Changes string
	// Module is the path of the module of up1x.
	Module string
	// Repo is the repository, <owner>/<name>, and URL where it is.
	Repo, URL string
	// Tag is that of the release, and Previous the one its changes are since,
	// or "".
	Tag, Previous string
	// Attested reports that the build of the files is attested.
	Attested bool
}

var notes = template.Must(template.New("notes").Parse(`
{{- if .Label}}> **Pre-release ({{.Label}}):** not ready for production, and every interface may still change.

{{end}}{{.Changes}}

### Install

{{if eq .Component "up1x" -}}
On Linux or macOS, this puts ` + "`up1x` into `~/.local/bin`" + `:

` + "```sh" + `
curl -fsSL https://raw.githubusercontent.com/{{.Repo}}/main/install.sh | UP1X_VERSION={{.Version}} sh
` + "```" + `

Or download the archive for your system, ` + "`linux` or `darwin` and `amd64` or `arm64`, and put `up1x` in a folder of your `PATH`" + `:

` + "```sh" + `
curl -fLO {{.URL}}/releases/download/{{.Tag}}/up1x_{{.Version}}_linux_amd64.tar.gz
tar -xzf up1x_{{.Version}}_linux_amd64.tar.gz up1x
` + "```" + `

Or build it with Go:

` + "```sh" + `
go install {{.Module}}/cmd/up1x@{{.Tag}}
` + "```" + `
{{- else -}}
You do not need to download these archives: up1x fetches the plugin when ` + "`packages:`" + ` of a workspace names it, and asks you before it installs it.

` + "```yaml" + `
packages: [{{.Component}}@^{{.Version}}]
` + "```" + `
{{- end}}

### Verify

{{if ne .Component "up1x"}}up1x checks the archive itself. {{end}}To check files that you downloaded, with the checksum file beside them:

` + "```sh" + `
sha256sum --ignore-missing -c {{.Component}}_{{.Version}}_checksums.txt      # Linux
shasum -a 256 --ignore-missing -c {{.Component}}_{{.Version}}_checksums.txt  # macOS
` + "```" + `
{{- if .Attested}}

To check that they were built from this repository, with the GitHub CLI:

` + "```sh" + `
gh attestation verify {{.Component}}_{{.Version}}_linux_amd64.tar.gz --repo {{.Repo}}
` + "```" + `
{{- end}}
{{- if .Previous}}

**Full Changelog**: {{.URL}}/compare/{{.Previous}}...{{.Tag}}
{{- end}}
`))

// writeNotes writes the notes of the release of component at version to out,
// from its changelog in the working copy and the tags there. In CI, the
// variables of GitHub say which repository it is, and ATTESTED whether the
// files are attested.
func writeNotes(ctx context.Context, out io.Writer, component, version string) error {
	v, err := semver.Parse(version)
	if err != nil {
		return err
	}
	folder := path.Join("plugins", component)
	if component == "up1x" {
		folder = ""
	}
	file, prefix := path.Join(folder, "CHANGELOG.md"), path.Join(folder, "v")
	changelog, err := os.ReadFile(file) //nolint:gosec // a file of the working copy
	if err != nil {
		return err
	}
	r := release{Component: component, Version: version, Tag: prefix + version, Attested: os.Getenv("ATTESTED") == "true"}
	r.Label, _, _ = strings.Cut(v.Pre, ".")
	if r.Changes, err = section(string(changelog), version); err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return errors.New("the program has no build info")
	}
	r.Module = info.Main.Path
	host, repo, _ := strings.Cut(r.Module, "/")
	r.Repo = cmp.Or(os.Getenv("GITHUB_REPOSITORY"), repo)
	r.URL = cmp.Or(os.Getenv("GITHUB_SERVER_URL"), "https://"+host) + "/" + r.Repo
	tags, err := exec.CommandContext(ctx, "git", "tag", "--list").Output()
	if err != nil {
		return fmt.Errorf("list the tags: %w", err)
	}
	r.Previous = previous(strings.Fields(string(tags)), prefix, v)
	return notes.Execute(out, r)
}

// section returns what changelog has under the heading of version.
func section(changelog, version string) (string, error) {
	var lines []string
	found, holds := false, false
	for line := range strings.Lines(changelog) {
		line = strings.TrimRight(line, " \r\n")
		if heading, ok := strings.CutPrefix(line, "## "); ok {
			if found {
				break
			}
			found = heading == version
			continue
		}
		if found {
			lines = append(lines, line)
			holds = holds || line != "" && !strings.HasPrefix(line, "#")
		}
	}
	if !holds {
		return "", fmt.Errorf("it says nothing under the heading ## %s", version)
	}
	return strings.TrimSpace(strings.Join(lines, "\n")), nil
}

// previous returns the tag of tags with prefix whose version comes right before
// v, or "" when there is none. A version that is no pre-release follows the
// last one like it, as its changes are those since then.
func previous(tags []string, prefix string, v semver.Version) string {
	var last semver.Version
	tag := ""
	for _, t := range tags {
		text, ok := strings.CutPrefix(t, prefix)
		if !ok {
			continue
		}
		w, err := semver.Parse(text)
		if err != nil || semver.Compare(w, v) >= 0 || v.Pre == "" && w.Pre != "" {
			continue
		}
		if tag == "" || semver.Compare(w, last) > 0 {
			tag, last = t, w
		}
	}
	return tag
}
