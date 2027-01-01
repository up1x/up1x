package catalog

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/manifest"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/packages"
	"github.com/up1x/up1x/kernel/semver"
	"github.com/up1x/up1x/kernel/userconfig"
	"github.com/up1x/up1x/kernel/value"
	"github.com/up1x/up1x/kernel/yamlval"
)

// Install checks the Packages pkgs of a workspace whose Project is project
// against each other and against the Project, with cfg the configuration
// of the user, and returns the catalog of the kinds they bring.
//
// Problems are returned together as a yamlval.Errors sorted by file, line
// and column. Warnings, at their positions too, are returned in either
// case: a Package that uses a reserved group of up1x from an official
// source, and a shorthand key that several kinds claim.
func Install(project *manifest.Manifest, pkgs []*packages.Package, cfg *userconfig.Config) (*Catalog, yamlval.Errors, error) {
	ifaces, err := builtInInterfaces()
	if err != nil {
		return nil, nil, err
	}
	return install(&installer{cfg: cfg}, project, pkgs, ifaces)
}

// Check checks the Package p as Install does, without a Project: its
// dependencies, and what uses the kinds and Interfaces of other Packages, are
// not checked. One of its warnings names those kinds and Interfaces, and
// others the actions whose traits leave out privilege, which counts as root, or
// whether what they write can be undone.
//
// bundled are the Packages that are part of up1x, which every workspace has.
func Check(p *packages.Package, bundled []*packages.Package, cfg *userconfig.Config) (yamlval.Errors, error) {
	ifaces, err := builtInInterfaces()
	if err != nil {
		return nil, err
	}
	_, warns, err := install(&installer{cfg: cfg, alone: p}, nil, append(slices.Clone(bundled), p), ifaces)
	return warns, err
}

// install is Install with in, which has found nothing yet, and ifaces, the
// Definitions of the Interfaces that the kernel brings.
func install(in *installer, project *manifest.Manifest, pkgs []*packages.Package, ifaces []manifest.Manifest) (*Catalog, yamlval.Errors, error) {
	if in.cfg == nil {
		in.cfg = &userconfig.Config{}
	}
	in.c = newCatalog()
	in.names, in.groups = map[string]*packages.Package{}, map[string]*packages.Package{}
	in.deps = map[*packages.Package][]string{}
	in.interfaces(ifaces)
	var installed []*packages.Package
	for _, p := range pkgs {
		if in.pkg(p) {
			installed = append(installed, p)
		}
	}
	in.shorthands()
	for _, p := range installed {
		in.dependencies(p)
	}
	for _, p := range installed {
		in.builtIns(p)
	}
	for _, k := range in.c.kinds {
		if k.Definition != nil {
			in.annotations(k)
		}
	}
	// The traits of the actions of a Composition follow from its steps,
	// which the Interfaces it implements check.
	in.compositions()
	for _, k := range in.c.kinds {
		if k.Definition != nil {
			in.implements(k)
		}
	}
	in.rootTraits(project)
	if len(in.missing) > 0 {
		slices.Sort(in.missing)
		in.warns.Add(in.alone.Manifest.Position("/metadata/name"), fmt.Sprintf("what uses %s of other Packages is checked only when a workspace installs them all", strings.Join(slices.Compact(in.missing), ", ")))
	}
	in.warns.Sort()
	if len(in.errs) > 0 {
		in.errs.Sort()
		return nil, in.warns, in.errs
	}
	return in.c, in.warns, nil
}

// installer holds what Install has found so far.
type installer struct {
	c   *Catalog
	cfg *userconfig.Config
	// alone is set to check one Package without the others it needs, but for
	// those of up1x, and missing are the kinds and Interfaces of those that it
	// uses.
	alone   *packages.Package
	missing []string
	// names maps each Package name to its Package.
	names map[string]*packages.Package
	// groups maps each group to the Package that owns it.
	groups map[string]*packages.Package
	// deps maps each Package to the names of the Packages it depends on.
	deps  map[*packages.Package][]string
	errs  yamlval.Errors
	warns yamlval.Errors
}

// pkg checks the Package p and adds its kinds to the catalog. It reports
// whether p is installed, which it is not when another Package has its
// name.
func (in *installer) pkg(p *packages.Package) bool {
	name := p.Name()
	if first, dup := in.names[name]; dup {
		in.errs.Add(p.Manifest.Position("/metadata/name"), fmt.Sprintf("Package %q is listed twice: as %q and as %q; a workspace uses one Package of each name", name, first.Source.Item, p.Source.Item))
		return false
	}
	in.names[name] = p
	in.tools(p)
	official := false
	var own []*Kind
	for i := range p.Definitions {
		k, added := in.definition(p, &p.Definitions[i])
		if k == nil {
			continue
		}
		if in.alone == p {
			in.unwrittenTraits(k)
		}
		if added && p.Source.Kind == packages.Local && strings.HasSuffix(k.Group, "."+kinds.Group) {
			official = true
		}
		if k.Spec.Owner.Plugin == name && !k.Abstract() {
			own = append(own, k)
		}
	}
	in.roles(p, own)
	if official {
		in.warns.Add(p.Manifest.Position("/metadata/name"), fmt.Sprintf("Package %q uses a group reserved for up1x from the official source %s: development mode for the official plugins", name, p.Dir))
	}
	return true
}

