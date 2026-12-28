package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/semver"
)

const changelog = `# Changelog

## Unreleased

### Added

- Not released yet.

## 0.2.0

### Upgrade notes

- Read this first.

### Fixed

- A fix.

## 0.2.0-alpha.1

### Added

## 0.1.0

- The first.
`

func TestTheNotesHoldTheSectionOfTheVersionAlone(t *testing.T) {
	t.Parallel()
	for version, want := range map[string]string{
		"0.2.0": "### Upgrade notes\n\n- Read this first.\n\n### Fixed\n\n- A fix.",
		"0.1.0": "- The first.",
	} {
		if got, err := section(changelog, version); err != nil || got != want {
			t.Errorf("section %s = %q, %v; want %q", version, got, err, want)
		}
	}
	for _, version := range []string{"0.2.0-alpha.1", "0.2", "0.3.0"} {
		if got, err := section(changelog, version); err == nil {
			t.Errorf("section %s = %q, want an error, as it is empty or missing", version, got)
		}
	}
}

func TestThePreviousReleaseIsOneOfUp1x(t *testing.T) {
	t.Parallel()
	tags := []string{
		"plugins/exec/v0.1.0", "plugins/http/v0.1.5", "sdk/v0.1.9",
		"v0.1.0", "v0.1.0-alpha.1", "v0.1.0-alpha.10", "v0.1.0-alpha.2", "v0.2.0", "v0.2.0-alpha.1", "vnext",
	}
	for version, want := range map[string]string{
		"0.1.0-alpha.1":  "",
		"0.1.0-alpha.2":  "v0.1.0-alpha.1",
		"0.1.0-alpha.11": "v0.1.0-alpha.10",
		"0.1.0":          "",
		"0.2.0-alpha.1":  "v0.1.0",
		"0.2.0":          "v0.1.0",
		"0.2.1":          "v0.2.0",
	} {
		v, err := semver.Parse(version)
		if err != nil {
			t.Fatal(err)
		}
		if got := previous(tags, v); got != want {
			t.Errorf("before %s = %q, want %q", version, got, want)
		}
	}
}

func TestTheNotesSayOnlyWhatHoldsForTheRelease(t *testing.T) {
	t.Parallel()
	first := release{Version: "0.1.0-alpha.1", Label: "alpha", Changes: "- One.", Repo: "acme/up1x", URL: "https://github.com/acme/up1x", Tag: "v0.1.0-alpha.1"}
	later := release{Version: "0.2.0", Changes: "- Two.", Repo: "acme/up1x", URL: "https://github.com/acme/up1x", Tag: "v0.2.0", Previous: "v0.1.0", Attested: true}
	only := map[string]release{
		"> **Pre-release (alpha):**": first,
		"https://raw.githubusercontent.com/acme/up1x/main/install.sh | UP1X_VERSION=0.2.0 sh\n": later,
		"/acme/up1x/releases/download/v0.2.0/up1x_0.2.0_linux_amd64.tar.gz\n":                   later,
		"gh attestation verify up1x_0.2.0_linux_amd64.tar.gz --repo acme/up1x\n":                later,
		"**Full Changelog**: https://github.com/acme/up1x/compare/v0.1.0...v0.2.0\n":            later,
	}
	for _, r := range []release{first, later} {
		var b strings.Builder
		if err := notes.Execute(&b, r); err != nil {
			t.Fatal(err)
		}
		for text, of := range only {
			if strings.Contains(b.String(), text) != (of == r) {
				t.Errorf("%s: %q is there: %v\n%s", r.Version, text, of != r, b.String())
			}
		}
		if strings.Contains(b.String(), "\n\n\n") || !strings.HasSuffix(b.String(), "\n") {
			t.Errorf("%s: the paragraphs are not apart by one line:\n%s", r.Version, b.String())
		}
	}
}

// The changelogs name different versions, so that a version of the other one is missing.
func TestTheNotesOfTheSDKComeFromItsOwnChangelog(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "sdk"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"CHANGELOG.md":     changelog,
		"sdk/CHANGELOG.md": "# Changelog\n\n## 0.3.0-alpha.1\n\n### Added\n\n- A field.\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)
	var out bytes.Buffer
	for _, version := range []string{"sdk/v0.2.0", "sdk/v0.3.0", "sdk/0.3.0-alpha.1", "sdk/vnext"} {
		if err := run(t.Context(), []string{"notes", version}, &out); err == nil || out.Len() != 0 {
			t.Errorf("notes %s = %q, %v; want only an error", version, out.String(), err)
		}
	}
	if err := run(t.Context(), []string{"notes", "sdk/v0.3.0-alpha.1"}, &out); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{"> **Pre-release (alpha):**", "\n- A field.\n", "\ngo get github.com/up1x/up1x/sdk@v0.3.0-alpha.1\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("the notes lack %q:\n%s", want, got)
		}
	}
	for _, other := range []string{"install.sh", "curl", ".tar.gz", "checksums", "attestation"} {
		if strings.Contains(got, other) {
			t.Errorf("the notes have %q, which is of the program:\n%s", other, got)
		}
	}
	if strings.Contains(got, "\n\n\n") || !strings.HasSuffix(got, "```\n") {
		t.Errorf("the paragraphs are not apart by one line:\n%s", got)
	}
}
