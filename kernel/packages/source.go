package packages

import (
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"
	"unicode"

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
	// Bundled is a Package that is part of the up1x program. No item names it,
	// and Folder is its name.
	Bundled
)

// officialRepository holds the official Packages, each in plugins/<name>.
const officialRepository = "https://github.com/up1x/up1x"

// Source is an item of the packages of a Project.
type Source struct {
	// Item is the item as written. For a local Package it is the path of
	// its folder relative to the workspace.
	Item string
	Kind SourceKind
	// Repository is the URL of the git repository of a Package that is not
	// local, and Folder the folder of the Package in it, empty for its root.
	Repository, Folder string
	// Ref is the branch or tag that git+<url>@<ref> names. Without one, the
	// version of a Package that is not local is the highest that Req matches.
	Ref string
	Req semver.Req
	// Exact is the version that @v<version> names, whose tag has that
	// version to the letter, in place of Req.
	Exact string
}

// Outside reports whether the Package comes from outside the workspace and up1x:
// from git, as an official one that is not part of up1x does too.
func (s Source) Outside() bool { return s.Kind == Official || s.Kind == Git }

// matches reports whether the source takes version v.
func (s Source) matches(v semver.Version) bool {
	if s.Exact != "" {
		return v.String() == s.Exact
	}
	return s.Req.Matches(v)
}

// String names the Package of the source in a message.
func (s Source) String() string {
	switch s.Kind {
	case Local:
		return fmt.Sprintf("local Package %q", s.Item)
	case Bundled:
		return fmt.Sprintf("Package %q of up1x", s.Folder)
	case Official, Git:
	}
	return fmt.Sprintf("Package %q", s.Item)
}

// Address returns where a Package that is not local comes from, without its
// version, as the item writes it, or, for an official one, as the item that
// it is short for: github.com/up1x/up1x//plugins/exec.
func (s Source) Address() string {
	if s.Ref != "" {
		return "git+" + s.Repository
	}
	address := strings.TrimPrefix(s.Repository, "https://")
	if s.Folder != "" {
		address += "//" + s.Folder
	}
	return address
}

// FromUp1x reports whether the Package is part of up1x or comes from a
// repository of up1x itself, whose Packages use the groups reserved for it.
func (s Source) FromUp1x() bool {
	if s.Kind == Bundled {
		return true
	}
	u, err := url.Parse(s.Repository)
	return err == nil && u.Scheme != "file" && u.Host == "github.com" && strings.HasPrefix(u.Path, "/up1x/")
}

// tagPrefix is what precedes the version in the tags of the Package.
func (s Source) tagPrefix() string {
	if s.Folder == "" {
		return "v"
	}
	return s.Folder + "/v"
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
	if holdsPassword(item) {
		return Source{}, errors.New("the URL of a repository in packages holds no password; remove it, and git asks its credential helper for one")
	}
	at := strings.LastIndexByte(item, '@')
	if at <= 0 || at == len(item)-1 {
		return Source{}, fmt.Errorf("the Package source %q must be a local path starting with ./ or ../, or be written <source>@<version>, such as github.com/acme/webapp@^1.2", item)
	}
	from, version := item[:at], item[at+1:]
	src := Source{Item: item, Kind: Git}
	var err error
	if address, ok := strings.CutPrefix(from, "git+"); ok {
		src.Repository, src.Ref = address, version
		if err = checkURL(address); err == nil {
			err = checkRef(version)
		}
	} else if strings.Contains(from, "/") {
		repo, folder, inFolder := strings.Cut(from, "//")
		src.Repository, src.Folder = "https://"+repo, folder
		if err = checkURL(src.Repository); err == nil && inFolder {
			err = checkPath(folder)
		}
		if err == nil {
			src.Req, src.Exact, err = parseVersion(version)
		}
	} else {
		src.Kind, src.Repository, src.Folder = Official, officialRepository, "plugins/"+from
		if err = object.CheckName(from); err == nil {
			src.Req, err = semver.ParseReq(version)
		}
		if err != nil {
			return Source{}, fmt.Errorf("the official Package %q: %w", item, err)
		}
	}
	if err != nil {
		return Source{}, fmt.Errorf("the Package source %q: %w", item, err)
	}
	return src, nil
}

