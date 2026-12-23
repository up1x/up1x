package rbac

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/policy"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
)

// RoleOwner is the built-in Role with every right. It cannot be declared: a
// Role of that name in the root files changes nothing of it.
const RoleOwner = "owner"

// ReasonForbidden refuses what no Role of the principal grants.
const ReasonForbidden = "Forbidden"

// Error refuses what no Role of the principal grants. It says the same for
// an object that does not exist as for one the principal may not reach.
type Error struct {
	Message string
}

func (e *Error) Error() string { return ReasonForbidden + ": " + e.Message }

// Refuse returns an *Error.
func Refuse(format string, args ...any) error {
	return &Error{Message: fmt.Sprintf(format, args...)}
}

// Set is the Roles and RoleBindings of a workspace, with what of the Project
// they read.
type Set struct {
	cat      *catalog.Catalog
	owner    string
	roles    map[string][]kinds.Rule
	bindings []kinds.RoleBindingSpec
	name     string
	project  kinds.ProjectSpec
	opts     expr.Options
	// programs holds each compiled when, by the kind it is compiled for and
	// its text; nil for one that does not compile.
	programs map[string]*expr.Program
}

// Load returns the Set that the store holds as tx sees it. cat gives the
// types of the objects that a when reads; it is nil while nothing is
// installed. owner is the name of the operating system user of the server, who
// is an owner without a RoleBinding, but not their agents: they can read the
// store as it is, and nobody else could apply anything to a new one.
func Load(ctx context.Context, tx *store.Tx, cat *catalog.Catalog, owner string, opts expr.Options) (*Set, error) {
	s := &Set{cat: cat, owner: owner, roles: map[string][]kinds.Rule{}, opts: opts, programs: map[string]*expr.Program{}}
	err := each(ctx, tx, kinds.Role, func(name string, spec map[string]any) error {
		var r kinds.RoleSpec
		if err := value.UnmarshalValue(spec, &r); err != nil {
			return err
		}
		s.roles[name] = r.Rules
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = each(ctx, tx, kinds.RoleBinding, func(_ string, spec map[string]any) error {
		var b kinds.RoleBindingSpec
		if err := value.UnmarshalValue(spec, &b); err != nil {
			return err
		}
		s.bindings = append(s.bindings, b)
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = each(ctx, tx, kinds.Project, func(name string, spec map[string]any) error {
		s.name = name
		return value.UnmarshalValue(spec, &s.project)
	})
	return s, err
}

// each calls fn with the name and the spec of each object of the kernel kind.
func each(ctx context.Context, tx *store.Tx, kind string, fn func(name string, spec map[string]any) error) error {
	opts := store.ListOptions{APIVersion: kinds.APIVersion, Kind: kind}
	for {
		page, err := tx.List(ctx, opts)
		if err != nil {
			return fmt.Errorf("load the rights: %w", err)
		}
		for _, rec := range page.Items {
			if err := fn(rec.Object.Metadata.Name, rec.Object.Spec); err != nil {
				return fmt.Errorf("load the rights: %s %s: %w", kind, rec.Object.Metadata.Name, err)
			}
		}
		if page.Continue == "" {
			return nil
		}
		opts.Continue = page.Continue
	}
}

// binds reports whether b names p. A user:, an agent: and a member of a
// group name exactly that principal, so what a user may do gives nothing to
// the agents of that user.
func (s *Set) binds(b kinds.RoleBindingSpec, p principal.Principal) bool {
	return slices.ContainsFunc(b.Subjects, func(subject string) bool {
		if g, ok := strings.CutPrefix(subject, "group:"); ok {
			return g != principal.OwnerGroup && slices.Contains(s.project.Groups[g], p.String())
		}
		return subject == p.String()
	})
}

// everyone reports whether ok holds for p and, for an agent, for its user
// too: a marker makes a caller an agent, and may only lower what it can do.
func everyone(p principal.Principal, ok func(principal.Principal) bool) bool {
	return ok(p) && (!p.IsAgent() || ok(principal.User(p.Name)))
}

// IsOwner reports whether p has the built-in Role owner: by a RoleBinding, or as
// the user of the server.
func (s *Set) IsOwner(p principal.Principal) bool {
	return everyone(p, s.ownerAlone)
}

// ownerAlone is IsOwner of p itself, whatever the user of an agent is.
func (s *Set) ownerAlone(p principal.Principal) bool {
	return s.owner != "" && p == principal.User(s.owner) || slices.ContainsFunc(s.bindings, func(b kinds.RoleBindingSpec) bool { return b.Role == RoleOwner && s.binds(b, p) })
}

// OwnerName returns the name of p when its user is an owner, and otherwise
// empty: what the group owner is matched by.
func (s *Set) OwnerName(p principal.Principal) string {
	if s.IsOwner(principal.User(p.Name)) {
		return p.Name
	}
	return ""
}

// Judge judges what one principal, who comes through one surface, may do.
type Judge struct {
	set       *Set
	Principal principal.Principal
	Surface   principal.Surface
}

// For returns the Judge of p, who comes through surface.
func (s *Set) For(p principal.Principal, surface principal.Surface) *Judge {
	return &Judge{set: s, Principal: p, Surface: surface}
}

// Request is what a principal asks to do.
type Request struct {
	Verb kinds.Verb
	// Target is the object, whose name may be empty for a whole kind.
	Target object.Key
	// Action is the action of the verb run, as the kind names it.
	Action string
	// Object is the object, for an apply as the apply leaves it, and nil for
	// one that does not exist or is not known.
	Object *object.Object
	// Old is, for an apply, the object before it, and nil for a new one: a
	// when must be true of both. For any other verb the when reads Object in
	// its place.
	Old *object.Object
}

// Groups returns the names of the groups that the principal is in, owner
// among them for an owner.
func (j *Judge) Groups() []string {
	return principal.Groups(j.Principal, j.set.OwnerName(j.Principal), j.set.project.Groups)
}

// IsOwner reports whether the principal is an owner.
func (j *Judge) IsOwner() bool { return j.set.IsOwner(j.Principal) }

// Owner refuses anyone but an owner. what says what is refused.
func (j *Judge) Owner(what string) error {
	if j.IsOwner() {
		return nil
	}
	return Refuse("%s may not %s: only an owner may", j.Principal, what)
}

// Bound refuses anyone whom no RoleBinding names. what says what is refused.
func (j *Judge) Bound(what string) error {
	if everyone(j.Principal, func(p principal.Principal) bool {
		return j.set.ownerAlone(p) || slices.ContainsFunc(j.set.bindings, func(b kinds.RoleBindingSpec) bool { return j.set.binds(b, p) })
	}) {
		return nil
	}
	return Refuse("%s may not %s: no RoleBinding names it", j.Principal, what)
}

// May refuses req unless a Role of the principal grants it.
func (j *Judge) May(req Request) error {
	if j.judge(req, false) {
		return nil
	}
	return j.refusal(req)
}

// MayOn is May for the verb on the object of key as the store has it: reading
// it gave rec or err. It says the same of an object that does not exist as of
// one that the principal may not reach.
func (j *Judge) MayOn(verb kinds.Verb, key object.Key, action string, rec store.Record, err error) error {
	req := Request{Verb: verb, Target: key, Action: action}
	if err == nil {
		req.Object, err = Effective(rec)
		req.Old = req.Object
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	return j.May(req)
}

// MayRead is MayOn for get, list and watch, where a Run or an Input is judged
// by the target of the Run. tx reads that target.
func (j *Judge) MayRead(ctx context.Context, tx *store.Tx, verb kinds.Verb, key object.Key, rec store.Record, err error) error {
	return j.mayRead(ctx, tx, verb, key, rec, err, nil)
}

// Listed returns those of recs that the principal may list. It judges the
// target that several Runs and Inputs share once.
func (j *Judge) Listed(ctx context.Context, tx *store.Tx, recs []store.Record) ([]store.Record, error) {
	out := make([]store.Record, 0, len(recs))
	seen := map[kinds.ObjectRef]error{}
	for _, rec := range recs {
		err := j.mayRead(ctx, tx, kinds.VerbList, rec.Object.Key(), rec, nil, seen)
		if _, ok := errors.AsType[*Error](err); ok {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, nil
}

// mayRead is MayRead that keeps in seen, unless it is nil, what it found of
// each target of a Run.
func (j *Judge) mayRead(ctx context.Context, tx *store.Tx, verb kinds.Verb, key object.Key, rec store.Record, err error, seen map[kinds.ObjectRef]error) error {
	if !ofRun(key) {
		return j.MayOn(verb, key, "", rec, err)
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	switch {
	case j.IsOwner():
		return nil
	case err != nil:
		return j.refusal(Request{Verb: verb, Target: key})
	case key.Kind == kinds.Run:
		return j.mayOnTarget(ctx, tx, verb, rec, key, seen)
	}
	var in kinds.InputSpec
	if err := value.UnmarshalValue(rec.Object.Spec, &in); err != nil {
		return fmt.Errorf("read the Run of Input %s: %w", key.Name, err)
	}
	return j.mayOnRun(ctx, tx, verb, in.RunRef, key, seen)
}

// MayOnRun refuses verb unless the principal has it on the target of the Run
// named name, for the verb run with the action of that Run. The refusal
// names only as, the object that was asked for: not the target, and nothing
// of whether it exists. Only an owner has a right on a Run that is gone, as
// nobody knows what its target was.
func (j *Judge) MayOnRun(ctx context.Context, tx *store.Tx, verb kinds.Verb, name string, as object.Key) error {
	return j.mayOnRun(ctx, tx, verb, name, as, nil)
}

func (j *Judge) mayOnRun(ctx context.Context, tx *store.Tx, verb kinds.Verb, name string, as object.Key, seen map[kinds.ObjectRef]error) error {
	if j.IsOwner() {
		return nil
	}
	rec, err := tx.Get(ctx, object.Key{APIVersion: kinds.APIVersion, Kind: kinds.Run, Namespace: object.DefaultNamespace, Name: name})
	if errors.Is(err, store.ErrNotFound) || name == "" {
		return j.refusal(Request{Verb: verb, Target: as})
	}
	if err != nil {
		return err
	}
	return j.mayOnTarget(ctx, tx, verb, rec, as, seen)
}

// mayOnTarget refuses verb unless the principal has it on the target of the
// Run of rec. seen, unless it is nil, keeps what it found of each target.
func (j *Judge) mayOnTarget(ctx context.Context, tx *store.Tx, verb kinds.Verb, rec store.Record, as object.Key, seen map[kinds.ObjectRef]error) error {
	var r kinds.RunSpec
	if err := value.UnmarshalValue(rec.Object.Spec, &r); err != nil {
		return fmt.Errorf("read the target of Run %s: %w", rec.Object.Metadata.Name, err)
	}
	t := r.Target
	found, ok := seen[t]
	if !ok {
		key := object.Key{APIVersion: t.APIVersion, Kind: t.Kind, Namespace: object.DefaultNamespace, Name: t.Name}
		target, err := tx.Get(ctx, key)
		if err == nil && target.Object.Metadata.UID != t.UID {
			// Another object has that name now.
			err = store.ErrNotFound
		}
		action := ""
		if verb == kinds.VerbRun {
			action = r.Action
		}
		found = j.MayOn(verb, key, action, target, err)
		if seen != nil {
			seen[t] = found
		}
	}
	if _, ok := errors.AsType[*Error](found); ok {
		return j.refusal(Request{Verb: verb, Target: as})
	}
	return found
}

// ofRun reports whether key is of a Run or an Input, on which no Role grants
// a right: the target of the Run says who may read and act on them.
func ofRun(key object.Key) bool {
	return key.APIVersion == kinds.APIVersion && (key.Kind == kinds.Run || key.Kind == kinds.Input)
}

// Could refuses req unless a Role of the principal grants it on some object
// of the kind: it leaves the when of the rules out. For Runs and Inputs that
// is some object of any kind.
func (j *Judge) Could(req Request) error {
	if j.judge(req, true) {
		return nil
	}
	return j.refusal(req)
}

func (j *Judge) refusal(req Request) error {
	what := string(req.Verb)
	if req.Action != "" {
		what += " " + req.Action + " of"
	}
	if req.Target.Name != "" {
		return Refuse("%s may not %s %s %s", j.Principal, what, req.Target.Kind, req.Target.Name)
	}
	return Refuse("%s may not %s every %s", j.Principal, what, req.Target.Kind)
}

// judge judges an agent and its user each by their own RoleBindings: one that
// is an owner has every right on its side, and the other side decides.
func (j *Judge) judge(req Request, anyObject bool) bool {
	return everyone(j.Principal, func(p principal.Principal) bool { return j.set.For(p, j.Surface).grants(req, anyObject) })
}

// grants reports whether a rule of the principal itself grants req.
func (j *Judge) grants(req Request, anyObject bool) bool {
	s := j.set
	if s.ownerAlone(j.Principal) {
		return true
	}
	group, _, err := object.ParseAPIVersion(req.Target.APIVersion)
	if err != nil {
		return false
	}
	kind := group + "/" + req.Target.Kind
	matches := func(k string) bool { return k == kind }
	if ofRun(req.Target) {
		if !anyObject {
			return false
		}
		matches = func(k string) bool { return k != kinds.Group+"/"+kinds.Run && k != kinds.Group+"/"+kinds.Input }
	}
	for _, b := range s.bindings {
		if !s.binds(b, j.Principal) {
			continue
		}
		for _, r := range s.roles[b.Role] {
			if !slices.ContainsFunc(r.Kinds, matches) || !slices.Contains(r.Verbs, req.Verb) {
				continue
			}
			if req.Verb == kinds.VerbRun && len(r.Actions) > 0 && !slices.Contains(r.Actions, req.Action) {
				continue
			}
			if r.When == "" || anyObject || j.holds(r.When, req) {
				return true
			}
		}
	}
	return false
}

// holds reports whether src is true for req and, for an apply, was true of
// the object before it: nobody takes an object out of what a when leaves out
// by changing what the when reads.
func (j *Judge) holds(src string, req Request) bool {
	if !j.when(src, req) {
		return false
	}
	if req.Verb != kinds.VerbApply || req.Old == nil {
		return true
	}
	req.Object = req.Old
	return j.when(src, req)
}

// when reports whether src is true for req. Anything else grants nothing.
func (j *Judge) when(src string, req Request) bool {
	if req.Object == nil {
		return false
	}
	p := j.set.program(src, req.Target)
	if p == nil {
		return false
	}
	old := any(nil)
	switch {
	case req.Verb != kinds.VerbApply:
		old = policy.ObjectValue(*req.Object)
	case req.Old != nil:
		old = policy.ObjectValue(*req.Old)
	}
	pr := j.set.project
	who := principal.ForCEL(j.Principal, j.Surface, j.set.OwnerName(j.Principal), pr.Groups)
	groups := make([]any, len(who.Groups))
	for i, g := range who.Groups {
		groups[i] = g
	}
	v, err := p.Eval(map[string]any{
		"object":    policy.ObjectValue(*req.Object),
		"oldObject": old,
		"principal": map[string]any{"name": who.Name, "type": who.Type, "groups": groups, "surface": who.Surface},
		"project":   map[string]any{"name": j.set.name, "timezone": pr.TimezoneOrDefault(), "profile": string(kinds.ProfileServe)},
	})
	return err == nil && v == true
}

// program returns src compiled for the objects of the kind of key, or nil
// when it does not compile for them.
func (s *Set) program(src string, key object.Key) *expr.Program {
	id := key.APIVersion + "/" + key.Kind + "\x00" + src
	p, ok := s.programs[id]
	if ok {
		return p
	}
	env := expr.Role(s.opts, nil, nil)
	if s.cat != nil {
		if k, err := s.cat.ForObject(key.APIVersion, key.Kind); err == nil {
			env = expr.Role(s.opts, k.Schema, k.StatusOutputs)
		}
	}
	if c, err := env.Compile(src); err == nil {
		p = c
	}
	s.programs[id] = p
	return p
}

// Effective returns the object of rec as a when reads it: with its effective
// spec, and its labels and annotations with the Overlays applied. It is nil
// for an object that waits for the outputs of others, or does not render,
// whose effective spec and labels are not known yet.
func Effective(rec store.Record) (*object.Object, error) {
	if render.Waits(rec) || (rec.Effective == nil && rec.Object.APIVersion != kinds.APIVersion) {
		return nil, nil //nolint:nilnil // An object that is not known yet is no error.
	}
	obj := rec.Object
	if rec.Effective != nil {
		obj.Spec = rec.Effective
	}
	r, ok, err := render.ReadRendered(rec)
	if err != nil {
		return nil, err
	}
	if ok {
		obj.Metadata.Labels, obj.Metadata.Annotations = render.PlainValues(r.Labels), render.PlainValues(r.Annotations)
	}
	return &obj, nil
}

// PluginMay reports whether the plugin named name has the rights that the
// identity of a plugin has on the objects of k, without any Role: to get, list
// and watch them, and to write their status. A plugin has them for the kinds
// it owns, and no RoleBinding gives it more.
func PluginMay(name string, k *catalog.Kind) bool {
	return k != nil && k.Spec != nil && name != "" && k.Spec.Owner.Plugin == name
}
