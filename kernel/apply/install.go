package apply

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/lock"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/packages"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/tools"
	"github.com/up1x/up1x/kernel/value"
)

// install writes the Packages of l, their Definitions and their Plugins to
// the store, and removes those that l no longer has. A Definition is not
// removed while objects of its kind exist. before is what the store holds.
func install(ctx context.Context, tx *store.Tx, l *loaded, before map[object.Key]store.Record, by *store.Author, now time.Time) error {
	if err := uninstall(ctx, tx, l, before); err != nil {
		return err
	}
	for _, p := range l.pkgs {
		pkg, err := put(ctx, tx, packageObject(p), by)
		if err != nil {
			return err
		}
		for _, k := range l.cat.Kinds() {
			if k.Package != p {
				continue
			}
			if _, err := put(ctx, tx, definitionObject(k, pkg.Object), by); err != nil {
				return err
			}
		}
		if pl := p.Spec.Plugin; pl != nil {
			spec := kinds.PluginSpec{Package: p.Name(), Version: p.Version.String(), Entry: pl.Entry, Permissions: pl.Permissions}
			if _, err := plugin.Put(ctx, tx, pkg.Object, spec, by, now); err != nil {
				return err
			}
		}
	}
	return nil
}

// uninstall removes the Packages, Definitions and Plugins that the store
// holds, as before says, and that l no longer has.
func uninstall(ctx context.Context, tx *store.Tx, l *loaded, before map[object.Key]store.Record) error {
	keep := map[object.Key]bool{}
	for _, k := range l.cat.Kinds() {
		if k.Package != nil {
			keep[definitionKey(k.Definition.Object.Metadata.Name)] = true
		}
	}
	for _, p := range l.pkgs {
		keep[packageKey(p.Name())] = true
		if p.Spec.Plugin != nil {
			keep[plugin.Key(p.Name())] = true
		}
	}
	var gone, defs []store.Record
	for _, key := range slices.SortedFunc(maps.Keys(before), compareKeys) {
		rec := before[key]
		if keep[key] || rec.Object.APIVersion != kinds.APIVersion {
			continue
		}
		switch rec.Object.Kind {
		case kinds.Definition:
			defs = append(defs, rec)
			gone = append(gone, rec)
		case kinds.Package, kinds.Plugin:
			gone = append(gone, rec)
		}
	}
	if err := checkUnused(defs, before); err != nil {
		return err
	}
	for _, rec := range gone {
		if err := tx.Delete(ctx, rec.Object.Key(), rec.Object.Metadata.ResourceVersion); err != nil {
			return fmt.Errorf("remove %s: %w", describe(rec.Object), err)
		}
	}
	return nil
}

// checkUnused refuses to remove the Definitions defs while objects of their
// kinds exist among before. It names those of every kind of one Package, as
// they may refer to each other, but not the children of a Composition that is
// among them, which go with it.
func checkUnused(defs []store.Record, before map[object.Key]store.Record) error {
	type kind struct{ group, name string }
	kindOf := func(key object.Key) kind {
		group, _, _ := strings.Cut(key.APIVersion, "/")
		return kind{group, key.Kind}
	}
	pkgs := map[kind]string{}
	for _, rec := range defs {
		var spec kinds.DefinitionSpec
		if err := value.UnmarshalValue(rec.Object.Spec, &spec); err != nil {
			return fmt.Errorf("read %s: %w", describe(rec.Object), err)
		}
		pkg := ""
		for _, o := range rec.Object.Metadata.OwnerReferences {
			if o.Kind == kinds.Package {
				pkg = o.Name
			}
		}
		pkgs[kind{spec.Group, spec.Names.Kind}] = pkg
	}
	d := InUseDetails{}
	var used []string
	for _, key := range slices.SortedFunc(maps.Keys(before), compareKeys) {
		k := kindOf(key)
		pkg, ok := pkgs[k]
		if !ok || (len(used) > 0 && pkg != d.Package) {
			continue
		}
		if rec := before[key]; render.IsChild(rec) {
			parent, uid := render.ParentKey(rec)
			p, there := before[parent]
			if _, goes := pkgs[kindOf(parent)]; goes && there && p.Object.Metadata.UID == uid {
				continue
			}
		}
		d.Package = pkg
		d.Objects = append(d.Objects, refOf(before[key].Object))
		if name := k.group + "/" + k.name; !slices.Contains(used, name) {
			used = append(used, name)
		}
	}
	if len(used) == 0 {
		return nil
	}
	e := errorf(jsonrpc.CodeConflict, ReasonPackageInUse, "the kinds %s of Package %s cannot be removed while %d objects of them exist; delete them first", strings.Join(used, ", "), d.Package, len(d.Objects))
	e.Details = d
	return e
}

