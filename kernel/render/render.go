package render

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/overlay"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/value"
)

// FieldManagerRootFiles is the field manager of what the root files of a
// workspace declare.
const FieldManagerRootFiles = "up1x.yaml"

// packageManagerPrefix starts the field manager of the built-in objects of
// a Package: package/<name>.
const packageManagerPrefix = "package/"

// fromAPI reports whether the field manager m writes through the API: it is
// neither the root files nor a Package. An unknown field manager counts as
// the API.
func fromAPI(m string) bool {
	return m != FieldManagerRootFiles && !strings.HasPrefix(m, packageManagerPrefix)
}

// ReasonRefsNotReady is the reason of the condition Ready=False of an
// object that reads the outputs of objects that have written none yet, or
// that refers to objects that do not exist.
const ReasonRefsNotReady = "RefsNotReady"

// Owners says which field manager owns each part of a declared object:
// the object itself, and each top-level field of its spec and each key of
// its labels and annotations. A part without an owner counts as written
// through the API.
type Owners struct {
	// Object is the field manager that declared the object: the root files,
	// a Package for its built-in objects, or one that writes through the
	// API.
	Object      string
	Spec        map[string]string
	Labels      map[string]string
	Annotations map[string]string
}

// Project is what expressions read of the Project of the workspace.
type Project struct {
	Name     string
	Timezone string
	Profile  string
}

func (p Project) value() map[string]any {
	return map[string]any{"name": p.Name, "timezone": p.Timezone, "profile": p.Profile}
}

// Input is an object to render.
type Input struct {
	// Object is the object as declared, with the Overlays that target it
	// applied, as overlay.Set.Apply gives it.
	Object object.Object
	// Overlays are the Overlays that patched it, in the order they applied.
	Overlays []overlay.Applied
	// Owners are the field managers of the declared object.
	Owners Owners
}

// Target is an object that another one refers to, as render reads it.
type Target struct {
	// Object is the object with its status.
	Object object.Object
	// Digest is the digest of its effective spec, or empty when it has not
	// been rendered.
	Digest string
	// Contribution is how writes through the API shaped it, as its own
	// rendering found.
	Contribution []Contribution
}

// Objects finds the objects that an object refers to.
type Objects interface {
	// Get returns the object of the kind k named name, and false when there
	// is none.
	Get(ctx context.Context, k *catalog.Kind, name string) (Target, bool, error)
	// Kinds returns the kinds from Packages that have an object named name.
	Kinds(ctx context.Context, name string) ([]*catalog.Kind, error)
}

// Renderer renders the objects of a workspace.
type Renderer struct {
	Catalog *catalog.Catalog
	Project Project
	Objects Objects
}

// ObjectRef names an object by its apiVersion, kind and name.
type ObjectRef struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
}

func refTo(k *catalog.Kind, name string) ObjectRef {
	return ObjectRef{APIVersion: k.APIVersion(), Kind: k.Names.Kind, Name: name}
}

// Key returns the key of the object, which is in the default namespace.
func (r ObjectRef) Key() object.Key {
	return object.Key{APIVersion: r.APIVersion, Kind: r.Kind, Namespace: object.DefaultNamespace, Name: r.Name}
}

// String returns the object as <apiVersion>/<Kind>/<name>.
func (r ObjectRef) String() string {
	return r.APIVersion + "/" + r.Kind + "/" + r.Name
}

func compareRefs(a, b ObjectRef) int {
	return strings.Compare(a.String(), b.String())
}

// Error lists what is wrong with an object, each problem at the JSON
// Pointer of the value it is about within the object, such as /spec/image.
type Error struct {
	Problems []schema.Problem
}

// Error implements the error interface.
func (e *Error) Error() string {
	s := make([]string, len(e.Problems))
	for i, p := range e.Problems {
		s[i] = p.String()
	}
	return strings.Join(s, "; ")
}

// problems collects problems.
type problems []schema.Problem

func (ps *problems) add(ptr, format string, args ...any) {
	*ps = append(*ps, schema.Problem{Pointer: ptr, Message: fmt.Sprintf(format, args...)})
}

func (ps problems) err() error {
	ve, ok := errors.AsType[*schema.ValidationError](schema.NewValidationError(ps))
	if !ok {
		return nil
	}
	return &Error{Problems: ve.Problems}
}

// NotReadyError reports an object whose effective spec reads the outputs of
// objects that have written none yet, or that do not exist. The object is
// not ready, with the reason RefsNotReady, until they write them.
type NotReadyError struct {
	// Refs are the keys of refs whose objects are not ready, sorted.
	Refs []string
}

