package packages

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/internal/rootfile"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/manifest"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/semver"
	"github.com/up1x/up1x/kernel/value"
	"github.com/up1x/up1x/kernel/yamlval"
)

// The names of the Package file in the folder of a Package. A folder has
// exactly one of them.
const (
	fileYAML = "up1x-package.yaml"
	fileYML  = "up1x-package.yml"
)

// Package is a local Package, loaded from its folder.
type Package struct {
	// Source is the item of packages that names the Package.
	Source Source
	// Dir is the folder of the Package, with symbolic links resolved.
	Dir string
	// Manifest is the Package manifest, written in the Package file as a
	// manifest or in the short form.
	Manifest manifest.Manifest
	// Spec is the spec of Manifest.
	Spec kinds.PackageSpec
	// Version is the version of the Package.
	Version semver.Version
	// Definitions are the Definitions in the files that the definitions
	// patterns match, in path order.
	Definitions []manifest.Manifest
	// Policies are the policy proposals in the files that the policies
	// patterns match, in path order.
	Policies []manifest.Manifest
	// BuiltIns are the built-in objects in the files that the objects
	// patterns match, in the order of the objects items and, within an
	// item, of path.
	BuiltIns []BuiltIn
	// Digest is the digest of the content of the Package: its Package
	// file, the files its patterns match, and the program of its plugin.
	Digest string
}

// BuiltIn is a built-in object of a Package.
type BuiltIn struct {
	Manifest manifest.Manifest
	// Profiles are the security profiles the object is created in; every
	// profile when there are none.
	Profiles []kinds.Profile
}

// Name returns the name of the Package.
func (p *Package) Name() string {
	return p.Manifest.Object.Metadata.Name
}

// Objects returns the built-in objects that the Package creates under the
// security profile, in the order of the objects items and, within an item,
// of path.
func (p *Package) Objects(profile kinds.Profile) []manifest.Manifest {
	var out []manifest.Manifest
	for _, o := range p.BuiltIns {
		if len(o.Profiles) == 0 || slices.Contains(o.Profiles, profile) {
			out = append(out, o.Manifest)
		}
	}
	return out
}

// Load reads the local Packages that the Project lists under packages, in
// that order. dir is the workspace folder, and root is the folder that the
// Packages must be inside, as Root returns it. Problems are returned
// together as a yamlval.Errors sorted by file, line and column; a problem
// with an item itself is reported at the item.
func Load(ctx context.Context, project *manifest.Manifest, dir, root string) ([]*Package, error) {
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, fmt.Errorf("resolve the workspace folder: %w", err)
	}
	top, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, fmt.Errorf("resolve the folder of local Packages: %w", err)
	}
	if !within(top, resolved) {
		return nil, fmt.Errorf("workspace %s is not inside %s", resolved, top)
	}
	r, err := os.OpenRoot(top)
	if err != nil {
		return nil, fmt.Errorf("open the folder of local Packages: %w", err)
	}
	defer func() { _ = r.Close() }()
	l := &loader{root: r, top: top, dir: resolved, items: map[string]yamlval.Position{}}
	items, _ := project.Object.Spec["packages"].([]any)
	for i, v := range items {
		// The schema of the Project reports an item that is not a string.
		if item, ok := v.(string); ok {
			l.item(ctx, item, project.Position(fmt.Sprintf("/spec/packages/%d", i)))
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(l.errs) > 0 {
		l.errs.Sort()
		return nil, l.errs
	}
	return l.pkgs, nil
}

// loader holds what Load has read so far.
type loader struct {
	root *os.Root
	// top is the path of root and dir the workspace folder, both resolved.
	top, dir string
	// items maps each item to its position.
	items map[string]yamlval.Position
	pkgs  []*Package
	errs  yamlval.Errors
}

// item loads the Package that item, at pos, names.
func (l *loader) item(ctx context.Context, item string, pos yamlval.Position) {
	src, err := ParseSource(item)
	if err != nil {
		l.errs.Add(pos, err.Error())
		return
	}
	if src.Kind != Local {
		l.errs.Add(pos, fmt.Sprintf("the Package source %q is fetched with git, which is not supported yet; use a local Package, written ./path", item))
		return
	}
	if first, dup := l.items[item]; dup {
		l.errs.Add(pos, fmt.Sprintf("local Package %q is listed twice; it is first listed at %s", item, first))
		return
	}
	l.items[item] = pos
	p := l.local(ctx, src, pos)
	if p == nil {
		return
	}
	for _, q := range l.pkgs {
		if q.Dir == p.Dir {
			l.errs.Add(pos, fmt.Sprintf("local Package %q is the same folder as %q", item, q.Source.Item))
			return
		}
	}
	l.pkgs = append(l.pkgs, p)
}

// local loads the local Package src, at pos. It returns nil when the
// Package has a problem.
func (l *loader) local(ctx context.Context, src Source, pos yamlval.Position) *Package {
	full := filepath.Join(l.dir, filepath.FromSlash(src.Item))
	rel, err := filepath.Rel(l.top, full)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		l.errs.Add(pos, l.outside(src.Item, ""))
		return nil
	}
	resolved, err := filepath.EvalSymlinks(full)
	if err != nil {
		l.errs.Add(pos, fmt.Sprintf("cannot open local Package %q: %s", src.Item, rootfile.Cause(err)))
		return nil
	}
	if !within(l.top, resolved) {
		l.errs.Add(pos, l.outside(src.Item, " through a symbolic link"))
		return nil
	}
	r, err := l.root.OpenRoot(rel)
	if err != nil {
		l.errs.Add(pos, fmt.Sprintf("cannot open local Package %q: %s", src.Item, rootfile.Cause(err)))
		return nil
	}
	defer func() { _ = r.Close() }()
	pl := &pkgLoader{
		loader: l,
		root:   r,
		pos:    pos,
		before: len(l.errs),
		p:      &Package{Source: src, Dir: resolved},
		hashes: map[string]string{},
		seen:   map[object.Key]yamlval.Position{},
	}
	return pl.load(ctx)
}