func packageKey(name string) object.Key {
	return object.Key{APIVersion: kinds.APIVersion, Kind: kinds.Package, Namespace: object.DefaultNamespace, Name: name}
}

func definitionKey(name string) object.Key {
	return object.Key{APIVersion: kinds.APIVersion, Kind: kinds.Definition, Namespace: object.DefaultNamespace, Name: name}
}

// packageObject returns the Package object of p: its manifest, with where
// it comes from and the digest of its content in its status.
func packageObject(p *packages.Package) object.Object {
	m := p.Manifest.Object
	return object.Object{
		APIVersion: kinds.APIVersion, Kind: kinds.Package,
		Metadata: object.Meta{Name: p.Name(), Labels: m.Metadata.Labels, Annotations: m.Metadata.Annotations},
		Spec:     m.Spec,
		Status:   map[string]any{"source": p.Source.Item, "digest": p.Digest},
	}
}

// definitionObject returns the Definition object of the kind k, owned by
// the Package object pkg.
func definitionObject(k *catalog.Kind, pkg object.Object) object.Object {
	m := k.Definition.Object
	return object.Object{
		APIVersion: kinds.APIVersion, Kind: kinds.Definition,
		Metadata: object.Meta{
			Name: m.Metadata.Name, Labels: m.Metadata.Labels, Annotations: m.Metadata.Annotations,
			OwnerReferences: []object.OwnerReference{{APIVersion: pkg.APIVersion, Kind: pkg.Kind, Name: pkg.Metadata.Name, UID: pkg.Metadata.UID}},
		},
		Spec:   m.Spec,
		Status: map[string]any{"origin": string(kinds.OriginPackage)},
	}
}

// put creates obj, an object that only the kernel writes, or replaces the
// spec, status, labels, annotations and owner references of the stored one.
func put(ctx context.Context, tx *store.Tx, obj object.Object, by *store.Author) (store.Record, error) {
	effective := map[string]any{}
	if obj.Spec != nil {
		effective = value.Clone(obj.Spec).(map[string]any)
	}
	cur, err := tx.Get(ctx, obj.Key())
	switch {
	case errors.Is(err, store.ErrNotFound):
		rec, err := tx.Create(ctx, store.Record{Object: obj, Effective: effective}, by)
		if err != nil {
			return store.Record{}, fmt.Errorf("install %s: %w", describe(obj), err)
		}
		return rec, nil
	case err != nil:
		return store.Record{}, err
	}
	cur.Object.Spec, cur.Object.Status, cur.Effective = obj.Spec, obj.Status, effective
	cur.Object.Metadata.Labels, cur.Object.Metadata.Annotations = obj.Metadata.Labels, obj.Metadata.Annotations
	cur.Object.Metadata.OwnerReferences = obj.Metadata.OwnerReferences
	rec, err := tx.Update(ctx, cur, by)
	if err != nil {
		return store.Record{}, fmt.Errorf("install %s: %w", describe(obj), err)
	}
	return rec, nil
}

// InstallTable is what installing the Packages of a workspace from outside brings, as
// the user confirms it: spec/install.schema.json describes it.
type InstallTable struct {
	Packages []InstallPackage `json:"packages"`
	// Digest is the digest of Packages, which a confirmation names.
	Digest string `json:"digest"`
}

// Changes of a Package in an install table.
const (
	InstallAdded     = "added"
	InstallChanged   = "changed"
	InstallUnchanged = "unchanged"
	InstallRemoved   = "removed"
)

