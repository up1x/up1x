package policy

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/internal/rootfile"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/manifest"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/packages"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/value"
	"github.com/up1x/up1x/kernel/yamlval"
)

// DefaultExpiresIn is how long an approval waits when its Policy does not
// say.
const DefaultExpiresIn = 24 * time.Hour

// Policy is a Policy that the root files made active.
type Policy struct {
	// Name is the name of the Policy, or <package>/<name> for a proposal of
	// a Package that the root files refer to.
	Name string
	// Metadata is what the Policy writes as its metadata.
	Metadata object.Meta
	Spec     kinds.PolicySpec
	// Package is the Package whose proposal the Policy is, or empty for a
	// Policy of the root files.
	Package string

	// kinds are the kinds of match.kinds, Interfaces among them.
	kinds []*catalog.Kind
	// names are the kinds and names of match.names.
	names []target
	// when is the compiled when, or nil.
	when *expr.Program
	// expiresIn is the expiry of the Input of require.
	expiresIn time.Duration
	// at gives the position of a pointer within the manifest.
	at func(string) yamlval.Position
}

// target is an object named by its kind and name.
type target struct {
	kind *catalog.Kind
	name string
}

// Set is the Policies of a workspace with what of the Project they read.
type Set struct {
	Policies []*Policy
	Project  Project
	// Proposals holds the digest of each proposal of a Package that the
	// root files refer to, by <package>/<name>.
	Proposals map[string]string

	opts   expr.Options
	digest string
	// server reports the set of a server, which many users share.
	server bool
}

// Project is what of the Project Policy reads.
type Project struct {
	Name     string              `json:"name"`
	Timezone string              `json:"timezone"`
	Profile  kinds.Profile       `json:"profile"`
	Groups   map[string][]string `json:"groups,omitzero"`
}

// Digest returns the digest of the set: of every Policy and of what of the
// Project they read. It changes whenever a decision might.
func (s *Set) Digest() string { return s.digest }

// OnServer gives the set the profile serve, which every server has, and the
// digest that goes with it.
func (s *Set) OnServer() (err error) {
	s.server, s.Project.Profile = true, kinds.ProfileServe
	s.digest, err = setDigest(s)
	return err
}

// Sources are where the Policies of a workspace come from, all of them
// from the root files.
type Sources struct {
	// Project is the Project manifest, whose spec.policies holds the items
	// of the short form.
	Project *manifest.Manifest
	// Manifests are the manifests of the root files. Those of kind Policy
	// are taken.
	Manifests []manifest.Manifest
	// Packages are the installed Packages, whose proposals items of the
	// form package: <package>/<name> refer to.
	Packages []*packages.Package
	// Root is the workspace folder, from which items of the form file:
	// read their files.
	Root *os.Root
}

// Load loads and checks the Policies of src against the kinds of cat. A
// Policy that is not valid fails the whole load, so that no Run is ever
// judged by a set with a Policy missing.
func Load(cat *catalog.Catalog, src Sources, opts expr.Options) (*Set, error) {
	l := &loader{cat: cat, src: src, set: &Set{Proposals: map[string]string{}, opts: opts}, opts: opts}
	l.project()
	for i := range src.Manifests {
		if m := &src.Manifests[i]; m.Object.Kind == kinds.Policy {
			l.manifest(m, "")
		}
	}
	l.shortForm()
	if len(l.errs) > 0 {
		l.errs.Sort()
		return nil, l.errs
	}
	slices.SortFunc(l.set.Policies, func(a, b *Policy) int { return strings.Compare(a.Name, b.Name) })
	d, err := setDigest(l.set)
	if err != nil {
		return nil, err
	}
	l.set.digest = d
	return l.set, nil
}

// loader loads the Policies of one workspace.
type loader struct {
	cat   *catalog.Catalog
	src   Sources
	set   *Set
	opts  expr.Options
	spec  kinds.ProjectSpec
	names map[string]bool
	errs  yamlval.Errors
}

func (l *loader) project() {
	if l.src.Project == nil {
		l.set.Project = Project{Timezone: kinds.DefaultTimezone, Profile: kinds.ProfileLocal}
		return
	}
	if err := value.UnmarshalValue(l.src.Project.Object.Spec, &l.spec); err != nil {
		l.errs.Add(l.src.Project.Position("/spec"), err.Error())
	}
	l.set.Project = Project{
		Name:     l.src.Project.Object.Metadata.Name,
		Timezone: l.spec.TimezoneOrDefault(),
		Profile:  l.spec.ProfileOrDefault(),
		Groups:   l.spec.Groups,
	}
}

// manifest adds the Policy of the manifest m, a proposal of the Package pkg
// when pkg is not empty.
func (l *loader) manifest(m *manifest.Manifest, pkg string) {
	var spec kinds.PolicySpec
	if err := value.UnmarshalValue(m.Object.Spec, &spec); err != nil {
		l.errs.Add(m.Position("/spec"), err.Error())
		return
	}
	l.add(m.Object.Metadata, pkg, spec, m.Position)
}