// Error implements the error interface.
func (e *NotReadyError) Error() string {
	return "the objects it reads the outputs of have none yet: " + strings.Join(e.Refs, ", ")
}

// Prepared is an object that Prepare has checked, ready to render.
type Prepared struct {
	r    *Renderer
	in   Input
	kind *catalog.Kind
	// spec is the declared spec with the defaults of the schema filled in
	// and the nulls it does not accept dropped.
	spec map[string]any
	// templates holds the compiled templates of the spec, by the JSON
	// Pointer of their values within the spec.
	templates map[string]*expr.Template
	// refs maps each key of refs that the templates use to the kind and
	// name of the object it names.
	refs      map[string]keyTarget
	dependsOn []ObjectRef
}

// keyTarget is the object that a key of refs names.
type keyTarget struct {
	kind *catalog.Kind
	name string
}

// Kind returns the kind of the object.
func (p *Prepared) Kind() *catalog.Kind {
	return p.kind
}

// DependsOn returns the objects that the object depends on as far as its
// declared spec shows, sorted: those whose outputs its templates read and
// those its fields with x-up1x-ref name literally.
func (p *Prepared) DependsOn() []ObjectRef {
	return slices.Clone(p.dependsOn)
}

// Prepare checks the object in and compiles the templates of its spec. It
// reads no object but those that a key of refs written as a name alone may
// name, to find their kind.
func (r *Renderer) Prepare(ctx context.Context, in Input) (*Prepared, error) {
	obj := in.Object
	k, err := r.Catalog.ForObject(obj.APIVersion, obj.Kind)
	if err != nil {
		return nil, &Error{Problems: []schema.Problem{{Pointer: "/kind", Message: err.Error()}}}
	}
	if k.Abstract() {
		return nil, &Error{Problems: []schema.Problem{{Pointer: "/kind", Message: fmt.Sprintf("%s is an Interface, which has no objects of its own", k.Name())}}}
	}
	p := &Prepared{r: r, in: in, kind: k, templates: map[string]*expr.Template{}, refs: map[string]keyTarget{}}
	if k.Schema == nil {
		// A kernel kind: its manifests are checked when they are loaded, and
		// its spec is effective as it is declared.
		p.spec, _ = value.Clone(obj.Spec).(map[string]any)
		return p, nil
	}
	spec := obj.Spec
	if spec == nil {
		spec = map[string]any{}
	}
	p.spec, _ = k.Schema.Normalize(spec, nil).(map[string]any)
	var ps problems
	env := expr.Spec(expr.Options{}, func(key string) (*schema.Schema, error) { return p.refType(ctx, key) })
	p.compileTemplates(env, p.spec, "/spec", &ps)
	deps := map[ObjectRef]bool{}
	for _, t := range p.refs {
		deps[refTo(t.kind, t.name)] = true
	}
	walk(k.Schema.Root(), p.spec, "", func(n schema.Node, v any, ptr string) bool {
		if _, isTemplate := p.templates[ptr]; isTemplate {
			return false
		}
		spec, ok := refSpec(n)
		if !ok {
			return true
		}
		for _, item := range refItems(spec, v) {
			if t, err := r.resolveRef(spec, item); err == nil {
				deps[t] = true
			}
		}
		return false
	})
	p.dependsOn = slices.SortedFunc(maps.Keys(deps), compareRefs)
	if err := ps.err(); err != nil {
		return nil, err
	}
	return p, nil
}

// compileTemplates compiles each string value of v that is a template,
// with v at the JSON Pointer base within the object.
func (p *Prepared) compileTemplates(env *expr.Env, v any, base string, ps *problems) {
	walk(schema.Node{}, v, "", func(_ schema.Node, v any, ptr string) bool {
		s, ok := v.(string)
		if !ok || !expr.IsTemplate(s) {
			return true
		}
		t, err := expr.CompileTemplate(env, s)
		if err != nil {
			ps.add(base+ptr, "%v", err)
			return false
		}
		p.templates[ptr] = t
		return false
	})
}

// refType resolves the key of refs key for the type check of a template,
// and records the object it names.
func (p *Prepared) refType(ctx context.Context, key string) (*schema.Schema, error) {
	if t, ok := p.refs[key]; ok {
		return t.kind.StatusOutputs, nil
	}
	k, name, err := p.r.resolveKey(ctx, key)
	if err != nil {
		return nil, err
	}
	p.refs[key] = keyTarget{kind: k, name: name}
	return k.StatusOutputs, nil
}