// unwrittenTraits warns of each action of the kind k whose traits are written
// without privilege or runsPrograms, and of each that writes and does not say whether
// that can be undone. Those of a Composition and of an orchestrator follow from what
// they call.
func (in *installer) unwrittenTraits(k *Kind) {
	for i, a := range k.Spec.Actions {
		if a.Orchestrates || k.Spec.Owner.Compose {
			continue
		}
		if a.Traits == nil {
			continue // It claims nothing, and asks first as root.
		}
		at := k.Definition.Position(fmt.Sprintf("/spec/actions/%d/traits", i))
		if a.Traits.Privilege == "" {
			in.warns.Add(at, fmt.Sprintf("the traits of action %s do not say privilege, so it counts as root; write privilege: user or privilege: root", a.Name))
		}
		if a.Traits.RunsPrograms == nil {
			in.warns.Add(at, fmt.Sprintf("the traits of action %s do not say runsPrograms, so it counts as true, and a person is asked first about what an agent wrote; write runsPrograms: false, or true when it runs, on the machine of the plugin, a program that the spec or the inputs choose", a.Name))
		}
		if t := a.Traits.Complete(); t.Assumed && t.Effect == kinds.EffectWrite {
			in.warns.Add(at, fmt.Sprintf("the traits of action %s do not say whether it can be undone, so it counts as irreversible, but a person who runs it on their own machine is asked first only when it is root; write reversibility: reversible, compensable or irreversible", a.Name))
		}
	}
}

// elsewhere reports whether err is of a kind or an Interface that may be of a
// Package that is not here, as a Package is checked alone, and notes it.
func (in *installer) elsewhere(err error) bool {
	nf, ok := errors.AsType[*NotFoundError](err)
	if !ok || in.alone == nil {
		return false
	}
	group, _, ok := strings.Cut(nf.Name, "/")
	if nf.Reference {
		// Without its group, any Package may have it.
		_, group, _ = strings.Cut(nf.Name, ".")
		ok = true
	}
	if !ok || group == kinds.Group || in.groups[group] != nil || in.c.builtIn[group] {
		return false
	}
	in.missing = append(in.missing, nf.Name)
	return true
}

// tools checks the names and version requirements of the tools of p.
func (in *installer) tools(p *packages.Package) {
	for i, t := range p.Spec.Tools {
		pos := p.Manifest.Position(fmt.Sprintf("/spec/tools/%d", i))
		if t.Name == "" || strings.ContainsAny(t.Name, "/@") {
			in.errs.Add(pos, fmt.Sprintf("tool %q: a tool is the name of a program on PATH, without / or @", t.Name))
			continue
		}
		if t.Version == "" {
			continue
		}
		if _, err := semver.ParseReq(t.Version); err != nil {
			in.errs.Add(pos, fmt.Sprintf("tool %s: %v", t.Name, err))
		}
	}
}

// definition checks the Definition m of the Package p. It returns its kind,
// or nil when the kind has no valid identity, and whether the kind joined
// the catalog, which it does not when the Package may not use its group or
// when the kind is declared twice.
func (in *installer) definition(p *packages.Package, m *manifest.Manifest) (k *Kind, added bool) {
	k, ok := in.check(p, m)
	if !ok {
		return nil, false
	}
	if !in.group(p, m) {
		return k, false
	}
	if prev, dup := in.c.byName[k.Name()]; dup {
		in.errs.Add(m.Position("/spec/names/kind"), fmt.Sprintf("kind %s is declared twice; it is first declared at %s", k.Name(), prev.Definition.Position("/spec/names/kind")))
		return k, false
	}
	in.c.add(k)
	return k, true
}

