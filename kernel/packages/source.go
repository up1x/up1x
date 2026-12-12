package packages

import (
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/semver"
)

// SourceKind says where a Package comes from.
type SourceKind int

// Kinds of sources.
const (
	// Local is a folder near the workspace, written as a path relative to
	// it.
	Local SourceKind = iota + 1
	// Official is an official Package, written <name>@<requirement>.
	Official
	// Git is a Package in a git repository, written
	// <host>/<path>@<version>, with //<folder> before the @ for a Package
	// in a folder of the repository, or git+<url>@<ref>.
	Git
)

// Source is an item of the packages of a Project.
type Source struct {
	// Item is the item as written. For a local Package it is the path of
	// its folder relative to the workspace.
	Item string
	Kind SourceKind
}

// ParseSource parses an item of the packages of a Project. A local path is
// written in clean form, starting with ./ or ../, and without @, since a
// local Package declares its own version. An official Package is written
// with a version requirement.
func ParseSource(item string) (Source, error) {
	switch {
	case item == "":
		return Source{}, errors.New("a Package source cannot be empty")
	case isLocal(item):
		return parseLocal(item)
	case strings.HasPrefix(item, "/"):
		return Source{}, fmt.Errorf("local Package %q must be written relative to the workspace, starting with ./ or ../", item)
	}
	at := strings.LastIndexByte(item, '@')
	if at <= 0 || at == len(item)-1 {
		return Source{}, fmt.Errorf("the Package source %q must be a local path starting with ./ or ../, or be written <source>@<version>, such as runtime@^0.1.0-alpha.1", item)
	}
	from, version := item[:at], item[at+1:]
	if strings.HasPrefix(from, "git+") || strings.Contains(from, "/") {
		return Source{Item: item, Kind: Git}, nil
	}
	if err := object.CheckName(from); err != nil {
		return Source{}, fmt.Errorf("the official Package %q: %w", item, err)
	}
	if _, err := semver.ParseReq(version); err != nil {
		return Source{}, fmt.Errorf("the official Package %q: %w", item, err)
	}
	return Source{Item: item, Kind: Official}, nil
}

// isLocal reports whether item is written as a local path.
func isLocal(item string) bool {
	return item == "." || item == ".." || strings.HasPrefix(item, "./") || strings.HasPrefix(item, "../")
}

func parseLocal(item string) (Source, error) {
	if strings.Contains(item, "@") {
		return Source{}, fmt.Errorf("local Package %q is written without @; its version is the one in its %s", item, fileYAML)
	}
	clean := path.Clean(item)
	want := clean
	if clean != "." && clean != ".." && !strings.HasPrefix(clean, "../") {
		want = "./" + clean
	}
	if item != want {
		return Source{}, fmt.Errorf("local Package %q must be written in clean form, as %q", item, want)
	}
	return Source{Item: item, Kind: Local}, nil
}
