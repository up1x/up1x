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
	"github.com/up1x/up1x/kernel/similar"
	"github.com/up1x/up1x/kernel/store"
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

// ReasonRenderFailed is the reason of the condition Ready=False of an object
// that rendered before, or waited, and does not render now for another
// reason: it reads an output that is not there, say, or its schema refuses
// one.
const ReasonRenderFailed = "RenderFailed"

// Reason returns why an object does not render, as err from rendering it
// tells: ReasonRefsNotReady, ReasonRenderFailed, or "" when err is nil or not
// about the object, such as one of the store.
func Reason(err error) string {
	if _, ok := errors.AsType[*NotReadyError](err); ok {
		return ReasonRefsNotReady
	}
	_, invalid := errors.AsType[*Error](err)
	_, template := errors.AsType[*expr.ValueError](err)
	_, cycle := errors.AsType[*CycleError](err)
	if invalid || template || cycle {
		return ReasonRenderFailed
	}
	return ""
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
	Owners store.Owners
	// Calls are the static calls that the plugin of an orchestrator named
	// for the effective spec whose digest is CallsFor. They are known only
	// when CallsFor is set.
	Calls    []StaticCall
	CallsFor string
	// Composed are the children of a Composition as its latest rendering kept
	// them.
	Composed []ChildEntry
	// Files are the files and folders that the latest rendering read, as
	// store.Record keeps them. A Renderer without a FileReader takes them
	// from here.
	Files map[string]any
	// Stored, when set, is what the latest rendering derived, and the spec, labels and
	// annotations of Object are those that it gave: they render as they are, but for the
	// defaults of a schema that changed since, whatever the object is declared as and
	// whichever Overlays target it by now.
	Stored *Rendered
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
	// Labels are its labels with their origins, as its own rendering found.
	Labels map[string]Entry
	// Actions holds what its actions are for it, as its own rendering
	// found.
	Actions map[string]Action
	// Effective is its effective spec, and Files the files and folders that
	// it holds.
	Effective map[string]any
	Files     map[string]any
	// Calls, CallsFor and Composed are those of Input, as its own rendering kept
	// them.
	Calls    []StaticCall
	CallsFor string
	Composed []ChildEntry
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
	// Files reads the files and folders that the specs name. Without it,
	// they are as the latest rendering read them, which Input.Files holds.
	Files FileReader
	// ForDelete renders each child of a Composition that exists with the
	// effective spec that the store holds, which is what there is to delete,
	// rather than with what its template gives now, unless its schema does not
	// take that any more. One that does not exist is not rendered: see
	// Child.Absent.
	ForDelete bool
	// Cycles renders a Composition whose children depend on each other in a cycle
	// too, which is otherwise an error, but no matter to a delete.
	Cycles bool
	// Stored is the UID of an object that, when it is a child of a Composition,
	// is rendered with the effective spec that the store holds, which is what a
	// plugin gets, until its parent converges. One that would render as anything
	// else is an error.
	Stored string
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
	// Contribution is how writes through the API shaped the object, as far
	// as its declaration and the objects it reads or refers to that exist
	// show. The caller keeps it as the APIContribution of the object, so
	// that the objects that refer to it see it while it waits.
	Contribution []Contribution
	// Files are the files and folders that the object names by paths known
	// already, by files.Key, when the Renderer reads them: what the caller
	// adds to the Files of the object, for the rendering once it is ready.
	Files map[string]any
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
	// and the nulls it does not accept dropped, with its templates compiled.
	spec *expr.Values
	// refs maps each key of refs that the templates use to the kind and
	// name of the object it names.
	refs      map[string]keyTarget
	dependsOn []ObjectRef
	// child is set for a child of a Composition.
	child *childOf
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
	return r.prepare(ctx, in, nil)
}