// add checks the Policy of meta with spec, a proposal of the Package pkg when
// pkg is not empty, and adds it. at gives the position of a pointer within
// its manifest.
func (l *loader) add(meta object.Meta, pkg string, spec kinds.PolicySpec, at func(string) yamlval.Position) {
	name := meta.Name
	if pkg != "" {
		name = pkg + "/" + name
	}
	if l.names == nil {
		l.names = map[string]bool{}
	}
	if l.names[name] {
		l.errs.Add(at("/metadata/name"), fmt.Sprintf("a Policy named %q is declared twice", name))
		return
	}
	l.names[name] = true
	p := &Policy{Name: name, Metadata: meta, Spec: spec, Package: pkg, at: at}
	before := len(l.errs)
	l.check(p, at)
	if len(l.errs) == before {
		l.set.Policies = append(l.set.Policies, p)
	}
}

// check checks the Policy p against the installed kinds and compiles its
// when. It adds a problem for anything that makes it not valid.
func (l *loader) check(p *Policy, at func(string) yamlval.Position) {
	s := &p.Spec
	if p.Package != "" && s.Decision == kinds.DecisionAllow {
		l.errs.Add(at("/spec/decision"), "a Package proposes only deny and require policies; allow comes from the root files alone")
	}
	switch s.Decision {
	case kinds.DecisionRequire:
		if s.Require == nil {
			l.errs.Add(at("/spec/require"), "a require policy writes require.input")
			break
		}
		l.checkRequire(p, at)
	case kinds.DecisionAllow, kinds.DecisionDeny:
		if s.Require != nil {
			l.errs.Add(at("/spec/require"), "only a require policy writes require")
		}
	default:
		l.errs.Add(at("/spec/decision"), fmt.Sprintf("the decision %q is not allow, deny or require", s.Decision))
	}
	for i, name := range s.Match.Kinds {
		k, err := l.cat.Kind(name)
		if err != nil || !strings.Contains(name, "/") {
			if err == nil {
				err = fmt.Errorf("write the kind as <group>/<Kind>, here %s", k.Name())
			}
			l.errs.Add(at(fmt.Sprintf("/spec/match/kinds/%d", i)), err.Error())
			continue
		}
		p.kinds = append(p.kinds, k)
	}
	l.checkActions(p, at)
	for i, n := range s.Match.Names {
		t, err := l.name(n)
		if err != nil {
			l.errs.Add(at(fmt.Sprintf("/spec/match/names/%d", i)), err.Error())
			continue
		}
		p.names = append(p.names, t)
	}
	for i, pr := range s.Match.Principals {
		if err := checkMatchPrincipal(pr); err != nil {
			l.errs.Add(at(fmt.Sprintf("/spec/match/principals/%d", i)), err.Error())
		}
	}
	for i, sf := range s.Match.Surfaces {
		if _, err := principal.ParseSurface(string(sf)); err != nil {
			l.errs.Add(at(fmt.Sprintf("/spec/match/surfaces/%d", i)), err.Error())
		}
	}
	if s.When != "" {
		prog, err := l.env(p.kinds).Compile(s.When)
		switch {
		case err != nil:
			l.errs.Add(at("/spec/when"), err.Error())
		case !prog.ReturnsBool():
			l.errs.Add(at("/spec/when"), "when gives a "+prog.OutputType()+", not a bool")
		default:
			p.when = prog
		}
	}
}

// checkActions checks that the kinds that p matches, or an Interface, have its actions.
func (l *loader) checkActions(p *Policy, at func(string) yamlval.Position) {
	for i, a := range p.Spec.Match.Actions {
		if l.actionExists(p.kinds, a) {
			continue
		}
		meant := ""
		if len(p.kinds) == 1 {
			meant = p.kinds[0].MeantAction(a)
		}
		l.errs.Add(at(fmt.Sprintf("/spec/match/actions/%d", i)), fmt.Sprintf("no matched kind or Interface has the action %q", a)+meant)
	}
}

// checkRequire checks the require of p: an approval from users and groups.
func (l *loader) checkRequire(p *Policy, at func(string) yamlval.Position) {
	in := p.Spec.Require.Input
	if in.Type != kinds.InputApproval {
		l.errs.Add(at("/spec/require/input/type"), "a Policy asks only for an approval; other Inputs come from plugins and the kernel")
	}
	for i, f := range in.From {
		pr, err := principal.Parse(strings.Replace(f, "group:", "user:", 1))
		if err != nil || pr.Type == principal.TypeAgent {
			l.errs.Add(at(fmt.Sprintf("/spec/require/input/from/%d", i)), fmt.Sprintf("%q is not user:<name> or group:<name>; an agent never answers an approval", f))
		}
	}
	p.expiresIn = DefaultExpiresIn
	if in.ExpiresIn != "" {
		d, err := kinds.ParseDuration(in.ExpiresIn)
		if err != nil {
			l.errs.Add(at("/spec/require/input/expiresIn"), err.Error())
		}
		p.expiresIn = d
	}
}

