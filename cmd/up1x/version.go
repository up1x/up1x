package main

import (
	"cmp"
	"runtime/debug"
	"strings"
)

// version is the version of up1x and commit the one it was built from, both
// set with -ldflags when a release is built.
var version, commit string

// identity returns the version of up1x, as package.version writes one, and
// the commit it was built from, or "" when that is not known. What the build
// of a release set comes first, then what info says.
func identity(info *debug.BuildInfo) (string, string) {
	v, c := version, commit
	if info != nil {
		// Only go install <path>@<version> gives the module a sum. In a working
		// copy, Go makes up a version from the tags there.
		if v == "" && info.Main.Sum != "" {
			v = strings.TrimPrefix(info.Main.Version, "v")
		}
		if c == "" {
			c = revision(info.Settings)
		}
	}
	return cmp.Or(v, "0.1.0-dev"), c
}

// build returns what tells this build of up1x from another: its version, and for one
// that is no release the commit it was built from too, as SemVer writes the
// metadata of a build.
func build(info *debug.BuildInfo) string {
	v, c := identity(info)
	if version != "" || c == "" {
		return v
	}
	return v + "+" + c
}

// revision returns the commit in the settings of a build, with -dirty after it
// when the working copy had other changes.
func revision(settings []debug.BuildSetting) string {
	var rev, dirty string
	for _, s := range settings {
		switch {
		case s.Key == "vcs.revision":
			rev = s.Value
		case s.Key == "vcs.modified" && s.Value == "true":
			dirty = "-dirty"
		}
	}
	if rev == "" {
		return ""
	}
	return rev + dirty
}