// check checks the Definition m of the Package p, or of the kernel when p
// is nil. It returns its kind, nil when its spec does not decode, and
// whether the kind has a valid identity, so that it can join the catalog.
func (in *installer) check(p *packages.Package, m *manifest.Manifest) (*Kind, bool) {
	spec, err := decodeSpec(m)
	if err != nil {
		// The loader has validated the Definition already.
		in.errs.Add(m.Position("/spec"), err.Error())
		return nil, false
	}
	k := &Kind{Group: spec.Group, Names: spec.Names, Origin: kinds.OriginPackage, Package: p, Definition: m, Spec: spec}
	d := &definition{in: in, p: p, m: m, spec: spec, kind: k}
	ok := d.identity()
	d.owner()
	d.references()
	d.actions()
	d.schemas()
	d.traitsWhen()
	d.fieldRefs()
	for i := range spec.Actions {
		if a := &spec.Actions[i]; a.StepsFrom != nil {
			a.Orchestrates = true
		}
	}
	return k, ok
}

// group checks the group of the Definition m of the Package p and records
// p as its owner. It reports whether the Package may use the group.
func (in *installer) group(p *packages.Package, m *manifest.Manifest) bool {
	group, _ := m.Object.Spec["group"].(string)
	at := m.Position("/spec/group")
	switch {
	case group == kinds.Group:
		in.errs.Add(at, fmt.Sprintf("group %s belongs to the kernel; a Package uses a group of its own, such as a domain it owns", group))
		return false
	case in.c.builtIn[group]:
		in.errs.Add(at, fmt.Sprintf("group %s is that of an Interface the kernel brings to every Project; a Package implements it, never declares it", group))
		return false
	case strings.HasSuffix(group, "."+kinds.Group) && !p.Source.FromUp1x() && (p.Source.Kind != packages.Local || !in.cfg.OfficialSource(p.Dir)):
		in.errs.Add(at, fmt.Sprintf("group %s is reserved for the official Packages of up1x; to develop one from a working copy of up1x, list the working copy under dev.officialSources in the user configuration", group))
		return false
	}
	if owner, ok := in.groups[group]; ok && owner != p {
		in.errs.Add(at, fmt.Sprintf("group %s belongs to Package %q; a group belongs to one Package", group, owner.Name()))
		return false
	}
	in.groups[group] = p
	return true
}

// roles checks the roles of the plugin of the Package p against own, the
// concrete kinds that the plugin owns.
func (in *installer) roles(p *packages.Package, own []*Kind) {
	plugin := p.Spec.Plugin
	if plugin == nil {
		return
	}
	m := &p.Manifest
	owned := func(name string) bool {
		if strings.Contains(name, "/") {
			return slices.ContainsFunc(own, func(k *Kind) bool { return k.Name() == name })
		}
		n := 0
		for _, k := range own {
			if k.Names.Kind == name {
				n++
			}
		}
		return n == 1
	}
	for _, field := range []struct {
		name  string
		items []string
	}{{"kinds", plugin.Roles.Kinds}, {"controllers", plugin.Roles.Controllers}, {"sources", plugin.Roles.Sources}} {
		for i, name := range field.items {
			if !owned(name) {
				in.errs.Add(m.Position(fmt.Sprintf("/spec/plugin/roles/%s/%d", field.name, i)), fmt.Sprintf("roles.%s names %q, which is not a kind its plugin owns; a plugin owns the kinds of its Package whose Definitions name it in owner.plugin", field.name, name))
			}
		}
	}
	if plugin.Roles.Actions {
		return
	}
	if i := slices.IndexFunc(own, func(k *Kind) bool { return len(k.Spec.Actions) > 0 }); i >= 0 {
		in.errs.Add(m.Position("/spec/plugin/roles/actions"), fmt.Sprintf("the plugin owns kinds with actions, such as %s, so roles.actions must be true", own[i].Name()))
	}
}

// shorthands registers the shorthand keys and warns of each key that
// several kinds claim.
func (in *installer) shorthands() {
	for _, key := range in.c.registerShorthands() {
		claimants := in.c.contested[key]
		names := make([]string, len(claimants))
		for i, k := range claimants {
			names[i] = k.Name()
		}
		for _, k := range claimants {
			in.warns.Add(k.Definition.Position("/spec/shorthand"), fmt.Sprintf("shorthand key %q is claimed by %s, so it stands for none of them; objects of these kinds are written as manifests", key, strings.Join(names, " and ")))
		}
	}
}

