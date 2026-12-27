package main

import (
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

func TestThePreviousReleaseIsOneOfTheSameComponent(t *testing.T) {
	t.Parallel()
	tags := []string{
		"plugins/exec/v0.1.0", "plugins/exec/v0.9.0", "plugins/http/v0.1.5", "sdk/v0.1.9",
		"v0.1.0", "v0.1.0-alpha.1", "v0.1.0-alpha.10", "v0.1.0-alpha.2", "v0.2.0", "v0.2.0-alpha.1", "vnext",
	}
	for _, c := range []struct{ prefix, version, want string }{
		{"v", "0.1.0-alpha.1", ""},
		{"v", "0.1.0-alpha.2", "v0.1.0-alpha.1"},
		{"v", "0.1.0-alpha.11", "v0.1.0-alpha.10"},
		{"v", "0.1.0", ""},
		{"v", "0.2.0-alpha.1", "v0.1.0"},
		{"v", "0.2.0", "v0.1.0"},
		{"v", "0.2.1", "v0.2.0"},
		{"plugins/exec/v", "0.2.0", "plugins/exec/v0.1.0"},
		{"plugins/flow/v", "0.2.0", ""},
	} {
		v, err := semver.Parse(c.version)
		if err != nil {
			t.Fatal(err)
		}
		if got := previous(tags, c.prefix, v); got != c.want {
			t.Errorf("before %s%s = %q, want %q", c.prefix, c.version, got, c.want)
		}
	}
}

func TestTheNotesSayOnlyWhatHoldsForTheRelease(t *testing.T) {
	t.Parallel()
	first := release{Component: "exec", Version: "0.1.0-alpha.1", Label: "alpha", Changes: "- One.", Repo: "acme/up1x", URL: "https://github.com/acme/up1x", Tag: "plugins/exec/v0.1.0-alpha.1"}
	later := release{Component: "up1x", Version: "0.2.0", Changes: "- Two.", Module: "example.com/up1x", Repo: "acme/up1x", URL: "https://github.com/acme/up1x", Tag: "v0.2.0", Previous: "v0.1.0", Attested: true}
	only := map[string]release{
		"> **Pre-release (alpha):**":                 first,
		"You do not need to download these archives": first,
		"packages: [exec@^0.1.0-alpha.1]":            first,
		"https://raw.githubusercontent.com/acme/up1x/main/install.sh | UP1X_VERSION=0.2.0 sh\n": later,
		"go install example.com/up1x/cmd/up1x@v0.2.0\n":                                         later,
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
				t.Errorf("%s: %q is there: %v\n%s", r.Component, text, of != r, b.String())
			}
		}
		if strings.Contains(b.String(), "\n\n\n") || !strings.HasSuffix(b.String(), "\n") {
			t.Errorf("%s: the paragraphs are not apart by one line:\n%s", r.Component, b.String())
		}
	}
}