// outside returns the problem of a local Package that leads out of the
// folder of local Packages, how.
func (l *loader) outside(item, how string) string {
	if l.top == l.dir {
		return fmt.Sprintf("local Package %q leads out of the workspace%s; a workspace that is not in a git repository keeps its local Packages inside it", item, how)
	}
	return fmt.Sprintf("local Package %q leads out of the git repository %s%s; a local Package must be in the same repository as the workspace", item, l.top, how)
}

// pkgLoader loads one local Package.
type pkgLoader struct {
	*loader
	root *os.Root
	// pos is the position of the item that names the Package.
	pos yamlval.Position
	// before is the number of problems before the Package was loaded.
	before int
	p      *Package
	// hashes maps the path of each file of the content, relative to the
	// folder, to the lowercase hex SHA-256 of its bytes.
	hashes map[string]string
	// seen maps each object the Package declares to the position of its
	// name.
	seen map[object.Key]yamlval.Position
}

func (pl *pkgLoader) load(ctx context.Context) *Package {
	m, ok := pl.readManifest()
	if !ok {
		return nil
	}
	p := pl.p
	p.Manifest = m
	if err := value.UnmarshalValue(m.Object.Spec, &p.Spec); err != nil {
		pl.errs.Add(m.Position("/spec"), err.Error())
		return nil
	}
	v, err := semver.Parse(p.Spec.Version)
	if err != nil {
		pl.errs.Add(m.Position("/spec/version"), err.Error())
		return nil
	}
	p.Version = v
	pl.entry()
	pl.content(ctx)
	if ctx.Err() != nil || len(pl.errs) > pl.before {
		return nil
	}
	return pl.digest()
}

// file returns the path of the file name of the Package relative to the
// workspace, for positions.
func (pl *pkgLoader) file(name string) string {
	return path.Join(pl.p.Source.Item, name)
}