// InstallPackage is a Package in an install table.
type InstallPackage struct {
	Name    string `json:"name"`
	Source  string `json:"source"`
	Version string `json:"version"`
	// Commit is the git commit of the Package.
	Commit string `json:"commit"`
	Digest string `json:"digest"`
	// Change is how the Package differs from the lock file.
	Change      string       `json:"change"`
	Permissions []string     `json:"permissions,omitzero"`
	Tools       []kinds.Tool `json:"tools,omitzero"`
	// ToolProblems are the tools that are not on PATH, which only warn
	// here and which the digest leaves out: a program installed after the
	// table was shown changes nothing to confirm.
	ToolProblems []string `json:"toolProblems,omitzero"`
	// Kinds are the kinds the Package brings, sorted.
	Kinds []InstallKind `json:"kinds,omitzero"`
	// Objects are the built-in objects that the Package creates under the
	// security profile of the Project.
	Objects []InstallObject `json:"objects,omitzero"`
	// Proposals are the policy proposals of the Package that the root files
	// refer to, sorted by name.
	Proposals []InstallProposal `json:"proposals,omitzero"`
	// Was is what the store has installed of a Package that changes, to show
	// what becomes heavier.
	Was *InstallWas `json:"was,omitzero"`
}

// InstallWas is what the store has installed of a Package in an install
// table.
type InstallWas struct {
	Version     string        `json:"version"`
	Permissions []string      `json:"permissions,omitzero"`
	Kinds       []InstallKind `json:"kinds,omitzero"`
}

// InstallProposal is a policy proposal in an install table.
type InstallProposal struct {
	Name string `json:"name"`
	// Change is how the proposal differs from the lock file: added, changed
	// or unchanged.
	Change string         `json:"change"`
	Spec   map[string]any `json:"spec"`
}

// InstallKind is a kind in an install table.
type InstallKind struct {
	// Kind is the kind as group/Kind.
	Kind    string          `json:"kind"`
	Actions []InstallAction `json:"actions,omitzero"`
}

// InstallAction is an action of a kind in an install table.
type InstallAction struct {
	Name string `json:"name"`
	// Traits are the heaviest traits the action may have for an object of
	// the kind: every traitsWhen and the traits of the root files applied.
	Traits  kinds.Traits `json:"traits"`
	Agentic bool         `json:"agentic,omitzero"`
}

// InstallObject is a built-in object in an install table.
type InstallObject struct {
	// Kind is the kind as group/Kind.
	Kind string `json:"kind"`
	Name string `json:"name"`
	// Converge marks an object whose kind converges, which the apply
	// converges once the install is confirmed.
	Converge bool `json:"converge,omitzero"`
}

// table returns the install table of l, with how each Package differs
// from the lock file as changes say, and from what st has installed.
func (l *loaded) table(ctx context.Context, st *store.Store, changes []lock.Change, check *tools.Checker) (*InstallTable, error) {
	change := packageChanges(changes)
	var was map[string]*InstallWas
	if slices.Contains(slices.Collect(maps.Values(change)), InstallChanged) {
		var err error
		if was, err = l.installedRows(ctx, st); err != nil {
			return nil, err
		}
	}
	t := &InstallTable{Packages: []InstallPackage{}}
	outside := slices.DeleteFunc(slices.Clone(l.pkgs), func(p *packages.Package) bool { return !p.Source.Outside() })
	for _, p := range outside {
		row, err := l.row(p, cmp.Or(change[p.Name()], InstallUnchanged))
		if err != nil {
			return nil, err
		}
		row.Proposals = l.proposals(p, row.Change, changes)
		if row.Change == InstallChanged {
			row.Was = was[row.Name]
		}
		t.Packages = append(t.Packages, row)
	}
	for _, p := range l.cur.Packages {
		if change[p.Name] == InstallRemoved {
			t.Packages = append(t.Packages, InstallPackage{Name: p.Name, Source: p.Source, Version: p.Version, Commit: p.Commit, Digest: p.Digest, Change: InstallRemoved})
		}
	}
	data, err := json.Marshal(t.Packages)
	if err != nil {
		return nil, fmt.Errorf("encode the install table: %w", err)
	}
	v, err := value.Decode(data)
	if err != nil {
		return nil, fmt.Errorf("encode the install table: %w", err)
	}
	if t.Digest, err = jcs.Digest(v); err != nil {
		return nil, fmt.Errorf("digest the install table: %w", err)
	}
	for i, p := range outside {
		// Nothing that a Package names runs before its install is confirmed.
		for _, e := range check.Missing(p.Spec.Tools) {
			t.Packages[i].ToolProblems = append(t.Packages[i].ToolProblems, e.Msg)
		}
	}
	return t, nil
}

