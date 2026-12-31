package catalog

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/manifest"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/packages"
	"github.com/up1x/up1x/kernel/schema"
)

// permissionPrivileged lets a plugin raise its privileges.
const permissionPrivileged = "privileged"

// majorVersion is the version of an Interface: a major version only.
var majorVersion = regexp.MustCompile(`^v[1-9][0-9]*$`)

// interfaceFields are the fields of the spec of an Interface, and
// interfaceActionFields those of each of its actions.
var (
	interfaceFields       = []string{"abstract", "group", "names", "versions", "actions"}
	interfaceActionFields = []string{"name", "description", "inputs", "outputs", "traits"}
)

// dataExcluded are the fields of a spec that a data Definition does not
// have, since its objects only hold data.
var dataExcluded = []string{"actions", "lifecycle", "compose", "events", "defaultAction"}

// definition checks one Definition of a Package.
type definition struct {
	in   *installer
	p    *packages.Package
	m    *manifest.Manifest
	spec *kinds.DefinitionSpec
	kind *Kind
}

func (d *definition) add(ptr, msg string) {
	d.in.errs.Add(d.m.Position(ptr), msg)
}

// identity checks the group, names, version and name of the Definition and
// sets the version of its kind. It reports whether the kind has a valid
// identity, so that it can join the catalog.
func (d *definition) identity() bool {
	s := d.spec
	ok := true
	check := func(ptr string, err error) {
		if err != nil {
			d.add(ptr, err.Error())
			ok = false
		}
	}
	check("/spec/group", object.CheckSubdomain(s.Group))
	check("/spec/names/kind", object.CheckKind(s.Names.Kind))
	check("/spec/names/plural", object.CheckName(s.Names.Plural))
	if s.Names.Singular != "" {
		check("/spec/names/singular", object.CheckName(s.Names.Singular))
	}
	for i, n := range s.Names.ShortNames {
		check(fmt.Sprintf("/spec/names/shortNames/%d", i), object.CheckName(n))
	}
	if len(s.Versions) == 0 {
		d.add("/spec/versions", "a Definition has exactly one version")
		return false
	}
	v := s.Versions[0].Name
	if _, _, err := object.ParseAPIVersion(s.Group + "/" + v); err != nil {
		d.add("/spec/versions/0/name", fmt.Sprintf("version %q must be v<N>, v<N>alpha<M> or v<N>beta<M>", v))
		ok = false
	} else if s.Abstract && !majorVersion.MatchString(v) {
		d.add("/spec/versions/0/name", fmt.Sprintf("the version of an Interface is a major version only, such as v1, not %q", v))
		ok = false
	}
	d.kind.Version = v
	if want := s.Names.Plural + "." + s.Group; d.m.Object.Metadata.Name != want {
		d.add("/metadata/name", fmt.Sprintf("the name of a Definition is <plural>.<group>, here %q", want))
	}
	if kinds.IsReservedKey(s.Shorthand) {
		d.add("/spec/shorthand", fmt.Sprintf("shorthand %q is reserved: the short form of a workspace uses it as a key of its own", s.Shorthand))
	}
	return ok
}

// owner checks the owner of the Definition, and what an Interface and a
// data Definition leave out.
func (d *definition) owner() {
	s := d.spec
	if s.Abstract {
		d.only("/spec", d.m.Object.Spec, interfaceFields, "an Interface has no %s; it holds only group, names, versions and actions")
		actions, _ := d.m.Object.Spec["actions"].([]any)
		for i, a := range actions {
			if action, ok := a.(map[string]any); ok {
				d.only(fmt.Sprintf("/spec/actions/%d", i), action, interfaceActionFields, "an action of an Interface has no %s; it holds only name, description, inputs, outputs and traits")
			}
		}
		return
	}
	if d.p == nil {
		d.add("/spec/abstract", "the kernel brings Interfaces only: abstract Definitions")
		return
	}
	o := s.Owner
	n := 0
	for _, set := range []bool{o.Plugin != "", o.Compose, o.Data} {
		if set {
			n++
		}
	}
	if n != 1 {
		d.add("/spec/owner", fmt.Sprintf("a Definition that is not abstract has exactly one owner, plugin, compose or data; this one has %d", n))
	}
	if o.Data {
		for _, k := range dataExcluded {
			if _, ok := d.m.Object.Spec[k]; ok {
				d.add("/spec/"+k, fmt.Sprintf("a data Definition has no %s; its objects only hold data", k))
			}
		}
		if len(s.Versions) > 0 && s.Versions[0].Schema.Status != nil {
			d.add("/spec/versions/0/schema/status", "a data Definition has no status schema; the kernel writes the status of its objects from their specs")
		}
	}
	switch {
	case o.Plugin == "":
	case o.Plugin != d.p.Name():
		d.add("/spec/owner/plugin", fmt.Sprintf("owner.plugin is %q, but the Definition comes from Package %q; a plugin owns only kinds of its own Package", o.Plugin, d.p.Name()))
	case d.p.Spec.Plugin == nil:
		d.add("/spec/owner/plugin", fmt.Sprintf("Package %q has no plugin to own the kind", d.p.Name()))
	}
}