// actionExists reports whether one of ks, or any installed kind when ks is
// empty, has the action a or implements an Interface that has it.
func (l *loader) actionExists(ks []*catalog.Kind, a string) bool {
	if len(ks) == 0 {
		ks = l.cat.Kinds()
	}
	for _, k := range ks {
		if k.Action(a) != nil {
			return true
		}
		for _, im := range k.Implementations() {
			if _, ok := im.Actions[a]; ok {
				return true
			}
		}
	}
	return false
}

// name resolves a target of match.names, written <kind>/<name> with the
// kind as the CLI reads it.
func (l *loader) name(n string) (target, error) {
	kindName, name, ok := strings.Cut(n, "/")
	if !ok {
		return target{}, fmt.Errorf("%q is not written <kind>/<name>, such as service/web", n)
	}
	if err := object.CheckName(name); err != nil {
		return target{}, err
	}
	k, err := l.cat.Lookup(kindName)
	if err != nil {
		return target{}, err
	}
	return target{kind: k, name: name}, nil
}

// checkMatchPrincipal checks a principal of match.principals.
func checkMatchPrincipal(s string) error {
	if g, ok := strings.CutPrefix(s, "group:"); ok && g != "" && !strings.Contains(g, ":") {
		return nil
	}
	_, err := principal.Parse(s)
	return err
}

// env returns the environment of the when of a Policy that matches ks: the
// types of object follow the one kind when there is exactly one.
func (l *loader) env(ks []*catalog.Kind) *expr.Env {
	if len(ks) == 1 && !ks[0].Abstract() {
		return expr.Policy(l.opts, ks[0].Schema, ks[0].StatusOutputs)
	}
	return expr.Policy(l.opts, nil, nil)
}

// file adds the Policies of the file at path, which holds Policy manifests
// alone. at is the position of the item that names it.
func (l *loader) file(path string, at yamlval.Position) {
	if l.src.Root == nil {
		l.errs.Add(at, "the files of policies cannot be read here")
		return
	}
	data, err := rootfile.Read(l.src.Root, path)
	if err != nil {
		l.errs.Add(at, "cannot read the file of policies: "+rootfile.Cause(err))
		return
	}
	docs, err := yamlval.Parse(path, data)
	if err != nil {
		if errs, ok := errors.AsType[yamlval.Errors](err); ok {
			l.errs = append(l.errs, errs...)
		} else {
			l.errs.Add(at, err.Error())
		}
		return
	}
	for i := range docs {
		m, errs := manifest.Decode(&docs[i])
		if len(errs) > 0 {
			l.errs = append(l.errs, errs...)
			continue
		}
		if m.Object.APIVersion != kinds.APIVersion || m.Object.Kind != kinds.Policy {
			l.errs.Add(m.Position("/kind"), "a file of policies holds Policies only; this manifest is of kind "+m.Object.Kind)
			continue
		}
		if errs := m.Validate(); len(errs) > 0 {
			l.errs = append(l.errs, errs...)
			continue
		}
		l.manifest(&m, "")
	}
}

// proposal adds the proposal of a Package that ref, written
// <package>/<name>, names.
func (l *loader) proposal(ref string, at yamlval.Position) {
	pkgName, name, ok := strings.Cut(ref, "/")
	if !ok {
		l.errs.Add(at, fmt.Sprintf("%q is not written <package>/<name>", ref))
		return
	}
	i := slices.IndexFunc(l.src.Packages, func(p *packages.Package) bool { return p.Name() == pkgName })
	if i < 0 {
		l.errs.Add(at, fmt.Sprintf("no Package named %q is installed", pkgName))
		return
	}
	pkg := l.src.Packages[i]
	j := slices.IndexFunc(pkg.Policies, func(m manifest.Manifest) bool { return m.Object.Metadata.Name == name })
	if j < 0 {
		l.errs.Add(at, fmt.Sprintf("the Package %s proposes no Policy named %q", pkgName, name))
		return
	}
	m := pkg.Policies[j]
	d, err := jcs.Digest(m.Object)
	if err != nil {
		l.errs.Add(at, err.Error())
		return
	}
	l.set.Proposals[ref] = d
	l.manifest(&m, pkgName)
}

// setDigest returns the digest of the Policies of s and of what of the
// Project they read.
func setDigest(s *Set) (string, error) {
	type entry struct {
		Name    string           `json:"name"`
		Package string           `json:"package,omitzero"`
		Spec    kinds.PolicySpec `json:"spec"`
	}
	doc := struct {
		Policies []entry `json:"policies"`
		Project  Project `json:"project"`
	}{Policies: []entry{}, Project: s.Project}
	for _, p := range s.Policies {
		doc.Policies = append(doc.Policies, entry{Name: p.Name, Package: p.Package, Spec: p.Spec})
	}
	return jcs.Digest(doc)
}