// parseVersion parses what follows the @ of a repository: a requirement, or
// v and a version for that version alone.
func parseVersion(s string) (req semver.Req, exact string, err error) {
	if v, ok := strings.CutPrefix(s, "v"); ok {
		if _, err := semver.Parse(v); err == nil {
			return semver.Req{}, v, nil
		}
	}
	if req, err = semver.ParseReq(s); err != nil {
		return semver.Req{}, "", fmt.Errorf("%w; write a requirement such as ^1.2 or a version such as v1.2.3, or git+https://<host>/<path>@<branch> for a branch", err)
	}
	return req, "", nil
}

// userPassword is a user and a password at the start of a URL without its
// scheme, and hostPort a host and its port, which look alike.
var (
	userPassword = regexp.MustCompile(`^[^/@:]*:[^@]*@`)
	hostPort     = regexp.MustCompile(`^[^/@:]+:[0-9]+/`)
)

// holdsPassword reports whether item holds a password, which no message may
// repeat.
func holdsPassword(item string) bool {
	address, isURL := strings.CutPrefix(item, "git+")
	if _, rest, ok := strings.Cut(address, "://"); ok {
		address = rest
	} else if isURL {
		return false
	}
	return userPassword.MatchString(address) && !hostPort.MatchString(address)
}

// hostName and pathPart are what a URL and a folder are made of. They leave
// out a leading -, which ssh would read as an option, and % escapes, which
// could hide a .. from the checks here.
var (
	hostName = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?(:[0-9]+)?$`)
	userName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*$`)
	pathPart = regexp.MustCompile(`^[A-Za-z0-9._~+-]+$`)
)

// checkURL checks the URL of a repository.
func checkURL(address string) error {
	u, err := url.Parse(address)
	if err != nil {
		return errors.New("the URL of the repository is not valid")
	}
	switch {
	case u.Scheme != "https" && u.Scheme != "ssh" && u.Scheme != "file":
		return fmt.Errorf("a repository is reached by https, ssh or file, not by %q", u.Scheme)
	case u.Scheme == "file" && (u.Host != "" || u.User != nil):
		return errors.New("a file URL is written file:///<path>")
	case u.Scheme != "file" && !hostName.MatchString(u.Host):
		return fmt.Errorf("%q is not the name of a host", u.Host)
	case u.User != nil && !userName.MatchString(u.User.Username()):
		return errors.New("the user in the URL of the repository is not valid")
	case u.RawQuery != "" || u.ForceQuery || u.Fragment != "":
		return errors.New("the URL of a repository has no ? and no #")
	case strings.Contains(u.Path, "//"):
		return errors.New("a folder of a repository is only named in the form <host>/<path>//<folder>@<version>")
	}
	return checkPath(strings.TrimPrefix(u.EscapedPath(), "/"))
}

// checkPath checks the path of a repository or of a folder in one.
func checkPath(p string) error {
	for part := range strings.SplitSeq(p, "/") {
		if part == "." || part == ".." || !pathPart.MatchString(part) {
			return fmt.Errorf("%q is not a clean path of letters, digits and . _ ~ + -", p)
		}
	}
	return nil
}

// checkRef checks the name of a branch or tag.
func checkRef(ref string) error {
	if strings.ContainsAny(ref, " ~^:?*[\\") || strings.ContainsFunc(ref, unicode.IsControl) {
		return fmt.Errorf("%q is not the name of a branch or tag; a version requirement is written <host>/<path>@<requirement>", ref)
	}
	return nil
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