// proposals returns the policy proposals of p, which differs from the lock
// file by change, that the root files refer to.
func (l *loaded) proposals(p *packages.Package, change string, changes []lock.Change) []InstallProposal {
	var out []InstallProposal
	for _, m := range p.Policies {
		name := m.Object.Metadata.Name
		if _, ok := l.set.Proposals[p.Name()+"/"+name]; !ok {
			continue
		}
		ip := InstallProposal{Name: name, Change: InstallUnchanged, Spec: m.Object.Spec}
		if change == InstallAdded {
			ip.Change = InstallAdded
		}
		for _, c := range changes {
			if c.Package != p.Name() || c.Proposal != name {
				continue
			}
			ip.Change = InstallChanged
			if c.Kind == lock.Added {
				ip.Change = InstallAdded
			}
		}
		out = append(out, ip)
	}
	slices.SortFunc(out, func(a, b InstallProposal) int { return cmp.Compare(a.Name, b.Name) })
	return out
}

// installedRows returns what st has installed of each Package, by name.
func (l *loaded) installedRows(ctx context.Context, st *store.Store) (map[string]*InstallWas, error) {
	var recs map[object.Key]store.Record
	if err := st.Tx(ctx, func(tx *store.Tx) (err error) {
		recs, err = listAll(ctx, tx)
		return err
	}); err != nil {
		return nil, err
	}
	out := map[string]*InstallWas{}
	for key := range recs {
		if key.APIVersion != kinds.APIVersion || key.Kind != kinds.Package {
			continue
		}
		var spec kinds.PackageSpec
		if err := value.UnmarshalValue(recs[key].Object.Spec, &spec); err != nil {
			return nil, fmt.Errorf("read %s: %w", describe(recs[key].Object), err)
		}
		w := &InstallWas{Version: spec.Version}
		if spec.Plugin != nil {
			w.Permissions = spec.Plugin.Permissions
		}
		out[key.Name] = w
	}
	defs := installedKinds{l: l, specs: map[string]*kinds.DefinitionSpec{}, known: map[string]InstallAction{}}
	keys := slices.SortedFunc(maps.Keys(recs), compareKeys)
	keys = slices.DeleteFunc(keys, func(k object.Key) bool { return k.APIVersion != kinds.APIVersion || k.Kind != kinds.Definition })
	specs := make([]kinds.DefinitionSpec, len(keys))
	for i, key := range keys {
		if err := value.UnmarshalValue(recs[key].Object.Spec, &specs[i]); err != nil {
			return nil, fmt.Errorf("read %s: %w", describe(recs[key].Object), err)
		}
		defs.specs[specs[i].Group+"/"+specs[i].Names.Kind] = &specs[i]
	}
	for i, key := range keys {
		for _, o := range recs[key].Object.Metadata.OwnerReferences {
			if w := out[o.Name]; w != nil && o.Kind == kinds.Package && !specs[i].Abstract {
				w.Kinds = append(w.Kinds, defs.row(&specs[i]))
			}
		}
	}
	return out, nil
}

// installedKinds lists the kinds of stored Definitions as the install table
// does, with the traits of the root files as they are now, so that each differs
// from the row of the new one only by what the Package changes.
type installedKinds struct {
	l *loaded
	// specs are the Definitions by the name of their kind, <group>/<Kind>, and
	// known the actions found so far, by that name and their own.
	specs map[string]*kinds.DefinitionSpec
	known map[string]InstallAction
}

func (d *installedKinds) row(spec *kinds.DefinitionSpec) InstallKind {
	ik := InstallKind{Kind: spec.Group + "/" + spec.Names.Kind}
	for _, a := range spec.Actions {
		ik.Actions = append(ik.Actions, d.action(ik.Kind, a.Name))
	}
	return ik
}