// only adds a problem for each member of m, at ptr, that is not one of
// allowed. format has a %s for the name of the member.
func (d *definition) only(ptr string, m map[string]any, allowed []string, format string) {
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if !slices.Contains(allowed, k) {
			d.add(ptr+"/"+k, fmt.Sprintf(format, k))
		}
	}
}

// references checks that the actions the Definition names exist, and the
// compensating action of each compensable action.
func (d *definition) references() {
	s := d.spec
	if s.DefaultAction != "" && d.kind.Action(s.DefaultAction) == nil {
		d.add("/spec/defaultAction", fmt.Sprintf("defaultAction names no action of the kind: %q", s.DefaultAction))
	}
	for _, l := range []struct{ field, action string }{
		{"converge", s.Lifecycle.Converge}, {"delete", s.Lifecycle.Delete}, {"adopt", s.Lifecycle.Adopt},
	} {
		if l.action != "" && d.kind.Action(l.action) == nil {
			d.add("/spec/lifecycle/"+l.field, fmt.Sprintf("lifecycle.%s names no action of the kind: %q", l.field, l.action))
		}
	}
	for i, a := range s.Actions {
		if a.Traits.Complete().Reversibility != kinds.Compensable {
			continue
		}
		at := fmt.Sprintf("/spec/actions/%d/compensate", i)
		switch c := d.kind.Action(a.Compensate); {
		case a.Compensate == "":
			d.add(at, fmt.Sprintf("action %q is compensable, so it names the action that compensates it in compensate", a.Name))
		case c == nil:
			d.add(at, fmt.Sprintf("compensate names no action of the kind: %q", a.Compensate))
		case c.Traits.Complete().Reversibility == kinds.Irreversible:
			d.add(at, fmt.Sprintf("action %q, which compensates %q, is irreversible; a compensating action never is", a.Compensate, a.Name))
		}
	}
}

// actions checks the names of the actions, what is not supported yet, and
// the permission a plugin needs to run an action as root.
func (d *definition) actions() {
	s := d.spec
	first := map[string]int{}
	for i, a := range s.Actions {
		at := fmt.Sprintf("/spec/actions/%d", i)
		if err := object.CheckName(a.Name); err != nil {
			d.add(at+"/name", fmt.Sprintf("action name: %v", err))
		} else if j, dup := first[a.Name]; dup {
			d.add(at+"/name", fmt.Sprintf("action %q is declared twice; it is first action %d", a.Name, j))
		} else {
			first[a.Name] = i
		}
		if a.Orchestrates && s.Owner.Compose {
			d.add(at+"/orchestrates", fmt.Sprintf("action %q of a Composition orchestrates; its steps run other actions already", a.Name))
		}
		d.steps(&a, at)
	}
	if s.Abstract || d.p == nil {
		return
	}
	plugin := d.p.Spec.Plugin
	if s.Owner.Plugin != d.p.Name() || plugin == nil || slices.Contains(plugin.Permissions, permissionPrivileged) {
		return
	}
	for i, a := range s.Actions {
		if a.Orchestrates {
			continue
		}
		at := fmt.Sprintf("/spec/actions/%d", i)
		if a.Traits.Complete().Privilege == kinds.PrivilegeRoot {
			d.add(at+"/traits/privilege", fmt.Sprintf("action %q can run as root, since privilege is root unless its traits say user, so the plugin of Package %q needs the permission %s", a.Name, d.p.Name(), permissionPrivileged))
		}
		for j, w := range a.TraitsWhen {
			if w.Set.Privilege == kinds.PrivilegeRoot {
				d.add(fmt.Sprintf("%s/traitsWhen/%d/set/privilege", at, j), fmt.Sprintf("action %q runs as root when this condition holds, so the plugin of Package %q needs the permission %s", a.Name, d.p.Name(), permissionPrivileged))
			}
		}
	}
}