// dependencies checks that each dependency of the Package p is met by a
// Package that the Project lists, in a version that matches, or by one that is
// part of up1x, of which it may name the lowest version alone.
func (in *installer) dependencies(p *packages.Package) {
	for i, dep := range p.Spec.Dependencies {
		at := p.Manifest.Position(fmt.Sprintf("/spec/dependencies/%d", i))
		name, reqText, ok := strings.Cut(dep, "@")
		if !ok || object.CheckName(name) != nil {
			in.errs.Add(at, fmt.Sprintf("dependency %q must be written <package>@<requirement>, such as webapp@^1.2", dep))
			continue
		}
		if q := in.names[name]; q != nil && q.Source.Kind == packages.Bundled {
			in.bundledDependency(at, dep, reqText, q)
			continue
		}
		req, err := semver.ParseReq(reqText)
		if err != nil {
			in.errs.Add(at, fmt.Sprintf("dependency %q: %v", dep, err))
			continue
		}
		in.deps[p] = append(in.deps[p], name)
		q, ok := in.names[name]
		if !ok {
			if in.alone != nil {
				continue
			}
			in.errs.Add(at, fmt.Sprintf("dependency %s is not met: list a Package named %s whose version matches %s under packages; dependencies are never fetched on their own", dep, name, reqText))
			continue
		}
		if err := req.Check(q.Version); err != nil {
			in.errs.Add(at, fmt.Sprintf("dependency %s is not met by %q: %v", dep, q.Source.Item, err))
		}
	}
}

// bundledDependency checks the dependency dep, whose requirement is req, on the
// Package q, which is part of up1x. A requirement with an upper bound would refuse
// a later up1x in which nothing that the Package uses is different.
func (in *installer) bundledDependency(at yamlval.Position, dep, req string, q *packages.Package) {
	text, ok := strings.CutPrefix(req, ">=")
	least, err := semver.Parse(strings.TrimSpace(text))
	switch {
	case !ok || err != nil:
		in.errs.Add(at, fmt.Sprintf("dependency %q: %s is part of up1x, so write the lowest version of up1x that has what the Package uses, such as %s@>=%s", dep, q.Name(), q.Name(), q.Version))
	case semver.Compare(q.Version, least) < 0:
		in.errs.Add(at, fmt.Sprintf("dependency %s is not met by up1x %s; update up1x", dep, q.Version))
	}
}

// builtIns checks that the built-in objects of the Package p are of its own
// kinds, of those that come with up1x, or of the kinds of the Packages it depends on.
func (in *installer) builtIns(p *packages.Package) {
	for _, b := range p.BuiltIns {
		m := &b.Manifest
		obj := m.Object
		group, _, err := object.ParseAPIVersion(obj.APIVersion)
		if err == nil && group == kinds.Group {
			in.errs.Add(m.Position("/kind"), fmt.Sprintf("a Package brings objects of its own kinds or of the kinds of its dependencies, never %s objects", obj.Kind))
			continue
		}
		k, err := in.c.ForObject(obj.APIVersion, obj.Kind)
		if len(in.deps[p]) > 0 && in.elsewhere(err) {
			continue
		}
		if err != nil {
			in.errs.Add(m.Position("/kind"), err.Error())
			continue
		}
		if k.Abstract() {
			in.errs.Add(m.Position("/kind"), fmt.Sprintf("%s is an Interface, which has no objects of its own", k.Name()))
			continue
		}
		if k.Package != p && k.Package.Source.Kind != packages.Bundled && !slices.Contains(in.deps[p], k.Package.Name()) {
			in.errs.Add(m.Position("/kind"), fmt.Sprintf("kind %s belongs to Package %q, which Package %q does not depend on; a Package brings objects of its own kinds, of those of up1x, or of the kinds of its dependencies", k.Name(), k.Package.Name(), p.Name()))
		}
	}
}

// rootTraits checks the traits that the root files make heavier.
func (in *installer) rootTraits(project *manifest.Manifest) {
	if project == nil {
		return
	}
	var spec kinds.ProjectSpec
	if err := value.UnmarshalValue(project.Object.Spec, &spec); err != nil {
		// The workspace loader has validated the Project already.
		in.errs.Add(project.Position("/spec"), err.Error())
		return
	}
	for i, o := range spec.Traits {
		at := func(field string) yamlval.Position {
			return project.Position(fmt.Sprintf("/spec/traits/%d/%s", i, field))
		}
		k, err := in.c.Kind(o.Kind)
		if err != nil {
			in.errs.Add(at("kind"), err.Error())
			continue
		}
		a := k.Action(o.Action)
		if a == nil {
			in.errs.Add(at("action"), fmt.Sprintf("kind %s has no action %q", k.Name(), o.Action)+k.MeantAction(o.Action))
			continue
		}
		ok := true
		for _, field := range o.Set.Lighter(a.Traits.Complete()) {
			in.errs.Add(at("set/"+field), fmt.Sprintf("traits make an action heavier, never lighter; %s of action %s of %s is lighter than its Definition says", field, o.Action, k.Name()))
			ok = false
		}
		if o.Set.Agentic != nil && !*o.Set.Agentic && a.Agentic {
			in.errs.Add(at("set/agentic"), fmt.Sprintf("action %s of %s says it is agentic; traits can add agentic, never take it away", o.Action, k.Name()))
			ok = false
		}
		if ok {
			info := k.info(o.Action)
			info.overrides = append(info.overrides, o.Set)
		}
	}
}