// Result is a rendered object.
type Result struct {
	Rendered
	// Kind is the kind of the object.
	Kind *catalog.Kind
	// Spec is the effective spec.
	Spec map[string]any
	// DependsOn are the objects that the rendering depends on, sorted: those
	// whose outputs the templates read, and those that fields with
	// x-up1x-ref name.
	DependsOn []ObjectRef
	// Data is the status that the kernel writes for an object of a data
	// kind, or nil for an object of another kind.
	Data *Data
	// inputs holds the compiled inputs schemas that actions take from the
	// spec, by action.
	inputs map[string]*schema.Schema
}

// Data is the status the kernel writes for an object of a data kind.
type Data struct {
	// Ready is the condition Ready: True, or False with the reason
	// RefsNotReady when a field with x-up1x-ref names an object that does
	// not exist. Its time of transition is left to the caller.
	Ready object.Condition
	// Outputs are the status.outputs: the effective spec without the fields
	// that the schema marks with x-up1x-sensitive.
	Outputs map[string]any
}

// Inputs returns the schema of the inputs of a Run of the action, when the
// action takes it from the spec through inputsFrom, or the one its
// Definition writes. It is nil when there is none.
func (res *Result) Inputs(action string) *schema.Schema {
	if s, ok := res.inputs[action]; ok {
		return s
	}
	return res.Kind.Inputs(action)
}

// Render renders the prepared object with the objects it depends on as
// Objects gives them now. An object that reads the outputs of an object
// that has none yet gives a *NotReadyError.
func (p *Prepared) Render(ctx context.Context) (*Result, error) {
	k := p.kind
	res := &Result{Kind: k}
	if k.Schema == nil {
		res.Spec = p.spec
		if res.Spec == nil {
			res.Spec = map[string]any{}
		}
		return res, p.finish(ctx, res, nil)
	}
	targets, notReady, err := p.refTargets(ctx)
	if err != nil {
		return nil, err
	}
	if len(notReady) > 0 {
		return nil, &NotReadyError{Refs: notReady}
	}
	vars := map[string]any{"project": p.r.Project.value()}
	refsVar := map[string]any{}
	for key, t := range targets {
		refsVar[key] = refValue(t.Object)
	}
	vars["refs"] = refsVar
	var ps problems
	values := map[string]any{}
	for _, ptr := range slices.Sorted(maps.Keys(p.templates)) {
		v, err := p.templates[ptr].Eval(vars)
		if err != nil {
			ps.add("/spec"+ptr, "%v", err)
			continue
		}
		values[ptr] = v
	}
	if err := ps.err(); err != nil {
		return nil, err
	}
	// The values of the templates are normalized as the declared spec was:
	// a null that the schema does not accept is dropped, and the defaults
	// inside them are filled in.
	res.Spec, _ = k.Schema.Normalize(replace(p.spec, "", values), isUnknown).(map[string]any)
	p.validate(res.Spec, &ps)
	refs := p.references(ctx, res.Spec, &ps)
	if err := ps.err(); err != nil {
		return nil, err
	}
	for _, key := range slices.Sorted(maps.Keys(targets)) {
		t := p.refs[key]
		obj := targets[key].Object
		res.References = append(res.References, Reference{
			Via: ViaRefs, Key: key, Object: refTo(t.kind, t.name), UID: obj.Metadata.UID, Digest: targets[key].Digest,
		})
	}
	res.References = append(res.References, refs...)
	if err := p.actions(res); err != nil {
		return nil, err
	}
	if k.Spec.Owner.Data {
		res.Data = dataStatus(k, res.Spec, refs)
	}
	return res, p.finish(ctx, res, targets)
}

// refTargets reads the objects that the keys of refs name. It returns the
// keys whose objects do not exist or have no outputs yet, sorted.
func (p *Prepared) refTargets(ctx context.Context) (map[string]Target, []string, error) {
	targets := map[string]Target{}
	var notReady []string
	for _, key := range slices.Sorted(maps.Keys(p.refs)) {
		kt := p.refs[key]
		t, ok, err := p.r.Objects.Get(ctx, kt.kind, kt.name)
		if err != nil {
			return nil, nil, fmt.Errorf("read %s: %w", refTo(kt.kind, kt.name), err)
		}
		if !ok || outputsOf(t.Object) == nil {
			notReady = append(notReady, key)
			continue
		}
		targets[key] = t
	}
	return targets, notReady, nil
}

// outputsOf returns the status.outputs of obj, or nil when it has written
// none.
func outputsOf(obj object.Object) map[string]any {
	outputs, _ := obj.Status["outputs"].(map[string]any)
	return outputs
}

