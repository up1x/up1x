package userconfig

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"go.yaml.in/yaml/v4"
	"golang.org/x/sys/unix"

	"github.com/up1x/up1x/kernel/internal/atomicfile"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/value"
	"github.com/up1x/up1x/kernel/yamlval"
)

// trustFile is the record of trusted workspaces, which only up1x writes.
const trustFile = "trust.yaml"

// TrustRecord is what a user trusts about a workspace: the Packages its lock
// file pins and the sources its root files list.
type TrustRecord struct {
	// Path is the workspace folder. Trusted and Record resolve its symbolic
	// links.
	Path string
	// Lock is the digest of up1x.lock, or empty when the workspace has none.
	Lock string
	// Sources is the SourcesDigest of the packages of the workspace.
	Sources string
	// Profile is the security profile whose built-in objects the user was shown,
	// or empty in a record of before it was kept, which is that of a local
	// kernel.
	Profile string
	// Agents reports that the user has an agent at the command line judged as
	// themselves in the workspace.
	Agents bool
}

// trustEntry is one entry of trust.yaml.
type trustEntry struct {
	Path    string `json:"path" yaml:"path"`
	Lock    string `json:"lock" yaml:"lock"`
	Sources string `json:"sources" yaml:"sources"`
	Profile string `json:"profile,omitzero" yaml:"profile,omitempty"`
	Agents  bool   `json:"agents,omitzero" yaml:"agents,omitempty"`
	At      string `json:"at" yaml:"at"`
}

// trustFileContent is the content of trust.yaml.
type trustFileContent struct {
	Workspaces []trustEntry `json:"workspaces" yaml:"workspaces"`
}

// SourcesDigest returns the digest of items, the Package sources of a
// workspace as written, without regard to their order.
func SourcesDigest(items []string) (string, error) {
	sorted := slices.Sorted(slices.Values(items))
	if sorted == nil {
		sorted = []string{}
	}
	return jcs.Digest(sorted)
}

// Trusted reports whether the user trusts the workspace as r describes it:
// trust.yaml has an entry for its path with the same digests.
func (f *Folder) Trusted(r TrustRecord) (bool, error) {
	path, err := filepath.EvalSymlinks(r.Path)
	if err != nil {
		return false, fmt.Errorf("resolve workspace path: %w", err)
	}
	content, err := f.readTrust()
	if err != nil {
		return false, err
	}
	i, ok := find(content, path)
	return ok && content.Workspaces[i].Lock == r.Lock && content.Workspaces[i].Sources == r.Sources, nil
}

// Lookup returns what the user trusts about the workspace at path, and
// false when trust.yaml has no entry for it.
func (f *Folder) Lookup(path string) (TrustRecord, bool, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return TrustRecord{}, false, fmt.Errorf("resolve workspace path: %w", err)
	}
	content, err := f.readTrust()
	if err != nil {
		return TrustRecord{}, false, err
	}
	i, ok := find(content, resolved)
	if !ok {
		return TrustRecord{}, false, nil
	}
	e := content.Workspaces[i]
	return TrustRecord{Path: e.Path, Lock: e.Lock, Sources: e.Sources, Profile: e.Profile, Agents: e.Agents}, true, nil
}

// Record writes r to trust.yaml at the time at, replacing the entry for the
// same workspace. The file is replaced as a whole and has mode 0600.
func (f *Folder) Record(r TrustRecord, at time.Time) error {
	path, err := filepath.EvalSymlinks(r.Path)
	if err != nil {
		return fmt.Errorf("resolve workspace path: %w", err)
	}
	e := trustEntry{Path: path, Lock: r.Lock, Sources: r.Sources, Profile: r.Profile, Agents: r.Agents, At: at.UTC().Format(time.RFC3339)}
	return f.changeTrust(func(content *trustFileContent) bool {
		i, ok := find(content, path)
		if ok {
			content.Workspaces[i] = e
		} else {
			content.Workspaces = slices.Insert(content.Workspaces, i, e)
		}
		return true
	})
}

// Forget removes the entry for the workspace at path from trust.yaml, if there is one. The
// folder may be gone, so path is the one without symbolic links that the entry has.
func (f *Folder) Forget(path string) error {
	return f.changeTrust(func(content *trustFileContent) bool {
		i, ok := find(content, path)
		if ok {
			content.Workspaces = slices.Delete(content.Workspaces, i, i+1)
		}
		return ok
	})
}

// find returns where content has the entry for the workspace at path, or where it goes.
func find(content *trustFileContent, path string) (int, bool) {
	return slices.BinarySearchFunc(content.Workspaces, path, func(e trustEntry, p string) int { return cmp.Compare(e.Path, p) })
}

// changeTrust writes trust.yaml as change makes it, unless that reports no change.
func (f *Folder) changeTrust(change func(*trustFileContent) bool) error {
	// The kernel of another workspace may write its entry meanwhile. The one that comes
	// later waits, as it would bring back what it read before.
	root, err := os.OpenRoot(f.path)
	if err != nil {
		return fmt.Errorf("write %s: %w", trustFile, err)
	}
	defer func() { _ = root.Close() }()
	dir, err := root.Open(".")
	if err != nil {
		return fmt.Errorf("write %s: %w", trustFile, err)
	}
	defer func() { _ = dir.Close() }()
	if err := unix.Flock(int(dir.Fd()), unix.LOCK_EX); err != nil {
		return fmt.Errorf("write %s: lock its folder: %w", trustFile, err)
	}
	content, err := f.readTrust()
	if err != nil {
		return err
	}
	if !change(content) {
		return nil
	}
	data, err := yaml.Marshal(content)
	if err != nil {
		return fmt.Errorf("encode %s: %w", trustFile, err)
	}
	return atomicfile.Write(root, trustFile, data, 0o600)
}

// readTrust reads trust.yaml, sorted by path. A missing file has no
// entries.
func (f *Folder) readTrust() (*trustFileContent, error) {
	name := filepath.Join(f.path, trustFile)
	data, err := f.read(trustFile)
	if isNotExist(err) {
		return &trustFileContent{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the trusted workspaces: %w", err)
	}
	docs, err := yamlval.Parse(name, data)
	if err != nil {
		return nil, err
	}
	content := &trustFileContent{}
	switch len(docs) {
	case 0:
		return content, nil
	case 1:
	default:
		return nil, fmt.Errorf("%s holds more than one document; it is written by up1x only", name)
	}
	if err := value.UnmarshalValue(docs[0].Value, content); err != nil {
		return nil, fmt.Errorf("%s is not a record of trusted workspaces; it is written by up1x only: %w", name, err)
	}
	slices.SortFunc(content.Workspaces, func(a, b trustEntry) int { return cmp.Compare(a.Path, b.Path) })
	for i := 1; i < len(content.Workspaces); i++ {
		if p := content.Workspaces[i].Path; p == content.Workspaces[i-1].Path {
			return nil, fmt.Errorf("%s has two entries for workspace %s, but up1x writes one entry per workspace; remove both, and trust the workspace again", name, p)
		}
	}
	return content, nil
}
