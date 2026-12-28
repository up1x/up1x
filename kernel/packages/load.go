package packages

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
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

// Package is a Package, loaded from its folder.
type Package struct {
	// Source is the item of packages that names the Package.
	Source Source
	// Dir is the folder of the Package, with symbolic links resolved. For a
	// Package from git it is in the cache.
	Dir string
	// Commit is the git commit of a Package that is not local.
	Commit string
	// Binaries are the archives that hold the program of the plugin of a
	// Package from git, one for each system, sorted by name.
	Binaries []Binary
	// Program is the absolute path of the program of its plugin for this
	// system, empty without a plugin and for a Bundled Package, whose program is
	// up1x itself, run with Args.
	Program string
	Args    []string
	// Warnings are what the user should know of its source.
	Warnings []string
	// Manifest is the Package manifest, written in the Package file as a
	// manifest or in the short form.
	Manifest manifest.Manifest
	// Spec is the spec of Manifest.
	Spec kinds.PackageSpec
	// Version is the version of the Package.
	Version semver.Version
	// Definitions are the Definitions in the Package file, and those in the
	// files that the definitions patterns match, in path order.
	Definitions []manifest.Manifest
	// Policies are the policy proposals in the files that the policies
	// patterns match, in path order.
	Policies []manifest.Manifest
	// BuiltIns are the built-in objects in the files that the objects
	// patterns match, in the order of the objects items and, within an
	// item, of path.
	BuiltIns []BuiltIn
	// Digest is the digest of the content of the Package: its Package
	// file, the files its patterns match, and the program of its plugin, or,
	// for a Package from git, Binaries.
	Digest string
	// hashes maps the path of each file of the content, relative to the
	// folder, to the lowercase hex SHA-256 of its bytes.
	hashes map[string]string
	// entryMatched reports whether a pattern matches plugin.entry, so that it
	// counts as a file of the content next to the archives of a release.
	entryMatched bool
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

// Pin is what the lock file records of a Package from git.
type Pin struct {
	Version, Commit, Digest string
	Binaries                []Binary
	// Update resolves the item again and reads the checksum file of its
	// release again, as if nothing were recorded. A tag that moved still
	// warns.
	Update bool
}

// equal compares Update too: what was fetched for an update may be newer than
// the lock file, and must not pass for an apply that keeps to it.
func (p Pin) equal(q Pin) bool {
	return p.Version == q.Version && p.Commit == q.Commit && p.Digest == q.Digest && p.Update == q.Update && slices.Equal(p.Binaries, q.Binaries)
}

// Options say where Load takes the Packages from git from.
type Options struct {
	// Cache is the folder they are kept in, that of CacheDir when empty.
	Cache string
	// Offline uses only what the cache holds.
	Offline bool
	// Pins are the versions that the lock file records, by item. A pinned
	// item is not resolved again, unless its Pin says so.
	Pins map[string]Pin
	// Env holds variables for git, by name, that the environment of the
	// kernel may lack.
	Env map[string]string
	// Releases takes the requests for the releases of github.com in place of
	// http.DefaultTransport, for tests. No setting of the user or of a
	// workspace leads here.
	Releases http.RoundTripper
	// Fetched is what Fetch found, so that Load fetches nothing. Nil makes
	// Load fetch.
	Fetched map[string]Fetched
}

// ErrStale is given by Load when Options.Fetched is of other items, or of
// another lock file, than those it loads.
var ErrStale = errors.New("the workspace changed while its Packages were fetched")

// Load reads the Packages that the Project lists under packages, in that
// order, fetching those from git that the cache does not hold. dir is the
// workspace folder, and root is the folder that the local Packages must be
// inside, as Root returns it. Problems are returned
// together as a yamlval.Errors sorted by file, line and column; a problem
// with an item itself is reported at the item.
func Load(ctx context.Context, project *manifest.Manifest, dir, root string, opts Options) ([]*Package, error) {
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
	if opts.Fetched == nil {
		if opts.Fetched, err = Fetch(ctx, project, opts); err != nil {
			return nil, err
		}
	}
	l := &loader{root: r, top: top, dir: resolved, opts: opts, items: map[string]yamlval.Position{}, repos: map[string]string{}}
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
	if l.stale {
		return nil, ErrStale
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
	opts     Options
	// items maps each item to its position.
	items map[string]yamlval.Position
	// repos maps the repository and folder of each Package from git to its
	// item.
	repos map[string]string
	// stale is set when opts.Fetched does not fit an item.
	stale bool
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
	if first, dup := l.items[item]; dup {
		l.errs.Add(pos, fmt.Sprintf("%s is listed twice; it is first listed at %s", src, first))
		return
	}
	l.items[item] = pos
	if src.Kind != Local {
		if p := l.git(ctx, src, pos); p != nil {
			l.pkgs = append(l.pkgs, p)
		}
		return
	}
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
	return l.disk(r, &Package{Source: src, Dir: resolved}, nil, pos).load(ctx)
}

// disk is folder for the folder r of a disk, whose files may be anything: only a
// regular file is read, and no path or symbolic link leads out of r.
func (l *loader) disk(r *os.Root, p *Package, co *checkout, pos yamlval.Position) *pkgLoader {
	pl := l.folder(r.FS(), p, co, pos)
	pl.open = func(name string) (fs.File, error) { return rootfile.Open(r, name) }
	return pl
}

// folder returns the loader of p, at pos, whose files are files. co is the
// checkout of a Package from git, nil for any other.
func (l *loader) folder(files fs.FS, p *Package, co *checkout, pos yamlval.Position) *pkgLoader {
	p.hashes = map[string]string{}
	pl := &pkgLoader{
		loader: l,
		files:  files,
		open:   files.Open,
		pos:    pos,
		before: len(l.errs),
		p:      p,
		co:     co,
		seen:   map[object.Key]yamlval.Position{},
	}
	if co != nil {
		pl.skipped = co.skipped
	}
	return pl
}

// git loads the Package src, at pos, from its repository or the cache. It
// returns nil when the Package has a problem.
func (l *loader) git(ctx context.Context, src Source, pos yamlval.Position) *Package {
	at := src.Repository + "//" + src.Folder
	if first, dup := l.repos[at]; dup {
		l.errs.Add(pos, fmt.Sprintf("%s is the Package of %q too; a Project uses one version of a Package", src, first))
		return nil
	}
	l.repos[at] = src.Item
	pin := l.opts.Pins[src.Item]
	f, ok := l.opts.Fetched[src.Item]
	if !ok || !f.pin.equal(pin) {
		l.stale = true
		return nil
	}
	if f.err != nil {
		l.errs.Add(pos, fmt.Sprintf("%s: %v", src, f.err))
		return nil
	}
	co := f.co
	r, err := os.OpenRoot(co.dir)
	if err != nil {
		l.errs.Add(pos, fmt.Sprintf("%s: %v", src, err))
		return nil
	}
	defer func() { _ = r.Close() }()
	p := l.disk(r, &Package{Source: src, Dir: co.dir, Commit: co.commit, Warnings: co.warnings}, co, pos).load(ctx)
	if p != nil && !pin.Update && pin.Commit == co.commit && pin.Digest != p.Digest {
		l.errs.Add(pos, fmt.Sprintf("the content of commit %s of %s does not have the digest that up1x.lock records; remove %s to fetch it again, and if that does not help, up1x.lock was changed by something other than up1x", co.commit, src, co.dir))
		return nil
	}
	return p
}

// outside returns the problem of a local Package that leads out of the
// folder of local Packages, how.
func (l *loader) outside(item, how string) string {
	if l.top == l.dir {
		return fmt.Sprintf("local Package %q leads out of the workspace%s; a workspace that is not in a git repository keeps its local Packages inside it", item, how)
	}
	return fmt.Sprintf("local Package %q leads out of the git repository %s%s; a local Package must be in the same repository as the workspace", item, l.top, how)
}

// pkgLoader loads one Package.
type pkgLoader struct {
	*loader
	// files are the files of the Package, and open opens one to read it.
	files fs.FS
	open  func(name string) (fs.File, error)
	// pos is the position of the item that names the Package.
	pos yamlval.Position
	// before is the number of problems before the Package was loaded.
	before int
	p      *Package
	// co is the checkout of a Package from git.
	co *checkout
	// skipped are the files that the folder leaves out, as their names do
	// not work on every system.
	skipped []string
	// version is the version of a Bundled Package.
	version string
	// named is the name of the Package file, when it is not one of fileYAML
	// and fileYML.
	named string
	// name is the name of the Package file once it is read, and more are its
	// documents after the Package.
	name string
	more []yamlval.Document
	// seen maps each object the Package declares to the position of its
	// name.
	seen map[object.Key]yamlval.Position
}

func (pl *pkgLoader) load(ctx context.Context) *Package {
	if !pl.head() {
		return nil
	}
	pl.entry()
	pl.content(ctx)
	if ctx.Err() != nil || len(pl.errs) > pl.before {
		return nil
	}
	var err error
	if pl.p.Digest, err = contentDigest(pl.p.hashes); err != nil {
		pl.errs.Add(pl.pos, fmt.Sprintf("cannot take the digest of %s: %v", pl.p.Source, err))
		return nil
	}
	return pl.p
}

// head reads the manifest, the spec and the version of the Package, and
// reports whether they are valid and, for a Package from git, those that its
// source and its tag name.
func (pl *pkgLoader) head() bool {
	m, ok := pl.readManifest()
	if !ok {
		return false
	}
	p := pl.p
	p.Manifest = m
	if err := value.UnmarshalValue(m.Object.Spec, &p.Spec); err != nil {
		pl.errs.Add(m.Position("/spec"), err.Error())
		return false
	}
	v, err := semver.Parse(p.Spec.Version)
	if err != nil {
		pl.errs.Add(m.Position("/spec/version"), err.Error())
		return false
	}
	p.Version = v
	_, name, _ := strings.Cut(p.Source.Folder, "/")
	switch {
	case p.Source.Kind == Official && p.Name() != name:
		pl.errs.Add(m.Position("/metadata/name"), fmt.Sprintf("%s is named %s", p.Source, p.Name()))
		return false
	case pl.co != nil && pl.co.version != "" && p.Spec.Version != pl.co.version:
		pl.errs.Add(m.Position("/spec/version"), fmt.Sprintf("the tag of %s is version %s, but its %s says version %s; they must be the same", p.Source, pl.co.version, fileYAML, p.Spec.Version))
		return false
	}
	return true
}

// file returns the path of the file name of the Package relative to the
// workspace, for positions.
func (pl *pkgLoader) file(name string) string {
	src := pl.p.Source
	switch src.Kind {
	case Local:
		return path.Join(src.Item, name)
	case Bundled:
		return path.Join(src.Item, src.Folder, name)
	case Official, Git:
	}
	return src.Item + "/" + name
}

// findFile returns the name of the Package file.
func (pl *pkgLoader) findFile() (string, bool) {
	if pl.named != "" {
		return pl.named, true
	}
	src := pl.p.Source
	var names []string
	for _, n := range []string{fileYAML, fileYML} {
		if slices.Contains(pl.skipped, n) {
			pl.errs.Add(pl.pos, fmt.Sprintf("%s of %s cannot be used: %s", n, src, notPortable))
			return "", false
		}
		_, err := fs.Lstat(pl.files, n)
		switch {
		case err == nil:
			names = append(names, n)
		case !errors.Is(err, fs.ErrNotExist):
			pl.errs.Add(pl.pos, fmt.Sprintf("cannot read %s of %s: %s", n, src, rootfile.Cause(err)))
			return "", false
		}
	}
	switch len(names) {
	case 0:
		pl.errs.Add(pl.pos, fmt.Sprintf("%s has no %s", src, fileYAML))
		return "", false
	case 2:
		pl.errs.Add(pl.pos, fmt.Sprintf("%s has both %s and %s; keep one", src, fileYAML, fileYML))
		return "", false
	}
	return names[0], true
}

// readManifest reads the Package file and returns the valid Package
// manifest in it, its first document. It keeps the others for content.
func (pl *pkgLoader) readManifest() (manifest.Manifest, bool) {
	name, ok := pl.findFile()
	if !ok {
		return manifest.Manifest{}, false
	}
	docs, ok := pl.parse(name)
	if !ok {
		return manifest.Manifest{}, false
	}
	if len(docs) == 0 {
		pl.errs.Add(yamlval.Position{File: pl.file(name)}, "the Package file is empty; write the short form, with package.name and package.version, or a Package manifest")
		return manifest.Manifest{}, false
	}
	pl.name, pl.more = name, docs[1:]
	d := &docs[0]
	var m manifest.Manifest
	var errs yamlval.Errors
	if manifest.Is(d.Value) {
		m, errs = manifest.Decode(d)
		if len(errs) == 0 && m.Object.Kind != kinds.Package {
			errs.Add(m.Position("/kind"), fmt.Sprintf("the first document of %s is the Package; this manifest is of kind %s", name, m.Object.Kind))
		}
	} else {
		m, errs = shortForm(d)
	}
	if len(errs) == 0 && pl.version != "" {
		m.Object.Spec["version"] = pl.version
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
	data, err := pl.read(name)
	if err != nil {
		pl.errs.Add(yamlval.Position{File: file}, "cannot read the file: "+rootfile.Cause(err))
		return nil, false
	}
	sum := sha256.Sum256(data)
	pl.p.hashes[name] = hex.EncodeToString(sum[:])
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

// read returns the content of the file name of the Package.
func (pl *pkgLoader) read(name string) ([]byte, error) {
	f, err := pl.open(name)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(f)
	return data, errors.Join(err, f.Close())
}

// hash adds the file name of the Package to the content without reading it
// as YAML, and returns the file information.
func (pl *pkgLoader) hash(name string) (fs.FileInfo, error) {
	f, err := pl.open(name)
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
	pl.p.hashes[name] = hex.EncodeToString(h.Sum(nil))
	return info, nil
}

// releasePath precedes the name of an archive of the release in the content
// of a Package. No clean path of a file starts with it.
const releasePath = "release://"

// programPath stands for the up1x program in the content of a Bundled Package.
const programPath = releasePath + "up1x"

// entryProblem returns why name cannot be the entry of a plugin, or "".
func entryProblem(name string) string {
	switch {
	case name == "":
		return "the plugin needs entry, the program that runs it"
	case !fs.ValidPath(name) || name == ".":
		return fmt.Sprintf("entry %q must be a clean path inside the Package folder", name)
	}
	return ""
}

// entry checks the program of the plugin and adds it to the content.
func (pl *pkgLoader) entry() {
	plugin := pl.p.Spec.Plugin
	if plugin == nil {
		return
	}
	m := &pl.p.Manifest
	at := m.Position("/spec/plugin/entry")
	if pl.p.Source.Kind == Bundled {
		if plugin.Entry != "" {
			pl.errs.Add(at, "the program of a plugin of up1x is up1x, so it has no entry")
		}
		return
	}
	if msg := entryProblem(plugin.Entry); msg != "" {
		if plugin.Entry == "" {
			at = m.Position("/spec/plugin")
		}
		pl.errs.Add(at, msg)
		return
	}
	if pl.co != nil {
		r := pl.co.release
		if r.err != nil {
			pl.errs.Add(m.Position("/spec/plugin"), fmt.Sprintf("the program of the plugin of %s comes from the release of its tag: %v", pl.p.Source, r.err))
			return
		}
		pl.p.Program, pl.p.Binaries = r.program, r.binaries
		for _, b := range r.binaries {
			pl.p.hashes[releasePath+b.Name] = strings.TrimPrefix(b.Digest, "sha256:")
		}
		return
	}
	pl.p.Program = filepath.Join(pl.p.Dir, filepath.FromSlash(plugin.Entry))
	info, err := pl.hash(plugin.Entry)
	switch {
	case err != nil:
		pl.errs.Add(at, fmt.Sprintf("entry %s cannot be used: %s; up1x does not build a local Package, so build its program first", plugin.Entry, rootfile.Cause(err)))
	case info.Mode().Perm()&0o111 == 0:
		pl.errs.Add(at, fmt.Sprintf("entry %s is not executable", plugin.Entry))
	}
}
