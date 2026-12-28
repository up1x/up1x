package packages

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"

	"github.com/bmatcuk/doublestar/v4"

	"github.com/up1x/up1x/kernel/internal/rootfile"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/manifest"
	"github.com/up1x/up1x/kernel/yamlval"
)

// pattern is a valid pattern of the Package and where it is written.
type pattern struct {
	glob string
	// base is the folder the pattern cannot match outside of.
	base string
	// ptr is the pointer of the pattern within the Package manifest.
	ptr string
}

// content reads the files that the patterns of the Package match.
func (pl *pkgLoader) content(ctx context.Context) {
	spec := &pl.p.Spec
	defs := pl.patterns("definitions", spec.Definitions)
	pols := pl.patterns("policies", spec.Policies)
	assets := pl.patterns("assets", spec.Assets)
	// objs holds the pattern of each objects item, or nil for an invalid
	// one.
	objs := make([]*pattern, len(spec.Objects))
	all := slices.Concat(defs, pols, assets)
	for i, o := range spec.Objects {
		if pt, ok := pl.pattern(o.Path, fmt.Sprintf("/spec/objects/%d/path", i)); ok {
			objs[i] = &pt
			all = append(all, pt)
		}
	}
	entries := pl.walk(ctx, all)
	if plugin := spec.Plugin; plugin != nil && slices.Contains(entries, plugin.Entry) {
		pl.p.entryMatched = slices.ContainsFunc(all, func(pt pattern) bool {
			ok, _ := doublestar.Match(pt.glob, plugin.Entry)
			return ok
		})
	}
	pl.definitions(pl.more, "after the Package, "+pl.name)
	for _, f := range pl.match(entries, defs) {
		if f == pl.name {
			continue
		}
		if docs, ok := pl.parse(f); ok {
			pl.definitions(docs, "a file of definitions")
		}
	}
	for _, f := range pl.match(entries, pols) {
		pl.policies(f)
	}
	owner := map[string]int{}
	for i, o := range spec.Objects {
		if objs[i] == nil {
			continue
		}
		for _, f := range pl.match(entries, []pattern{*objs[i]}) {
			if j, dup := owner[f]; dup {
				pl.errs.Add(pl.p.Manifest.Position(objs[i].ptr), fmt.Sprintf("%s is matched by the path of objects item %d too; a file of built-in objects belongs to one item", f, j))
				continue
			}
			owner[f] = i
			pl.objects(f, o.Profiles)
		}
	}
	for _, f := range pl.match(entries, assets) {
		if _, done := pl.p.hashes[f]; done {
			continue
		}
		if _, err := pl.hash(f); err != nil {
			pl.errs.Add(yamlval.Position{File: pl.file(f)}, "cannot read the file: "+rootfile.Cause(err))
		}
	}
}

// patterns returns the valid patterns of field, a list of patterns in the
// spec of the Package, and adds a problem for each invalid one.
func (pl *pkgLoader) patterns(field string, globs []string) []pattern {
	var out []pattern
	for i, g := range globs {
		if pt, ok := pl.pattern(g, fmt.Sprintf("/spec/%s/%d", field, i)); ok {
			out = append(out, pt)
		}
	}
	return out
}

// pattern returns the pattern glob, written at ptr within the Package
// manifest, and whether it is valid. It adds a problem when it is not.
func (pl *pkgLoader) pattern(glob, ptr string) (pattern, bool) {
	if msg := patternProblem(glob); msg != "" {
		pl.errs.Add(pl.p.Manifest.Position(ptr), msg)
		return pattern{}, false
	}
	base, _ := doublestar.SplitPattern(glob)
	return pattern{glob: glob, base: base, ptr: ptr}, true
}

// patternProblem returns why glob cannot be a pattern of files in the
// Package folder, or "".
func patternProblem(glob string) string {
	switch {
	case glob == "":
		return "a pattern cannot be empty"
	case strings.HasPrefix(glob, "/"):
		return fmt.Sprintf("pattern %q must be relative to the Package folder", glob)
	case !doublestar.ValidatePattern(glob):
		return fmt.Sprintf("pattern %q is not a valid glob", glob)
	}
	for part := range strings.SplitSeq(glob, "/") {
		switch part {
		case "..":
			return fmt.Sprintf("pattern %q must stay inside the Package folder; .. is not allowed", glob)
		case ".", "":
			return fmt.Sprintf("pattern %q must be a clean path, without ./ or //", glob)
		}
	}
	return ""
}

