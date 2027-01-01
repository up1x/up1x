package catalog

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/manifest"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/packages"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/similar"
	"github.com/up1x/up1x/kernel/workspace"
)

// Kind is a kind that a workspace can use.
type Kind struct {
	Group   string
	Version string
	Names   kinds.Names
	Origin  kinds.Origin
	// Package is the Package that brings the kind, or nil for a kernel
	// kind and an Interface that the kernel brings.
	Package *packages.Package
	// Definition is the Definition of a kind from a Package or of an
	// Interface that the kernel brings, and Spec its spec. Both are nil for
	// a kernel kind.
	Definition *manifest.Manifest
	Spec       *kinds.DefinitionSpec
	// Schema validates the spec of the objects of a kind from a Package. A
	// Definition that writes no spec schema gives the schema of an empty
	// spec, {"type": "object", "properties": {}}, so that the objects of its
	// kind have no fields. It is nil for a kernel kind, whose manifests
	// kinds.Validate checks.
	Schema *schema.Schema
	// StatusOutputs validates the status.outputs of the objects of a kind
	// from a Package, or is nil when its Definition types none.
	StatusOutputs *schema.Schema
	// SchemaDigest is the digest of the schema of the version of a kind
	// from a Package: its spec and status schemas, as written. For an
	// Interface that the kernel brings it is the digest of its whole spec,
	// actions included. It is empty for a kernel kind.
	SchemaDigest string
	// Shorthand is the shorthand key registered for the kind. It is empty
	// when the kind claims none or when another kind claims the same key.
	Shorthand string

	// actions holds what install compiled for each action of a kind from a
	// Package, by name.
	actions map[string]*actionInfo
	// schemas are the compiled schemas of the Definition, whose annotations
	// install checks once every kind is known.
	schemas []written
	// implementations are the Interfaces that the kind implements, in the
	// order its Definition lists them.
	implementations []*Implementation
	// composition is what install compiled for a kind whose owner is
	// compose.
	composition *Composition
}

// Name returns the kind as group/Kind, a form that never needs anything
// else to tell it apart from another kind.
func (k *Kind) Name() string {
	return k.Group + "/" + k.Names.Kind
}

// APIVersion returns the apiVersion of the objects of the kind.
func (k *Kind) APIVersion() string {
	return k.Group + "/" + k.Version
}

// Abstract reports whether the kind is an Interface, which has no objects
// of its own.
func (k *Kind) Abstract() bool {
	return k.Spec != nil && k.Spec.Abstract
}

// Singular returns Names.AsSingular of the kind.
func (k *Kind) Singular() string {
	return k.Names.AsSingular()
}

// Action returns the action of the kind named name, or nil.
func (k *Kind) Action(name string) *kinds.Action {
	if k.Spec == nil {
		return nil
	}
	i := slices.IndexFunc(k.Spec.Actions, func(a kinds.Action) bool { return a.Name == name })
	if i < 0 {
		return nil
	}
	return &k.Spec.Actions[i]
}

// MeantAction returns what an error about name, which is no action of the kind, ends
// with: the action that was likely meant, as similar.Suggest writes it.
func (k *Kind) MeantAction(name string) string {
	if k.Spec == nil {
		return ""
	}
	var names []string
	for _, a := range k.Spec.Actions {
		names = append(names, a.Name)
	}
	return similar.Suggest(name, names)
}

// Orchestrates reports whether the action of k named action runs other
// actions as child Runs, or, with no action named, whether any of them does.
func (k *Kind) Orchestrates(action string) bool {
	if k.Spec == nil {
		return false
	}
	return slices.ContainsFunc(k.Spec.Actions, func(a kinds.Action) bool {
		return a.Orchestrates && (action == "" || a.Name == action)
	})
}

// sortedKeys returns the keys of m, sorted.
func sortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}

// answersTo reports whether the kind answers to name as its Kind, singular,
// plural, a short name or its registered shorthand key.
func (k *Kind) answersTo(name string) bool {
	n := k.Names
	return name == n.Kind || name == n.Singular || name == n.Plural ||
		slices.Contains(n.ShortNames, name) || (k.Shorthand != "" && name == k.Shorthand)
}

// Catalog is the set of kinds a workspace can use.
type Catalog struct {
	kinds []*Kind
	// byName maps group/Kind to the kind.
	byName map[string]*Kind
	// shorthands maps each registered shorthand key to its kind.
	shorthands map[string]*Kind
	// contested maps each shorthand key that several kinds claim to them.
	contested map[string][]*Kind
	// builtIn holds the groups of the Interfaces that the kernel brings.
	builtIn map[string]bool
	// fromSpec holds what SpecSteps compiled, by kind, action and digest of the spec.
	mu       sync.Mutex
	fromSpec map[string]*SpecSteps
}