// refValue returns what refs gives for obj: its apiVersion, kind, name, UID
// and outputs, and nothing else of it.
func refValue(obj object.Object) map[string]any {
	return map[string]any{
		"apiVersion": obj.APIVersion,
		"kind":       obj.Kind,
		"metadata":   map[string]any{"name": obj.Metadata.Name, "uid": obj.Metadata.UID},
		"status":     map[string]any{"outputs": value.Clone(outputsOf(obj))},
	}
}

// validate validates the effective spec against the schema of the kind,
// and checks that each value marked x-up1x-sensitive is a reference to a
// Secret. A value that is not known yet is not validated.
func (p *Prepared) validate(spec map[string]any, ps *problems) {
	// skip holds the values whose problems the schema need not report: those
	// not known yet, and sensitive values written as they are, which are
	// reported here.
	var skip []string
	walk(p.kind.Schema.Root(), spec, "", func(n schema.Node, v any, ptr string) bool {
		if isUnknown(v) {
			skip = append(skip, ptr)
			return false
		}
		if n.Flag(catalog.KeywordSensitive) && !isSecretRef(v) {
			ps.add("/spec"+ptr, "%s", sensitiveLiteral)
			skip = append(skip, ptr)
			return false
		}
		return true
	})
	err := p.kind.Schema.Validate(spec)
	if err == nil {
		return
	}
	ve, ok := errors.AsType[*schema.ValidationError](err)
	if !ok {
		ps.add("/spec", "%v", err)
		return
	}
	for _, prob := range ve.Problems {
		if slices.ContainsFunc(skip, func(u string) bool { return prob.Pointer == u || strings.HasPrefix(prob.Pointer, u+"/") }) {
			continue
		}
		*ps = append(*ps, schema.Problem{Pointer: "/spec" + prob.Pointer, Message: prob.Message})
	}
}

// sensitiveLiteral is the problem of a sensitive value written as it is.
const sensitiveLiteral = "a sensitive value is never written as it is; use {secret, key} to refer to the key of a Secret that holds it"

// isUnknown reports whether v stands for a value that is not known yet.
func isUnknown(v any) bool {
	_, ok := expr.Unknown(v)
	return ok
}

// isSecretRef reports whether v refers to the key of a Secret: an object
// with the strings secret and key and nothing else.
func isSecretRef(v any) bool {
	m, ok := v.(map[string]any)
	if !ok || len(m) != 2 {
		return false
	}
	secret, ok1 := m["secret"].(string)
	key, ok2 := m["key"].(string)
	return ok1 && ok2 && secret != "" && key != ""
}

// finish derives the digest, the labels and annotations with their
// origins, and how writes through the API shaped the object, from res and
// the objects targets that its templates read.
func (p *Prepared) finish(ctx context.Context, res *Result, targets map[string]Target) error {
	digest, err := jcs.Digest(res.Spec)
	if err != nil {
		return fmt.Errorf("digest the effective spec: %w", err)
	}
	res.Digest = digest
	res.Labels, res.Annotations = p.origins()
	res.APIContribution = p.contribution(ctx, res, targets)
	deps := map[ObjectRef]bool{}
	for _, ref := range res.References {
		deps[ref.Object] = true
	}
	res.DependsOn = slices.SortedFunc(maps.Keys(deps), compareRefs)
	return nil
}

// origins returns the labels and annotations of the object, each with
// where it comes from: the field manager that declares it, or the Overlay
// that adds it.
func (p *Prepared) origins() (labels, annotations map[string]Entry) {
	meta := p.in.Object.Metadata
	labels = map[string]Entry{}
	for k, v := range meta.Labels {
		origin := Origin{FieldManager: p.in.Owners.Labels[k]}
		if _, declared := p.in.Owners.Labels[k]; !declared {
			// An Overlay only adds labels, so the first that writes the key
			// adds it.
			if i := slices.IndexFunc(p.in.Overlays, func(a overlay.Applied) bool { return slices.Contains(a.Labels, k) }); i >= 0 {
				origin = Origin{Overlay: p.in.Overlays[i].Name, OverlayOrigin: p.in.Overlays[i].Origin}
			}
		}
		labels[k] = Entry{Value: v, Origin: origin}
	}
	annotations = map[string]Entry{}
	for k, v := range meta.Annotations {
		origin := Origin{FieldManager: p.in.Owners.Annotations[k]}
		// An Overlay may change an annotation, so the last that writes the
		// key sets it.
		for _, a := range p.in.Overlays {
			if slices.Contains(a.Annotations, k) {
				origin = Origin{Overlay: a.Name, OverlayOrigin: a.Origin}
			}
		}
		annotations[k] = Entry{Value: v, Origin: origin}
	}
	return labels, annotations
}