// action returns the action named name of kind, with its heaviest traits, as
// catalog.Kind.HeaviestTraits finds them for a kind that is installed.
func (d *installedKinds) action(kind, name string) InstallAction {
	id := kind + " " + name
	if ia, ok := d.known[id]; ok {
		return ia
	}
	unknown := InstallAction{Name: name, Traits: kinds.Worst()}
	spec := d.specs[kind]
	if spec == nil {
		return unknown
	}
	i := slices.IndexFunc(spec.Actions, func(a kinds.Action) bool { return a.Name == name })
	if i < 0 {
		return unknown
	}
	a := &spec.Actions[i]
	// What leads back to the action is not known either.
	d.known[id] = unknown
	var overrides []kinds.OverrideSet
	for _, o := range d.l.spec.Traits {
		if k, err := d.l.cat.Kind(o.Kind); err == nil && k.Name() == kind && o.Action == name {
			overrides = append(overrides, o.Set)
		}
	}
	heavier := func(t kinds.Traits) kinds.Traits {
		for _, w := range a.TraitsWhen {
			t = t.Heavier(w.Set)
		}
		for _, o := range overrides {
			t = t.Heavier(o.Traits)
		}
		return t
	}
	ia := InstallAction{Name: name, Traits: heavier(a.Traits.Complete()), Agentic: a.Agentic}
	switch {
	case a.Orchestrates:
		ia.Traits = heavier(kinds.Worst())
	case spec.Owner.Compose:
		var ts []kinds.Traits
		for _, s := range kinds.PlaceSteps(a.Steps, a.Finally) {
			t, err := s.ParseTarget()
			if err != nil {
				return unknown
			}
			ts = append(ts, d.action(d.target(spec, t), s.Action).Traits.Filled(ia.Traits))
		}
		steps := kinds.Worst(ts...)
		if a.Traits != nil {
			steps = steps.Heavier(*a.Traits)
		}
		ia.Traits = heavier(steps)
	}
	for _, o := range overrides {
		ia.Agentic = ia.Agentic || o.Agentic != nil && *o.Agentic
	}
	d.known[id] = ia
	return ia
}

// target returns the name of the kind that t, the target of a step of a kind with spec,
// is of, or "" for that of a slot, which may lead to anything.
func (d *installedKinds) target(spec *kinds.DefinitionSpec, t kinds.StepTarget) string {
	switch {
	case t.Child != "":
		for _, ch := range spec.Compose {
			if ch.ID == t.Child {
				group, _, _ := strings.Cut(ch.Template.APIVersion, "/")
				return group + "/" + ch.Template.Kind
			}
		}
	case t.Field != "":
		props, _ := spec.Versions[0].Schema.Spec["properties"].(map[string]any)
		field, _ := props[t.Field].(map[string]any)
		ref, _ := field[catalog.KeywordRef].(map[string]any)
		kind, _ := ref["kind"].(string)
		return kind
	case t.Kind != "":
		singular, group, qualified := strings.Cut(t.Kind, ".")
		for name, s := range d.specs {
			if !s.Abstract && s.Names.AsSingular() == singular && (!qualified || s.Group == group) {
				return name
			}
		}
	}
	return ""
}

// packageChanges returns how each Package that changes says differs from
// the lock file, by name.
func packageChanges(changes []lock.Change) map[string]string {
	out := map[string]string{}
	for _, c := range changes {
		whole := c.Definition == "" && c.Proposal == "" && c.Archive == ""
		switch {
		case whole && c.Kind == lock.Added:
			out[c.Package] = InstallAdded
		case whole && c.Kind == lock.Removed:
			out[c.Package] = InstallRemoved
		case out[c.Package] == "":
			out[c.Package] = InstallChanged
		}
	}
	return out
}

// row returns the row of the install table for the Package p.
func (l *loaded) row(p *packages.Package, change string) (InstallPackage, error) {
	ip := InstallPackage{
		Name: p.Name(), Source: p.Source.Item, Version: p.Version.String(), Commit: p.Commit, Digest: p.Digest,
		Change: change, Tools: p.Spec.Tools,
	}
	if p.Spec.Plugin != nil {
		ip.Permissions = p.Spec.Plugin.Permissions
	}
	for _, k := range l.cat.Kinds() {
		if k.Package == p && !k.Abstract() {
			ip.Kinds = append(ip.Kinds, kindRow(k))
		}
	}
	for _, m := range p.Objects(l.spec.ProfileOrDefault()) {
		k, err := l.cat.ForObject(m.Object.APIVersion, m.Object.Kind)
		if err != nil {
			return InstallPackage{}, err
		}
		ip.Objects = append(ip.Objects, InstallObject{Kind: k.Name(), Name: m.Object.Metadata.Name, Converge: k.Lifecycle().Converge != ""})
	}
	return ip, nil
}

// kindRow returns the kind k as the install table lists it.
func kindRow(k *catalog.Kind) InstallKind {
	ik := InstallKind{Kind: k.Name()}
	for _, a := range k.Spec.Actions {
		ik.Actions = append(ik.Actions, InstallAction{Name: a.Name, Traits: k.HeaviestTraits(a.Name), Agentic: k.Agentic(a.Name)})
	}
	return ik
}