// prepare prepares in, which is a child of a Composition when child is set.
// The spec of a child is the value its template gives: it is data, so text
// in it that looks like a template stays text.
func (r *Renderer) prepare(ctx context.Context, in Input, child *childOf) (*Prepared, error) {
	obj := in.Object
	k, err := r.Catalog.ForObject(obj.APIVersion, obj.Kind)
	if err != nil {
		return nil, &Error{Problems: []schema.Problem{{Pointer: "/kind", Message: err.Error()}}}
	}
	if k.Abstract() {
		return nil, &Error{Problems: []schema.Problem{{Pointer: "/kind", Message: fmt.Sprintf("%s is an Interface, which has no objects of its own", k.Name())}}}
	}
	p := &Prepared{r: r, in: in, kind: k, refs: map[string]keyTarget{}, child: child}
	if k.Schema == nil {
		// A kernel kind: its manifests are checked when they are loaded, and
		// its spec is effective as it is declared.
		spec, _ := value.Clone(obj.Spec).(map[string]any)
		if spec == nil {
			spec = map[string]any{}
		}
		p.spec = expr.PlainValues(spec)
		return p, nil
	}
	spec := obj.Spec
	if spec == nil {
		spec = map[string]any{}
	}
	switch {
	case in.Stored != nil:
		if err := p.restore(spec); err != nil {
			return nil, err
		}
	case child != nil:
		p.spec = expr.PlainValues(p.normalize(spec))
	default:
		env := expr.Spec(expr.Options{}, func(key string) (*schema.Schema, error) { return p.refType(ctx, key) })
		v := k.Schema.Normalize(spec, nil)
		if p.spec, err = expr.CompileValues(env, v, catalog.PlainFields(k.Schema.Root(), v)...); err != nil {
			return nil, specError(err)
		}
	}
	deps := map[ObjectRef]bool{}
	for _, t := range p.refs {
		deps[refTo(t.kind, t.name)] = true
	}
	for _, ref := range r.callTargets(in) {
		deps[ref] = true
	}
	walk(k.Schema.Root(), p.spec.Value(), "", func(n schema.Node, v any, ptr string) bool {
		if p.spec.Template(ptr) {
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
	return p, nil
}

// restore takes spec, the effective spec of the latest rendering, as that of p, with the
// objects whose outputs its templates read then.
func (p *Prepared) restore(spec map[string]any) error {
	spec, err := filePaths(p.kind, spec)
	if err != nil {
		return err
	}
	p.spec = expr.PlainValues(p.normalize(spec))
	for _, ref := range p.in.Stored.References {
		if ref.Via != ViaRefs {
			continue
		}
		k, err := p.r.Catalog.ForObject(ref.Object.APIVersion, ref.Object.Kind)
		if err != nil {
			return &Error{Problems: []schema.Problem{{Message: err.Error()}}}
		}
		p.refs[ref.Key] = keyTarget{kind: k, name: ref.Object.Name}
	}
	return nil
}

// specError returns err, an error about the templates of a spec, with its
// problems at their JSON Pointers within the object.
func specError(err error) error {
	ve, ok := errors.AsType[*expr.ValueError](err)
	if !ok {
		return err
	}
	var ps problems
	for _, prob := range ve.Problems {
		ps.add("/spec"+prob.Pointer, "%s", prob.Message)
	}
	return ps.err()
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
	// Called holds, sorted, the objects outside a Composition that the
	// orchestrators in it call, and that nothing in it refers to.
	Called []ObjectRef
	// Status is the status that the kernel writes for an object of a kind
	// that it owns, a data kind or a Composition, or nil for an object of
	// another kind.
	Status *Status
	// Children are the objects that a Composition renders, in the order of
	// its compose list.
	Children []*Child
	// childOrder is what ChildOrder returns.
	childOrder []*Child
	// Files are the files and folders that the effective spec holds, and
	// those of its children, by files.Key, as store.Record keeps them.
	Files map[string]any
	// inputs holds the compiled inputs schemas that actions take from the
	// spec, by action.
	inputs map[string]*schema.Schema
}

// Status is the status the kernel writes for an object of a kind that it
// owns.
type Status struct {
	// Ready is the condition Ready. For a data object it is True, or False
	// with the reason RefsNotReady when a field with x-up1x-ref names an
	// object that does not exist. For a Composition it is True when its
	// children are ready, as composeStatus.ready says, and False with the
	// reason ChildrenNotReady otherwise. Its time of transition is left to
	// the caller.
	Ready object.Condition
	// Outputs are the status.outputs. For a data object they are the
	// effective spec without the fields that the schema marks with
	// x-up1x-sensitive. For a Composition they are what composeStatus.outputs
	// gives, or nil while a value it reads is not known yet.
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
		res.Spec, _ = p.spec.Value().(map[string]any)
		if err := p.describe(ctx, res, nil); err != nil {
			return nil, err
		}
		return res, p.digest(res)
	}
	targets, notReady, err := p.refTargets(ctx)
	if err != nil {
		return nil, err
	}
	if len(notReady) > 0 {
		c, err := p.Contribution(ctx)
		if err != nil {
			return nil, err
		}
		read, err := p.WaitingFiles(ctx)
		if err != nil {
			return nil, err
		}
		return nil, &NotReadyError{Refs: notReady, Contribution: c, Files: read}
	}
	vars := map[string]any{"project": p.r.Project.value()}
	refsVar := map[string]any{}
	for key, t := range targets {
		refsVar[key] = refValue(t.Object)
	}
	vars["refs"] = refsVar
	spec, err := p.spec.Eval(p.kind.Schema, vars)
	if err != nil {
		return nil, specError(err)
	}
	// The values of the templates are normalized as the declared spec was:
	// a null that the schema does not accept is dropped, and the defaults
	// inside them are filled in.
	res.Spec, _ = p.normalize(spec).(map[string]any)
	var ps problems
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
	if err := p.describe(ctx, res, targets); err != nil {
		return nil, err
	}
	if err := p.calls(ctx, res, &ps); err != nil {
		return nil, err
	}
	if err := ps.err(); err != nil {
		return nil, err
	}
	comp := k.Composition()
	if comp != nil {
		if err := p.renderChildren(ctx, res, comp); err != nil {
			return nil, err
		}
	}
	if err := p.actions(ctx, res); err != nil {
		return nil, err
	}
	if comp != nil {
		res.Lifecycle = lifecycleTraits(res)
	}
	// The paths of files are validated as they are written; the effective
	// spec holds what the files hold.
	if err := p.readFiles(ctx, res, &ps); err != nil {
		return nil, err
	}
	if err := ps.err(); err != nil {
		return nil, err
	}
	mergeFiles(res)
	if k.Spec.Owner.Data {
		res.Status = dataStatus(k, res.Spec, refs)
	}
	return res, p.digest(res)
}

// normalize returns the spec v with the defaults of the schema filled in and the nulls
// it does not accept dropped, unless p is a child that is left, whose spec stays as it is.
func (p *Prepared) normalize(v any) any {
	if p.left() {
		return v
	}
	return p.kind.Schema.Normalize(v, isUnknown)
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
		// Outputs that hold a value not known yet are not ready either.
		if !ok || outputsOf(t.Object) == nil || expr.ContainsUnknown(outputsOf(t.Object)) {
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
// Secret. A value that is not known yet is not validated, and of a child that is left
// only the values with that mark are.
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
	if p.left() {
		return
	}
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

// describe derives the labels and annotations of res with their origins,
// how writes through the API shaped the object, and what it depends on,
// from its references and the objects targets that its templates read.
func (p *Prepared) describe(ctx context.Context, res *Result, targets map[string]Target) error {
	res.Labels, res.Annotations = p.origins()
	known := map[ObjectRef]Target{}
	for key, t := range targets {
		known[refTo(p.refs[key].kind, p.refs[key].name)] = t
	}
	var refs []ObjectRef
	for _, ref := range res.References {
		if !ref.Missing {
			refs = append(refs, ref.Object)
		}
	}
	c, err := p.refContribution(ctx, p.ownContribution(), refs, known)
	if err != nil {
		return err
	}
	res.APIContribution = c
	deps := map[ObjectRef]bool{}
	for _, ref := range res.References {
		deps[ref.Object] = true
	}
	res.DependsOn = slices.SortedFunc(maps.Keys(deps), compareRefs)
	return nil
}

// digest derives the digest of the effective spec of res, which for a
// Composition covers the effective specs of its children.
func (p *Prepared) digest(res *Result) error {
	if p.kind.Composition() != nil {
		d, err := compositeDigest(res.Spec, res.Children)
		res.Digest = d
		return err
	}
	d, err := jcs.Digest(res.Spec)
	if err != nil {
		return fmt.Errorf("digest the effective spec: %w", err)
	}
	res.Digest = d
	return nil
}

// origins returns the labels and annotations of the object, each with
// where it comes from: the field manager that declares it, or the Overlay
// that adds it.
func (p *Prepared) origins() (labels, annotations map[string]Entry) {
	if p.child != nil {
		return maps.Clone(p.child.labels), map[string]Entry{}
	}
	if s := p.in.Stored; s != nil {
		return maps.Clone(s.Labels), maps.Clone(s.Annotations)
	}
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

// ownContribution returns how writes through the API shaped the object
// itself: for a child of a Composition, as they shaped its parent, and for
// another object, as they shaped its declaration.
func (p *Prepared) ownContribution() []Contribution {
	if s := p.in.Stored; s != nil {
		// An Overlay that wrote it through the API may be gone by now. What it refers to
		// adds its own as it is now.
		return slices.DeleteFunc(slices.Clone(s.APIContribution), func(c Contribution) bool { return c.Ref != nil })
	}
	if p.child == nil {
		return p.declaredContribution()
	}
	// A child is declared by its parent, as writes shaped the parent.
	if c := p.firstOther(p.child.contribution); c != nil {
		return []Contribution{{Ref: new(p.child.parent), Via: c}}
	}
	return nil
}

// firstOther returns the first of cs, how writes through the API shaped an
// object that p depends on, that did not come by way of p itself, or nil. Of
// children of a Composition that refer to each other, each would otherwise
// find its own again at the end of a longer chain every time it renders.
func (p *Prepared) firstOther(cs []Contribution) *Contribution {
	self := refTo(p.kind, p.in.Object.Metadata.Name)
	for i := range cs {
		c := &cs[i]
		for c != nil && (c.Ref == nil || *c.Ref != self) {
			c = c.Via
		}
		if c == nil {
			return &cs[i]
		}
	}
	return nil
}

// Contribution returns how writes through the API shaped the object, as far as
// its declaration and the objects it reads or refers to that exist show.
func (p *Prepared) Contribution(ctx context.Context) ([]Contribution, error) {
	return p.refContribution(ctx, p.ownContribution(), p.dependsOn, nil)
}

// refContribution returns own followed by, for each of the objects refs
// that writes through the API shaped, the first way they did, each object
// once. known holds the objects of refs that have been read already; the
// others are read now, and one that does not exist adds nothing.
func (p *Prepared) refContribution(ctx context.Context, own []Contribution, refs []ObjectRef, known map[ObjectRef]Target) ([]Contribution, error) {
	out := own
	seen := map[ObjectRef]bool{}
	for _, ref := range refs {
		if seen[ref] {
			continue
		}
		seen[ref] = true
		t, ok := known[ref]
		if !ok {
			k, err := p.r.Catalog.ForObject(ref.APIVersion, ref.Kind)
			if err != nil {
				return nil, fmt.Errorf("read %s: %w", ref, err)
			}
			if t, ok, err = p.r.Objects.Get(ctx, k, ref.Name); err != nil {
				return nil, fmt.Errorf("read %s: %w", ref, err)
			}
		}
		if !ok {
			continue
		}
		if c := p.firstOther(t.Contribution); c != nil {
			out = append(out, Contribution{Ref: new(ref), Via: c})
		}
	}
	return out, nil
}

// declaredContribution returns how writes through the API shaped the
// declared object: its declaration, the top-level fields of its spec, and
// the Overlays that patch it.
func (p *Prepared) declaredContribution() []Contribution {
	var out []Contribution
	if m := p.in.Owners.Object; fromAPI(m) {
		out = append(out, Contribution{DeclaredBy: m})
	}
	for _, field := range slices.Sorted(maps.Keys(p.in.Object.Spec)) {
		m, declared := p.in.Owners.Spec[field]
		if !declared && slices.ContainsFunc(p.in.Overlays, func(a overlay.Applied) bool { return slices.Contains(a.Spec, field) }) {
			// The Overlays that add it count by where they are written.
			continue
		}
		if fromAPI(m) {
			out = append(out, Contribution{Field: field, FieldManager: m})
		}
	}
	for _, a := range p.in.Overlays {
		if a.Origin == overlay.OriginAPI {
			out = append(out, Contribution{Overlay: a.Name})
		}
	}
	return out
}

// SingularOf returns the singular name of the kind k, as a reference
// <kind>/<name> writes it, such as host in host/local.
func SingularOf(k *catalog.Kind) string { return singularOf(k) }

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
	return KindNamed(r.Catalog, name)
}

// KindNamed returns the kind from a Package of cat, not an Interface, that
// the kind part of a reference <kind>/<name> names: <singular> or
// <singular>.<group>.
func KindNamed(cat *catalog.Catalog, name string) (*catalog.Kind, error) {
	singular, group, qualified := strings.Cut(name, ".")
	var found []*catalog.Kind
	var all []string
	for _, k := range cat.Kinds() {
		if k.Origin != kinds.OriginPackage || k.Abstract() {
			continue
		}
		if all = append(all, singularOf(k)); singularOf(k) != singular {
			continue
		}
		if qualified && k.Group != group {
			continue
		}
		found = append(found, k)
	}
	switch len(found) {
	case 0:
		if meant := similar.Suggest(singular, all); meant != "" {
			return nil, fmt.Errorf("no kind from a Package is named %q%s", name, meant)
		}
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
