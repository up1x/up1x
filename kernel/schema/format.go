package schema

import (
	"errors"
	"path"
	"slices"
	"strings"
)

// The formats up1x adds: a path of a file or of a folder in the workspace.
const (
	formatFile = "up1x-file"
	formatDir  = "up1x-dir"
)

// checkedFormats are the formats of JSON Schema 2020-12 that the validator
// checks.
var checkedFormats = []string{
	"date-time", "date", "time", "duration",
	"email", "hostname", "ipv4", "ipv6",
	"uri", "uri-reference", "iri", "iri-reference", "uri-template", "uuid",
	"json-pointer", "relative-json-pointer", "regex",
}

// uncheckedFormats are the formats of JSON Schema 2020-12 that the
// validator cannot check. A schema may not use them, because a format that
// is not checked would let any string through.
var uncheckedFormats = []string{"idn-email", "idn-hostname"}

// formatProblem returns why a schema may not use the format name, or "".
func formatProblem(name string) string {
	switch {
	case name == formatFile || name == formatDir || slices.Contains(checkedFormats, name):
		return ""
	case slices.Contains(uncheckedFormats, name):
		return "format " + quote(name) + " is not supported yet"
	default:
		return "unknown format " + quote(name)
	}
}

// checkPath checks the syntax of a path that the format up1x-file or
// up1x-dir describes: not empty, without NUL, relative, and inside the
// folder it is relative to after cleaning. Where the path leads through
// symbolic links is checked when the path is used.
func checkPath(v any) error {
	s, ok := v.(string)
	if !ok {
		return nil
	}
	switch {
	case s == "":
		return errors.New("the path is empty")
	case strings.ContainsRune(s, 0):
		return errors.New("the path contains a NUL character")
	case path.IsAbs(s):
		return errors.New("the path is absolute; write it relative to the workspace")
	}
	if c := path.Clean(s); c == ".." || strings.HasPrefix(c, "../") {
		return errors.New("the path leads out of the workspace")
	}
	return nil
}