// readManifest reads the Package file and returns the valid Package
// manifest in it.
func (pl *pkgLoader) readManifest() (manifest.Manifest, bool) {
	item := pl.p.Source.Item
	var names []string
	for _, n := range []string{fileYAML, fileYML} {
		_, err := pl.root.Lstat(n)
		switch {
		case err == nil:
			names = append(names, n)
		case !errors.Is(err, fs.ErrNotExist):
			pl.errs.Add(pl.pos, fmt.Sprintf("cannot read %s of local Package %q: %s", n, item, rootfile.Cause(err)))
			return manifest.Manifest{}, false
		}
	}
	switch len(names) {
	case 0:
		pl.errs.Add(pl.pos, fmt.Sprintf("local Package %q has no %s", item, fileYAML))
		return manifest.Manifest{}, false
	case 2:
		pl.errs.Add(pl.pos, fmt.Sprintf("local Package %q has both %s and %s; keep one", item, fileYAML, fileYML))
		return manifest.Manifest{}, false
	}
	name := names[0]
	docs, ok := pl.parse(name)
	if !ok {
		return manifest.Manifest{}, false
	}
	switch {
	case len(docs) == 0:
		pl.errs.Add(yamlval.Position{File: pl.file(name)}, "the Package file is empty; write the short form, with package.name and package.version, or a Package manifest")
		return manifest.Manifest{}, false
	case len(docs) > 1:
		pl.errs.Add(docs[1].Position(""), fmt.Sprintf("%s holds one document, the Package", name))
		return manifest.Manifest{}, false
	}
	d := &docs[0]
	var m manifest.Manifest
	var errs yamlval.Errors
	if manifest.Is(d.Value) {
		m, errs = manifest.Decode(d)
		if len(errs) == 0 && m.Object.Kind != kinds.Package {
			errs.Add(m.Position("/kind"), fmt.Sprintf("%s declares a Package; this manifest is of kind %s", name, m.Object.Kind))
		}
	} else {
		m, errs = shortForm(d)
	}
	if len(errs) == 0 {
		errs = m.Validate()
	}
	pl.errs = append(pl.errs, errs...)
	return m, len(errs) == 0
}

// parse reads the YAML file name of the Package, adds it to the content,
// and returns its documents.
func (pl *pkgLoader) parse(name string) ([]yamlval.Document, bool) {
	file := pl.file(name)
	data, err := rootfile.Read(pl.root, name)
	if err != nil {
		pl.errs.Add(yamlval.Position{File: file}, "cannot read the file: "+rootfile.Cause(err))
		return nil, false
	}
	sum := sha256.Sum256(data)
	pl.hashes[name] = hex.EncodeToString(sum[:])
	docs, err := yamlval.Parse(file, data)
	if err != nil {
		if list, ok := errors.AsType[yamlval.Errors](err); ok {
			pl.errs = append(pl.errs, list...)
		} else {
			pl.errs.Add(yamlval.Position{File: file}, err.Error())
		}
		return nil, false
	}
	return docs, true
}

// hash adds the file name of the Package to the content without reading it
// as YAML, and returns the file information.
func (pl *pkgLoader) hash(name string) (fs.FileInfo, error) {
	f, err := rootfile.Open(pl.root, name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, err
	}
	pl.hashes[name] = hex.EncodeToString(h.Sum(nil))
	return info, nil
}

// entry checks the program of the plugin and adds it to the content.
func (pl *pkgLoader) entry() {
	plugin := pl.p.Spec.Plugin
	if plugin == nil {
		return
	}
	m := &pl.p.Manifest
	at := m.Position("/spec/plugin/entry")
	switch {
	case plugin.Entry == "":
		pl.errs.Add(m.Position("/spec/plugin"), "the plugin needs entry, the program that runs it")
		return
	case !fs.ValidPath(plugin.Entry) || plugin.Entry == ".":
		pl.errs.Add(at, fmt.Sprintf("entry %q must be a clean path inside the Package folder", plugin.Entry))
		return
	}
	info, err := pl.hash(plugin.Entry)
	switch {
	case err != nil:
		pl.errs.Add(at, fmt.Sprintf("entry %s cannot be used: %s; up1x does not build a local Package, so build its program first", plugin.Entry, rootfile.Cause(err)))
	case info.Mode().Perm()&0o111 == 0:
		pl.errs.Add(at, fmt.Sprintf("entry %s is not executable", plugin.Entry))
	}
}