// contribution returns how writes through the API shaped the object: its
// declaration, when it is written through the API, the top-level fields of
// its declared spec that a field manager of the API owns, the Overlays written through the API that patch it, and the
// objects it refers to that writes through the API shaped. It reads the
// objects that fields with x-up1x-ref name again, for their contribution.
func (p *Prepared) contribution(ctx context.Context, res *Result, targets map[string]Target) []Contribution {
	var out []Contribution
	if m := p.in.Owners.Object; fromAPI(m) {
		out = append(out, Contribution{DeclaredBy: m})
	}
	for _, field := range slices.Sorted(maps.Keys(p.in.Object.Spec)) {
		if m := p.in.Owners.Spec[field]; fromAPI(m) {
			out = append(out, Contribution{Field: field, FieldManager: m})
		}
	}
	for _, a := range p.in.Overlays {
		if a.Origin == overlay.OriginAPI {
			out = append(out, Contribution{Overlay: a.Name})
		}
	}
	seen := map[ObjectRef]bool{}
	for _, ref := range res.References {
		if seen[ref.Object] || ref.Missing {
			continue
		}
		seen[ref.Object] = true
		t, ok := targets[ref.Key]
		if ref.Via != ViaRefs {
			ok = false
			if k, err := p.r.Catalog.ForObject(ref.Object.APIVersion, ref.Object.Kind); err == nil {
				t, ok, _ = p.r.Objects.Get(ctx, k, ref.Object.Name)
			}
		}
		if ok && len(t.Contribution) > 0 {
			out = append(out, Contribution{Ref: new(ref.Object), Via: new(t.Contribution[0])})
		}
	}
	return out
}

// singularOf returns the singular name of the kind k, as keys of refs and
// fields with x-up1x-ref write it: names.singular, or the Kind in lowercase
// when the Definition writes no singular.
func singularOf(k *catalog.Kind) string {
	if k.Names.Singular != "" {
		return k.Names.Singular
	}
	return strings.ToLower(k.Names.Kind)
}

// kindByName returns the kind from a Package, not an Interface, that the
// kind part of a key or a reference names: <singular> or
// <singular>.<group>.
func (r *Renderer) kindByName(name string) (*catalog.Kind, error) {
	singular, group, qualified := strings.Cut(name, ".")
	var found []*catalog.Kind
	for _, k := range r.Catalog.Kinds() {
		if k.Origin != kinds.OriginPackage || k.Abstract() || singularOf(k) != singular {
			continue
		}
		if qualified && k.Group != group {
			continue
		}
		found = append(found, k)
	}
	switch len(found) {
	case 0:
		return nil, fmt.Errorf("no kind from a Package is named %q; write the singular name of a kind, maybe with its group, such as service or service.runtime.example.com", name)
	case 1:
		return found[0], nil
	}
	forms := make([]string, len(found))
	for i, k := range found {
		forms[i] = singularOf(k) + "." + k.Group
	}
	slices.Sort(forms)
	return nil, fmt.Errorf("%q may be any of %s; write the kind with its group", name, strings.Join(forms, ", "))
}

// resolveKey returns the kind and name of the object that the key of refs
// names: <kind>/<name>, with the kind as kindByName reads it, or a name
// alone that exactly one object of a kind from a Package has.
func (r *Renderer) resolveKey(ctx context.Context, key string) (*catalog.Kind, string, error) {
	kindName, name, qualified := strings.Cut(key, "/")
	if !qualified {
		name = kindName
	}
	if err := object.CheckName(name); err != nil {
		return nil, "", fmt.Errorf("the key of refs is <kind>/<name> or <name>: %w", err)
	}
	if qualified {
		k, err := r.kindByName(kindName)
		return k, name, err
	}
	ks, err := r.Objects.Kinds(ctx, name)
	if err != nil {
		return nil, "", err
	}
	switch len(ks) {
	case 0:
		return nil, "", fmt.Errorf("no object is named %q; write the key as <kind>/<name>", name)
	case 1:
		return ks[0], name, nil
	}
	forms := make([]string, len(ks))
	for i, k := range ks {
		forms[i] = singularOf(k) + "/" + name
	}
	slices.Sort(forms)
	return nil, "", fmt.Errorf("objects of several kinds are named %q: %s; write the key with its kind", name, strings.Join(forms, ", "))
}
