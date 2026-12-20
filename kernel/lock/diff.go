package lock

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/up1x/up1x/kernel/packages"
)

// ChangeKind says how a Package or a Definition differs between two locks.
type ChangeKind int

// Kinds of changes.
const (
	// Added is a Package or Definition that only the new lock has.
	Added ChangeKind = iota + 1
	// Removed is a Package or Definition that only the old lock has.
	Removed
	// Changed is a field with another value in the new lock.
	Changed
)

// Change is one difference between two locks.
type Change struct {
	Kind ChangeKind
	// Package is the name of the Package the change is about, or empty
	// for a change of the Policies of the workspace or of an Interface that
	// the kernel brings.
	Package string
	// Interface is the name of the Definition of the Interface that the
	// kernel brings that the change is about.
	Interface string
	// Definition is the name of the Definition the change is about, or
	// empty for a change of the Package itself.
	Definition string
	// Proposal is the name of the policy proposal the change is about.
	Proposal string
	// Archive is the name of the archive of the release of the Package the
	// change is about.
	Archive string
	// Field is the field that changed, such as version or schema, and Old
	// and New are its values. They are set for a change of kind Changed
	// only.
	Field    string
	Old, New string
}

// String describes the change in one line.
func (c Change) String() string {
	what := "Package " + c.Package
	switch {
	case c.Interface != "":
		what = "Interface " + c.Interface + " of the kernel"
	case c.Package == "":
		what = "the Policies of the workspace"
	case c.Definition != "":
		what = "Definition " + c.Definition + " of Package " + c.Package
	case c.Proposal != "":
		what = "policy proposal " + c.Proposal + " of Package " + c.Package
	case c.Archive != "":
		what = "archive " + c.Archive + " of Package " + c.Package
	}
	switch c.Kind {
	case Added:
		return what + " is added"
	case Removed:
		return what + " is removed"
	case Changed:
	}
	return fmt.Sprintf("%s: %s changes from %s to %s", what, c.Field, quoted(c.Old), quoted(c.New))
}

func quoted(s string) string {
	if s == "" {
		return "nothing"
	}
	return strconv.Quote(s)
}

// Diff returns the changes from the lock from to the lock to: first the
// change of the Policies of the workspace, then the changes of the
// Interfaces of the kernel sorted by name, then the changes sorted by
// Package, then by archive, Definition and proposal after the changes of
// the Package itself. The archives of another version are not compared: each
// has another name. The order of the Packages in either lock does not matter.
func Diff(from, to *Lock) []Change {
	var out []Change
	if from.Policies != to.Policies {
		out = append(out, Change{Kind: Changed, Field: "policies", Old: from.Policies, New: to.Policies})
	}
	oldIfaces := byName(from.Interfaces, func(d Definition) string { return d.Name })
	newIfaces := byName(to.Interfaces, func(d Definition) string { return d.Name })
	for _, name := range union(oldIfaces, newIfaces) {
		a, inOld := oldIfaces[name]
		b, inNew := newIfaces[name]
		switch {
		case !inOld:
			out = append(out, Change{Kind: Added, Interface: name})
		case !inNew:
			out = append(out, Change{Kind: Removed, Interface: name})
		case a.Schema != b.Schema:
			out = append(out, Change{Kind: Changed, Interface: name, Field: "schema", Old: a.Schema, New: b.Schema})
		}
	}
	before := byName(from.Packages, func(p Package) string { return p.Name })
	after := byName(to.Packages, func(p Package) string { return p.Name })
	for _, name := range union(before, after) {
		o, inOld := before[name]
		n, inNew := after[name]
		switch {
		case !inOld:
			out = append(out, Change{Kind: Added, Package: name})
		case !inNew:
			out = append(out, Change{Kind: Removed, Package: name})
		default:
			out = append(out, packageChanges(o, n)...)
		}
	}
	return out
}

// packageChanges returns the changes from o to n, two locks of one
// Package.
func packageChanges(o, n Package) []Change {
	var out []Change
	field := func(name, a, b string) {
		if a != b {
			out = append(out, Change{Kind: Changed, Package: o.Name, Field: name, Old: a, New: b})
		}
	}
	field("source", o.Source, n.Source)
	field("version", o.Version, n.Version)
	field("commit", o.Commit, n.Commit)
	field("digest", o.Digest, n.Digest)
	field("officialSource", strconv.FormatBool(o.OfficialSource), strconv.FormatBool(n.OfficialSource))
	if o.Version == n.Version {
		out = append(out, archiveChanges(o, n)...)
	}
	before := byName(o.Definitions, func(d Definition) string { return d.Name })
	after := byName(n.Definitions, func(d Definition) string { return d.Name })
	for _, name := range union(before, after) {
		a, inOld := before[name]
		b, inNew := after[name]
		switch {
		case !inOld:
			out = append(out, Change{Kind: Added, Package: o.Name, Definition: name})
		case !inNew:
			out = append(out, Change{Kind: Removed, Package: o.Name, Definition: name})
		case a.Schema != b.Schema:
			out = append(out, Change{Kind: Changed, Package: o.Name, Definition: name, Field: "schema", Old: a.Schema, New: b.Schema})
		}
	}
	oldProps := byName(o.Proposals, func(p Proposal) string { return p.Name })
	newProps := byName(n.Proposals, func(p Proposal) string { return p.Name })
	for _, name := range union(oldProps, newProps) {
		a, inOld := oldProps[name]
		b, inNew := newProps[name]
		switch {
		case !inOld:
			out = append(out, Change{Kind: Added, Package: o.Name, Proposal: name})
		case !inNew:
			out = append(out, Change{Kind: Removed, Package: o.Name, Proposal: name})
		case a.Digest != b.Digest:
			out = append(out, Change{Kind: Changed, Package: o.Name, Proposal: name, Field: "digest", Old: a.Digest, New: b.Digest})
		}
	}
	return out
}

// archiveChanges returns the changes of the archives of the release of a
// version of a Package from o to n.
func archiveChanges(o, n Package) []Change {
	var out []Change
	before := byName(o.Binaries, func(b packages.Binary) string { return b.Name })
	after := byName(n.Binaries, func(b packages.Binary) string { return b.Name })
	for _, name := range union(before, after) {
		a, inOld := before[name]
		b, inNew := after[name]
		switch {
		case !inOld:
			out = append(out, Change{Kind: Added, Package: o.Name, Archive: name})
		case !inNew:
			out = append(out, Change{Kind: Removed, Package: o.Name, Archive: name})
		case a.Digest != b.Digest:
			out = append(out, Change{Kind: Changed, Package: o.Name, Archive: name, Field: "digest", Old: a.Digest, New: b.Digest})
		}
	}
	return out
}

// byName maps the items to their names.
func byName[T any](items []T, name func(T) string) map[string]T {
	m := make(map[string]T, len(items))
	for _, it := range items {
		m[name(it)] = it
	}
	return m
}

// union returns the keys of a and b, sorted.
func union[T any](a, b map[string]T) []string {
	keys := slices.Collect(maps.Keys(a))
	for k := range b {
		if _, ok := a[k]; !ok {
			keys = append(keys, k)
		}
	}
	slices.SortFunc(keys, cmp.Compare[string])
	return keys
}