// newCatalog returns a catalog of the kernel kinds.
func newCatalog() *Catalog {
	c := &Catalog{
		byName:     map[string]*Kind{},
		shorthands: map[string]*Kind{},
		contested:  map[string][]*Kind{},
		builtIn:    map[string]bool{},
	}
	for _, n := range kinds.KernelNames() {
		c.add(&Kind{Group: kinds.Group, Version: kinds.KernelVersion, Names: n, Origin: kinds.OriginKernel})
	}
	return c
}

func (c *Catalog) add(k *Kind) {
	c.kinds = append(c.kinds, k)
	c.byName[k.Name()] = k
}

// Kinds returns every kind: the kernel kinds, then the kinds from Packages
// sorted by name.
func (c *Catalog) Kinds() []*Kind {
	out := slices.Clone(c.kinds)
	slices.SortStableFunc(out, func(a, b *Kind) int {
		if a.Origin != b.Origin {
			if a.Origin == kinds.OriginKernel {
				return -1
			}
			return 1
		}
		if a.Origin == kinds.OriginKernel {
			return 0
		}
		return cmp.Compare(a.Name(), b.Name())
	})
	return out
}

// NotFoundError reports a name that no installed kind or Interface answers to.
type NotFoundError struct {
	// Name is <group>/v<N> for an Interface, and <singular> or <singular>.<group> for the
	// kind of a Reference.
	Name                 string
	Interface, Reference bool
	// meant is what similar.Suggest gives for the kind that was likely meant.
	meant string
}

// Error implements the error interface.
func (e *NotFoundError) Error() string {
	switch {
	case e.Interface:
		return "no installed Interface is " + e.Name
	case e.Reference:
		return fmt.Sprintf("no kind from a Package is named %q", e.Name) +
			cmp.Or(e.meant, "; write the singular name of a kind, maybe with its group, such as service or service.runtime.example.com")
	}
	return fmt.Sprintf("no installed kind is named %q", e.Name) + e.meant
}

// AmbiguousError reports a name that several installed kinds answer to.
type AmbiguousError struct {
	Name string
	// Candidates are the kinds it may be, as group/Kind, sorted.
	Candidates []string
}

// Error implements the error interface.
func (e *AmbiguousError) Error() string {
	return fmt.Sprintf("%q may be any of %s; write it as <group>/<Kind>", e.Name, strings.Join(e.Candidates, ", "))
}

// Kind returns the kind written name, as group/Kind or as a Kind alone.
// A Kind alone must be the Kind of exactly one installed kind.
func (c *Catalog) Kind(name string) (*Kind, error) {
	if strings.Contains(name, "/") {
		if k, ok := c.byName[name]; ok {
			return k, nil
		}
		return nil, &NotFoundError{Name: name, meant: c.meant(name)}
	}
	return c.only(name, func(k *Kind) bool { return k.Names.Kind == name })
}

// Lookup returns the kind that name stands for: group/Kind, or a Kind,
// singular, plural, short name or shorthand key that exactly one installed
// kind answers to.
func (c *Catalog) Lookup(name string) (*Kind, error) {
	if strings.Contains(name, "/") {
		return c.Kind(name)
	}
	return c.only(name, func(k *Kind) bool { return k.answersTo(name) })
}

// only returns the one kind that match selects, or an error naming the
// candidates.
func (c *Catalog) only(name string, match func(*Kind) bool) (*Kind, error) {
	var found []*Kind
	for _, k := range c.kinds {
		if match(k) {
			found = append(found, k)
		}
	}
	switch len(found) {
	case 0:
		return nil, &NotFoundError{Name: name, meant: c.meant(name)}
	case 1:
		return found[0], nil
	}
	names := make([]string, len(found))
	for i, k := range found {
		names[i] = k.Name()
	}
	slices.Sort(names)
	return nil, &AmbiguousError{Name: name, Candidates: names}
}

// meant suggests a kind for name, <group>/<Kind> or a Kind alone, which is none:
// one whose Kind is close, of the same group when that is written.
func (c *Catalog) meant(name string) string {
	group, kind, qualified := strings.Cut(name, "/")
	if !qualified {
		kind = name
	}
	var names []string
	for _, k := range c.kinds {
		if !qualified || k.Group == group {
			names = append(names, k.Names.Kind)
		}
	}
	n := similar.Name(kind, names)
	switch {
	case n == "":
		return ""
	case qualified:
		n = group + "/" + n
	}
	return fmt.Sprintf("; did you mean %q?", n)
}