// walk returns the entries of the Package folder that are files or lead to
// one, in path order. It enters only the folders in which some pattern can
// match a file, and never a symbolic link to a folder.
func (pl *pkgLoader) walk(ctx context.Context, patterns []pattern) []string {
	if len(patterns) == 0 {
		return nil
	}
	var entries []string
	err := fs.WalkDir(pl.files, ".", func(p string, d fs.DirEntry, err error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err != nil {
			if p == "." {
				return err
			}
			pl.errs.Add(yamlval.Position{File: pl.file(p)}, "cannot read the folder: "+rootfile.Cause(err))
			return nil
		}
		if d.IsDir() {
			if p != "." && !enter(p, patterns) {
				return fs.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			if info, err := fs.Stat(pl.files, p); err == nil && info.IsDir() {
				return nil
			}
		}
		entries = append(entries, p)
		return nil
	})
	if err != nil && ctx.Err() == nil {
		pl.errs.Add(pl.pos, fmt.Sprintf("cannot read %s: %s", pl.p.Source, rootfile.Cause(err)))
	}
	return entries
}

// enter reports whether some pattern can match a file in the folder dir.
func enter(dir string, patterns []pattern) bool {
	return slices.ContainsFunc(patterns, func(pt pattern) bool {
		return pt.base == "." || dir == pt.base ||
			strings.HasPrefix(dir, pt.base+"/") || strings.HasPrefix(pt.base, dir+"/")
	})
}

// match returns the entries that patterns match, each once, in path order.
// It adds a problem for each pattern that matches no file.
func (pl *pkgLoader) match(entries []string, patterns []pattern) []string {
	matched := map[string]bool{}
	for _, pt := range patterns {
		n := 0
		for _, e := range entries {
			if ok, _ := doublestar.Match(pt.glob, e); ok {
				matched[e] = true
				n++
			}
		}
		for _, s := range pl.skipped {
			if ok, _ := doublestar.Match(pt.glob, s); ok {
				pl.errs.Add(pl.p.Manifest.Position(pt.ptr), fmt.Sprintf("pattern %q matches %q, which cannot be used: %s", pt.glob, s, notPortable))
				n++
			}
		}
		if n == 0 {
			pl.errs.Add(pl.p.Manifest.Position(pt.ptr), fmt.Sprintf("pattern %q matches no file of the Package", pt.glob))
		}
	}
	return slices.Sorted(maps.Keys(matched))
}

// manifests reads the file f of the Package and returns the manifests in
// it. Every document of the file must be a manifest; what holds the file
// names the files of its kind, for problems.
func (pl *pkgLoader) manifests(f, what string) []manifest.Manifest {
	docs, ok := pl.parse(f)
	if !ok {
		return nil
	}
	return pl.decode(docs, what)
}

// decode returns the manifests in docs, as manifests does.
func (pl *pkgLoader) decode(docs []yamlval.Document, what string) []manifest.Manifest {
	var out []manifest.Manifest
	for i := range docs {
		d := &docs[i]
		if !manifest.Is(d.Value) {
			msg := what + " holds manifests only; this document has no apiVersion and kind"
			if _, ok := d.Value["package"]; ok {
				msg = what + " holds no other Package; each Package is in a folder of its own"
			}
			pl.errs.Add(d.Position(""), msg)
			continue
		}
		m, errs := manifest.Decode(d)
		if len(errs) > 0 {
			pl.errs = append(pl.errs, errs...)
			continue
		}
		out = append(out, m)
	}
	return out
}

// definitions reads the Definitions in docs, which what names for problems.
func (pl *pkgLoader) definitions(docs []yamlval.Document, what string) {
	for _, m := range pl.decode(docs, what) {
		if kind := m.Object.Kind; kind != kinds.Definition {
			place := "goes in a file that the path of an item of objects matches"
			switch kind {
			case kinds.Policy:
				place = "goes in a file that policies matches"
			case kinds.Package:
				place = "is in a folder of its own"
			}
			pl.errs.Add(m.Position("/kind"), fmt.Sprintf("%s holds Definitions only; this manifest is of kind %s, which %s", what, kind, place))
			continue
		}
		if pl.valid(&m) && pl.declare(&m) {
			pl.p.Definitions = append(pl.p.Definitions, m)
		}
	}
}

// policies reads the policy proposals in the file f. A Package proposes
// only policies that deny or require something.
func (pl *pkgLoader) policies(f string) {
	for _, m := range pl.manifests(f, "a file of policies") {
		if m.Object.Kind != kinds.Policy {
			pl.errs.Add(m.Position("/kind"), "a file of policies holds Policies only; this manifest is of kind "+m.Object.Kind)
			continue
		}
		if !pl.valid(&m) {
			continue
		}
		if m.Object.Spec["decision"] == string(kinds.DecisionAllow) {
			pl.errs.Add(m.Position("/spec/decision"), "a Package proposes only policies that deny or require; allow is decided in the root files of a workspace")
			continue
		}
		if pl.declare(&m) {
			pl.p.Policies = append(pl.p.Policies, m)
		}
	}
}

// objects reads the built-in objects in the file f, created under
// profiles. Their kinds and specs are checked once the kinds are installed.
func (pl *pkgLoader) objects(f string, profiles []kinds.Profile) {
	for _, m := range pl.manifests(f, "a file of built-in objects") {
		if errs := m.CheckIdentity(); len(errs) > 0 {
			pl.errs = append(pl.errs, errs...)
			continue
		}
		if pl.declare(&m) {
			pl.p.BuiltIns = append(pl.p.BuiltIns, BuiltIn{Manifest: m, Profiles: profiles})
		}
	}
}

// valid validates m, a manifest of a kernel kind, and reports whether it is
// valid.
func (pl *pkgLoader) valid(m *manifest.Manifest) bool {
	errs := m.Validate()
	pl.errs = append(pl.errs, errs...)
	return len(errs) == 0
}

// declare records the identity of m and reports whether the Package
// declares it for the first time.
func (pl *pkgLoader) declare(m *manifest.Manifest) bool {
	key := m.Object.Key()
	pos := m.Position("/metadata/name")
	if first, dup := pl.seen[key]; dup {
		pl.errs.Add(pos, fmt.Sprintf("%s %s is declared twice in the Package; it is first declared at %s", key.Kind, key.Name, first))
		return false
	}
	pl.seen[key] = pos
	return true
}

// contentDigest returns the digest of the content of a Package: that of the
// canonical JSON of its files, each with its path and the SHA-256 of its
// bytes, which hashes holds, in path order.
func contentDigest(hashes map[string]string) (string, error) {
	paths := slices.Sorted(maps.Keys(hashes))
	list := make([]any, 0, len(paths))
	for _, p := range paths {
		list = append(list, map[string]any{"path": p, "sha256": hashes[p]})
	}
	return jcs.Digest(list)
}