// steps checks what goes with the steps of the action a, written at at.
func (d *definition) steps(a *kinds.Action, at string) {
	list := "steps"
	switch {
	case len(a.Steps) == 0 && len(a.Finally) == 0:
		return
	case len(a.Steps) == 0:
		list = "finally"
		d.add(at+"/finally", fmt.Sprintf("action %q has finally without steps; what runs last goes in steps", a.Name))
	}
	if !d.spec.Owner.Compose && !d.spec.Abstract {
		d.add(at+"/"+list, fmt.Sprintf("action %q has steps, which only a kind with owner: { compose: true } has", a.Name))
	}
	for _, f := range []struct {
		name string
		set  bool
	}{{"timeout", a.Timeout != ""}, {"timeoutFrom", a.TimeoutFrom != nil}, {"maxTimeout", a.MaxTimeout != ""}} {
		if f.set {
			d.add(at+"/"+f.name, fmt.Sprintf("action %q has steps, each of which has a timeout of its own, so it has no %s", a.Name, f.name))
		}
	}
}

// schemas compiles the schemas of the Definition, keeps those of the spec
// and the status of its objects and of the inputs and outputs of its
// actions, and takes the digest of its schema.
func (d *definition) schemas() {
	s := d.spec
	written := map[string]any{}
	if vs, _ := d.m.Object.Spec["versions"].([]any); len(vs) > 0 {
		if v, _ := vs[0].(map[string]any); v != nil {
			if w, ok := v["schema"].(map[string]any); ok {
				written = w
			}
		}
	}
	digest, err := schema.Digest(written)
	if err != nil {
		d.add("/spec/versions/0/schema", err.Error())
	}
	d.kind.SchemaDigest = digest
	if len(s.Versions) > 0 {
		v := s.Versions[0].Schema
		if v.Spec != nil {
			d.kind.Schema = d.compile("/spec/versions/0/schema/spec", v.Spec, roleSpec)
		} else {
			// Without a spec schema, the objects of the kind have no fields.
			d.kind.Schema = d.compile("/spec/versions/0/schema", map[string]any{"type": "object", "properties": map[string]any{}}, roleSpec)
		}
		if d.kind.Schema != nil {
			if ptr, ok := d.kind.Schema.RootProperties()["metadata"]; ok {
				d.add("/spec/versions/0/schema/spec"+ptr, "the spec of a kind has no member named metadata, which the short form keeps for labels and annotations")
			}
		}
		if v.Status != nil {
			d.kind.StatusOutputs = d.compile("/spec/versions/0/schema/status", v.Status, roleStatus)
		}
	}
	for i, a := range s.Actions {
		info := d.kind.info(a.Name)
		if a.Inputs != nil {
			info.inputs = d.compile(fmt.Sprintf("/spec/actions/%d/inputs", i), a.Inputs, roleInputs)
		}
		// The outputs of an action of a Composition map output names to
		// templates over its steps, which install checks with the steps.
		if a.Outputs != nil && !s.Owner.Compose {
			info.outputs = d.compile(fmt.Sprintf("/spec/actions/%d/outputs", i), a.Outputs, roleOutputs)
		}
	}
	for i, e := range s.Events {
		if e.Schema != nil {
			d.compile(fmt.Sprintf("/spec/events/%d/schema", i), e.Schema, roleEvent)
		}
	}
}

// compile compiles the schema doc written at ptr, which plays role, and
// adds its problems and each format that is not supported yet: the formats
// of files and folders serve only the spec of a kind. It returns nil when
// the schema does not compile.
func (d *definition) compile(ptr string, doc map[string]any, role schemaRole) *schema.Schema {
	s, err := schema.Compile(doc)
	if err != nil {
		if se, ok := errors.AsType[*schema.Error](err); ok {
			for _, p := range se.Problems {
				d.add(ptr+p.Pointer, p.Message)
			}
		} else {
			d.add(ptr, err.Error())
		}
		return nil
	}
	for _, u := range s.Uses("format") {
		if f, _ := u.Value.(string); role != roleSpec && (f == "up1x-file" || f == "up1x-dir") {
			d.add(ptr+u.Pointer, fmt.Sprintf("format %s is not supported yet outside the spec of a kind", f))
		}
	}
	d.kind.schemas = append(d.kind.schemas, written{ptr: ptr, schema: s, role: role})
	return s
}