// Referred returns the kind from a Package, not an Interface, that the kind part of a
// reference <kind>/<name> names: <singular> or <singular>.<group>.
func (c *Catalog) Referred(name string) (*Kind, error) {
	singular, group, qualified := strings.Cut(name, ".")
	var found []*Kind
	var all []string
	for _, k := range c.Kinds() {
		if k.Origin != kinds.OriginPackage || k.Abstract() {
			continue
		}
		if all = append(all, k.Singular()); k.Singular() != singular {
			continue
		}
		if qualified && k.Group != group {
			continue
		}
		found = append(found, k)
	}
	switch len(found) {
	case 0:
		return nil, &NotFoundError{Name: name, Reference: true, meant: similar.Suggest(singular, all)}
	case 1:
		return found[0], nil
	}
	forms := make([]string, len(found))
	for i, k := range found {
		forms[i] = k.Singular() + "." + k.Group
	}
	slices.Sort(forms)
	return nil, fmt.Errorf("%q may be any of %s; write the kind with its group", name, strings.Join(forms, ", "))
}

// Interface returns the Interface written name, as <group>/v<N>.
func (c *Catalog) Interface(name string) (*Kind, error) {
	group, version, ok := strings.Cut(name, "/")
	if !ok || !majorVersion.MatchString(version) {
		return nil, fmt.Errorf("an Interface is written <group>/v<N>, such as notify.example.com/v1, not %q", name)
	}
	var found []*Kind
	for _, k := range c.kinds {
		if k.Abstract() && k.Group == group && k.Version == version {
			found = append(found, k)
		}
	}
	switch len(found) {
	case 0:
		return nil, &NotFoundError{Name: name, Interface: true}
	case 1:
		return found[0], nil
	}
	names := make([]string, len(found))
	for i, k := range found {
		names[i] = k.Name()
	}
	slices.Sort(names)
	return nil, fmt.Errorf("%s may be any of the Interfaces %s; a group holds one Interface", name, strings.Join(names, ", "))
}

// ForObject returns the kind of an object written with apiVersion and
// kind. The group and the kind must name an installed kind, and the version
// must be its version.
func (c *Catalog) ForObject(apiVersion, kind string) (*Kind, error) {
	group, version, err := object.ParseAPIVersion(apiVersion)
	if err != nil {
		return nil, err
	}
	k, ok := c.byName[group+"/"+kind]
	if !ok {
		return nil, &NotFoundError{Name: group + "/" + kind, meant: c.meant(group + "/" + kind)}
	}
	if version != k.Version {
		return nil, fmt.Errorf("version %s of kind %s is not installed; the installed version is %s", version, k.Name(), k.Version)
	}
	return k, nil
}

// Shorthand returns the kind registered for the shorthand key.
func (c *Catalog) Shorthand(key string) (*Kind, error) {
	if k, ok := c.shorthands[key]; ok {
		return k, nil
	}
	if claimants, ok := c.contested[key]; ok {
		names := make([]string, len(claimants))
		for i, k := range claimants {
			names[i] = k.Name()
		}
		return nil, fmt.Errorf("shorthand key %q is claimed by %s, so it stands for none of them; write these objects as manifests with apiVersion and kind", key, strings.Join(names, " and "))
	}
	if meant := similar.Suggest(key, append(sortedKeys(c.shorthands), workspace.RootKeys()...)); meant != "" {
		return nil, fmt.Errorf("no installed kind claims the shorthand key %q%s", key, meant)
	}
	return nil, fmt.Errorf("no installed kind claims the shorthand key %q; install the Package of its kind, or write these objects as manifests with apiVersion and kind", key)
}

// registerShorthands registers the shorthand key of each kind from a
// Package that claims one, unless another kind claims the same key. It
// returns the contested keys, sorted.
func (c *Catalog) registerShorthands() []string {
	claims := map[string][]*Kind{}
	for _, k := range c.kinds {
		if k.Spec != nil && k.Spec.Shorthand != "" && !kinds.IsReservedKey(k.Spec.Shorthand) {
			claims[k.Spec.Shorthand] = append(claims[k.Spec.Shorthand], k)
		}
	}
	var contested []string
	for _, key := range slices.Sorted(maps.Keys(claims)) {
		ks := claims[key]
		if len(ks) > 1 {
			slices.SortFunc(ks, func(a, b *Kind) int { return cmp.Compare(a.Name(), b.Name()) })
			c.contested[key] = ks
			contested = append(contested, key)
			continue
		}
		ks[0].Shorthand = key
		c.shorthands[key] = ks[0]
	}
	return contested
}
