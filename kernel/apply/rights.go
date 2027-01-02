package apply

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/rbac"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
)

// rights judges, on a server, what one apply does. A local apply has none.
type rights struct {
	cat   *catalog.Catalog
	judge *rbac.Judge
	// later reports what happens outside an apply, by an earlier one or by a
	// Run, when nobody waits to be refused.
	later bool
	// before are the objects as the apply found them, and old renders them
	// with the Overlays and the outputs of then, or is nil when these no
	// longer load.
	before map[object.Key]store.Record
	old    *Renderer
	dryRun bool
	// sent are the objects that the principal sent as they are written, which
	// a refusal may name.
	sent map[object.Key]bool
	// granted are the rights that may granted already.
	granted map[grant]bool
}

// grant is a right that an apply of the object of target needed.
type grant struct {
	target, on object.Key
	verb       kinds.Verb
}

// refusalError is a right that an apply needed and its principal does not have.
// The error is what the principal is told, and entry names the objects in full.
type refusalError struct {
	error
	entry store.AuditEntry
}

func (r *refusalError) Unwrap() error { return r.error }

// judge returns the Judge of p, who comes through surface, by the Roles that
// tx sees, or nil on a local kernel, which judges no rights.
func (a *Applier) judge(ctx context.Context, tx *store.Tx, p principal.Principal, surface principal.Surface) (*rbac.Judge, error) {
	if !a.Serve {
		return nil, nil //nolint:nilnil // nil is a local kernel.
	}
	set, err := rbac.Load(ctx, tx, a.Catalog, a.Owner, expr.Options{Now: a.Now})
	if err != nil {
		return nil, err
	}
	return set.For(p, surface), nil
}

// mayTarget refuses verb on the object of key, which reading it gave as rec
// or err, unless j, nil on a local kernel, grants it.
func mayTarget(j *rbac.Judge, verb kinds.Verb, key object.Key, rec store.Record, err error) error {
	if j == nil {
		return nil
	}
	return j.MayOn(verb, key, "", rec, err)
}

// rightsOf returns the rights that req is judged by, which it may bring, or
// nil on a local kernel. Before anything is said of an object that req sends,
// it refuses one of a kind of which the principal may apply none, and one that
// is there and that the principal may not apply as it is.
func (a *Applier) rightsOf(ctx context.Context, tx *store.Tx, req Request) (*rights, error) {
	if req.rights != nil {
		return req.rights, nil
	}
	j, err := a.judge(ctx, tx, req.Principal, req.Surface)
	if err != nil || j == nil {
		return nil, err
	}
	rs := &rights{cat: a.Catalog, judge: j, dryRun: req.DryRun, sent: map[object.Key]bool{}, granted: map[grant]bool{}}
	for _, obj := range req.Objects {
		// Whoever reverts names a revision, and need not know what it holds.
		rs.sent[obj.Key()] = !req.revert
	}
	// shortcut: reads every object of the store for each apply, as an apply
	// of the workspace does; read only what it writes once stores are large.
	if rs.before, err = listAll(ctx, tx); err != nil {
		return nil, err
	}
	if old, err := NewRenderer(ctx, tx, a.Catalog, a.Project); err == nil {
		rs.old = old.AsApplied()
		rs.old.r.Objects = render.RecordObjects(rs.before, a.Catalog)
	}
	for _, obj := range req.Objects {
		cur, ok := rs.before[obj.Key()]
		if !ok {
			err = j.Could(rbac.Request{Verb: kinds.VerbApply, Target: obj.Key()})
		} else {
			was := rs.was(ctx, cur)
			err = j.May(rbac.Request{Verb: kinds.VerbApply, Target: obj.Key(), Object: was, Old: was})
		}
		if err != nil {
			return nil, err
		}
	}
	return rs, nil
}

// was returns the object of cur, as the apply found it, as a when reads it, or
// nil when what it was is not known: then only a rule without a when grants.
func (rs *rights) was(ctx context.Context, cur store.Record) *object.Object {
	obj, err := known(ctx, rs.old, cur)
	if err != nil {
		return nil
	}
	return obj
}

// check refuses the apply whose changes are changes, the first sent of them
// of the objects it sends, unless the principal has the right to apply each
// of those as it is now, and each object that an Overlay among them patches,
// and to use each Secret that it makes an object refer to, itself or through
// an object it refers to. now renders the objects as the apply leaves them.
// Without rights, on a local kernel, it refuses nothing.
func (rs *rights) check(ctx context.Context, tx *store.Tx, now *Renderer, changes []Change, sent int) error {
	if rs == nil {
		return nil
	}
	now = now.AsApplied()
	for i, ch := range changes {
		if err := rs.checkChange(ctx, tx, now, ch, i < sent); err != nil {
			return err
		}
	}
	return nil
}

// checkChange is check of ch, of an object that the apply sends when sent is set.
func (rs *rights) checkChange(ctx context.Context, tx *store.Tx, now *Renderer, ch Change, sent bool) error {
	rec, err := tx.Get(ctx, ch.Target.Key())
	if err != nil {
		return err
	}
	var cur *store.Record
	if b, ok := rs.before[ch.Target.Key()]; ok {
		cur = &b
	}
	failed := failure(rec) != ""
	if sent {
		obj, err := known(ctx, now, rec)
		if err != nil && !failed {
			return err
		}
		// Of one that stays failed as its templates do not compile, nothing
		// is known: only a rule without a when grants then.
		if err := rs.mayApply(ctx, rec.Object.Key(), cur, obj); err != nil {
			return err
		}
	}
	switch {
	case render.IsChild(rec), ch.Op == OpNone && !sent:
		// What a child uses counts for its parent, which renders it.
		return nil
	case failed && sent:
		// It did before the apply too, which leaves its declaration as it was:
		// whoever wrote that had the rights on what it uses.
		return rs.grantFailed(ctx, tx, now, rec)
	case failed:
		return nil
	case sent && isOverlay(rec) && ch.Op != OpNone:
		if err := rs.mayPatch(ctx, tx, now, rec.Object.Metadata.Name); err != nil {
			return err
		}
	}
	u, err := rs.checkUses(ctx, tx, now, cur, rec)
	if err != nil {
		return err
	}
	return rs.grant(ctx, tx, rec, u, sent, false)
}

// mayApply refuses to leave the object of key, which was cur, nil for a new
// one, as obj, nil for one that is not known.
func (rs *rights) mayApply(ctx context.Context, key object.Key, cur *store.Record, obj *object.Object) error {
	req := rbac.Request{Verb: kinds.VerbApply, Target: key, Object: obj}
	if cur != nil {
		if req.Old = rs.was(ctx, *cur); req.Old == nil {
			// An object that is there never counts as a new one.
			req.Object = nil
		}
	}
	return rs.judge.May(req)
}

func isOverlay(rec store.Record) bool {
	return rec.Object.APIVersion == kinds.APIVersion && rec.Object.Kind == kinds.Overlay
}

// mayPatch refuses a change of the Overlay named name, its deletion included,
// unless the principal may apply each object that it patched before or
// patches now, as each was and as now renders it, and has the rights on what
// the change makes each use.
func (rs *rights) mayPatch(ctx context.Context, tx *store.Tx, now *Renderer, name string) error {
	if rs.old == nil {
		return rs.judge.Owner("change Overlay " + name + " while the Overlays of the workspace do not load")
	}
	if err := rs.mayPatchLater(ctx, tx, now, name); err != nil {
		return err
	}
	for _, key := range slices.SortedFunc(maps.Keys(rs.before), compareKeys) {
		cur := rs.before[key]
		if key.APIVersion == kinds.APIVersion || render.IsChild(cur) {
			continue
		}
		rec, err := tx.Get(ctx, key)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if !rs.old.overlays.Targets(name, cur.Object) && (err != nil || !now.overlays.Targets(name, rec.Object)) {
			continue
		}
		var obj *object.Object
		if err == nil {
			obj = renderedAs(ctx, now, rec)
		}
		if err := rs.mayApply(ctx, key, &cur, obj); err != nil {
			return rs.patched(name, key, err)
		}
		if err != nil {
			continue
		}
		// After a deletion nothing refuses what renders again, so what comes back is
		// judged here.
		if err := rs.mayReadRefs(ctx, tx, now, rec, false); err != nil {
			return err
		}
		u, err := rs.checkUses(ctx, tx, now, &cur, rec)
		if err != nil {
			return err
		}
		// It is still stored as the Overlay patched it.
		if err := rs.grant(ctx, tx, rec, u, false, true); err != nil {
			return err
		}
	}
	return nil
}

// mayPatchLater refuses a change of the Overlay named name that before it or
// now selects by labels, or names an object that does not exist, unless a rule
// without a when lets the principal apply its target: it may come to patch an
// object that nobody knows yet.
func (rs *rights) mayPatchLater(ctx context.Context, tx *store.Tx, now *Renderer, name string) error {
	for _, r := range []*Renderer{rs.old, now} {
		k, target, ok := r.overlays.Target(name)
		if !ok {
			continue
		}
		key := object.Key{APIVersion: k.APIVersion(), Kind: k.Names.Kind, Namespace: object.DefaultNamespace, Name: target.Name}
		if target.Name != "" {
			_, err := tx.Get(ctx, key)
			if err == nil {
				continue
			}
			if !errors.Is(err, store.ErrNotFound) {
				return err
			}
		}
		if err := rs.mayApply(ctx, key, nil, nil); err != nil {
			return rs.patched(name, key, err)
		}
	}
	return nil
}

// patched returns err, which refuses to apply the object of key as the Overlay
// named name patches it, without the name of an object that the principal may
// not get, whether it exists or not.
func (rs *rights) patched(name string, key object.Key, err error) error {
	if _, ok := errors.AsType[*rbac.Error](err); !ok || key.Name == "" || rs.mayTell(key) {
		return err
	}
	return rbac.Refuse("%s may not apply an object that Overlay %s patches", rs.judge.Principal, name)
}

// mayTell reports whether a refusal may name the object of key, and what it
// holds, to the principal: it sent the object, or may get it as it was.
func (rs *rights) mayTell(key object.Key) bool {
	return rs.sent[key] || rs.knew(key)
}

// knew reports whether the principal may get the object of key as the apply found it.
func (rs *rights) knew(key object.Key) bool {
	rec, ok := rs.before[key]
	err := store.ErrNotFound
	if ok {
		err = nil
	}
	return rs.judge.MayOn(kinds.VerbGet, key, "", rec, err) == nil
}

// unpatching calls del, which deletes recs for req, and when Overlays are among them
// renders again what they patched, whose changes and Runs it adds to the result. It
// refuses all of it while one of them shapes what is being deleted, and on a server
// unless the principal has the right to apply each of these Overlays, and each object that
// it patches.
func (a *Applier) unpatching(ctx context.Context, tx *store.Tx, req DeleteRequest, recs []store.Record, c cause, del func() (*Result, error)) (*Result, error) {
	overlays := slices.DeleteFunc(slices.Clone(recs), func(rec store.Record) bool { return !isOverlay(rec) })
	if len(overlays) == 0 {
		return del()
	}
	rs, err := a.rightsOf(ctx, tx, Request{Principal: req.Principal, Surface: req.Surface, DryRun: req.DryRun})
	if err != nil {
		return nil, err
	}
	if rs != nil {
		for _, o := range overlays {
			if err := rs.mayApply(ctx, o.Object.Key(), &o, rs.was(ctx, o)); err != nil {
				return nil, err
			}
		}
	}
	// What is being deleted renders as it is stored, so what they shape of it shows only
	// when it does not.
	c.unpatched = func(object.Object) bool { return true }
	if old, err := NewRenderer(ctx, tx, a.Catalog, a.Project); err == nil {
		c.unpatched = func(obj object.Object) bool {
			return slices.ContainsFunc(overlays, func(o store.Record) bool { return old.overlays.Targets(o.Object.Metadata.Name, obj) })
		}
	}
	res, err := del()
	if err != nil {
		return nil, err
	}
	if err := a.mayUnpatch(ctx, tx, rs, overlays, c); err != nil {
		return nil, err
	}
	changes, err := a.convergeAgain(ctx, tx, nil, true, c, a.now())
	if err != nil {
		return nil, err
	}
	if err := neededToGo(ctx, tx, c.judge, overlays, changes); err != nil {
		return nil, err
	}
	dropRewrites(changes)
	res.Changes, res.Runs = append(res.Changes, changes...), append(res.Runs, openRuns(changes)...)
	if rs != nil {
		// The principal named these.
		for _, rec := range recs {
			rs.sent[rec.Object.Key()] = true
		}
	}
	return res, rs.seen(ctx, tx, res)
}

// mayUnpatch refuses, by rs, the deletion of overlays, which tx no longer has, unless
// the principal has the right to what mayPatch says. c is what deletes them. A local kernel
// refuses nothing.
func (a *Applier) mayUnpatch(ctx context.Context, tx *store.Tx, rs *rights, overlays []store.Record, c cause) error {
	if rs == nil {
		return nil
	}
	now, err := NewRenderer(ctx, tx, a.Catalog, a.Project)
	if err != nil {
		return err
	}
	now = now.AsApplied()
	now.unpatched = c.unpatched
	for _, o := range overlays {
		if err := rs.mayPatch(ctx, tx, now, o.Object.Metadata.Name); err != nil {
			return err
		}
	}
	return nil
}

// neededToGo refuses the deletion of overlays when an object that is being deleted, by the
// same delete or an earlier one, changes without them, or refers to one that does: the Run
// that deletes it was judged by what they made of these, and deletes that. changes are of
// what renders again without them. j, nil on a local kernel, judges which of the objects
// it may name.
func neededToGo(ctx context.Context, tx *store.Tx, j *rbac.Judge, overlays []store.Record, changes []Change) error {
	changed, read := map[object.Key]bool{}, map[object.Key]bool{}
	for _, ch := range changes {
		changed[ch.Target.Key()], read[ch.Target.Key()] = ch.Op != OpNone, ch.Read
	}
	recs, err := listAll(ctx, tx)
	if err != nil {
		return err
	}
	by, names, hidden := []render.ObjectRef{}, []string{}, false
	for _, key := range slices.SortedFunc(maps.Keys(recs), compareKeys) {
		rec := recs[key]
		// What the children of a Composition refer to shows in what it depends on alone.
		if !deleting(rec) || !changed[key] && !slices.ContainsFunc(rec.DependsOn, func(k object.Key) bool { return read[k] }) {
			continue
		}
		if mayTarget(j, kinds.VerbGet, key, rec, nil) != nil {
			hidden = true
			continue
		}
		by, names = append(by, refOf(rec.Object)), append(names, key.Kind+" "+key.Name)
	}
	if hidden {
		names = append(names, "objects that you may not read")
	}
	if len(names) == 0 {
		return nil
	}
	of := make([]string, len(overlays))
	inUse := make([]ReferrerConflict, len(overlays))
	for i, o := range overlays {
		of[i], inUse[i] = o.Object.Metadata.Name, ReferrerConflict{Target: refOf(o.Object), Referrers: by}
	}
	e := errorf(jsonrpc.CodeConflict, ReasonObjectInUse, "Overlay %s shapes what is being deleted: %s; delete the Overlay once that is gone", strings.Join(of, ", "), strings.Join(names, ", "))
	e.Details = InUseByDetails{Objects: inUse}
	return e
}

// renderedAs returns the object of rec as r renders it, whatever the store
// holds of an earlier rendering, or nil when it does not render.
func renderedAs(ctx context.Context, r *Renderer, rec store.Record) *object.Object {
	p, err := r.Prepare(ctx, rec)
	if err != nil {
		return nil
	}
	res, err := p.Render(ctx)
	if _, ok := errors.AsType[*render.NotReadyError](err); ok {
		obj, err := p.Known()
		if err != nil {
			return nil
		}
		obj.Status = rec.Object.Status
		return &obj
	}
	if err != nil {
		return nil
	}
	obj := rec.Object
	obj.Spec = res.Spec
	obj.Metadata.Labels, obj.Metadata.Annotations = render.PlainValues(res.Labels), render.PlainValues(res.Annotations)
	return &obj
}

// mayReadRefs refuses the apply of rec unless the principal may get each
// object whose outputs its templates read, as r renders it, or without all each
// that they did not read before. It comes before the rendering, whose errors
// quote those outputs.
func (rs *rights) mayReadRefs(ctx context.Context, tx *store.Tx, r *Renderer, rec store.Record, all bool) error {
	if rs == nil || rs.later || render.IsChild(rec) {
		// What a child reads counts for its parent, which renders it.
		return nil
	}
	is, err := rs.refs(ctx, r, rec)
	if err != nil {
		return nil //nolint:nilerr // The rendering that follows tells.
	}
	var was []render.ObjectRef
	if cur, ok := rs.before[rec.Object.Key()]; ok && !all && rs.old != nil {
		if was, err = rs.refs(ctx, rs.old, cur); err != nil {
			// What it read is not known any more, so all of it counts as new.
			was = nil
		}
	}
	for _, ref := range is {
		if slices.Contains(was, ref) {
			continue
		}
		if ref.Kind == "" {
			if err := rs.judge.Owner(fmt.Sprintf("read refs[%q], whose kind nobody knows yet", ref.Name)); err != nil {
				return err
			}
			continue
		}
		if err := rs.may(ctx, tx, rec, kinds.VerbGet, ref.Key(), true); err != nil {
			return err
		}
	}
	return nil
}

// refs returns the objects whose outputs the templates of rec read, those that
// an Overlay writes included.
func (rs *rights) refs(ctx context.Context, r *Renderer, rec store.Record) ([]render.ObjectRef, error) {
	if isOverlay(rec) {
		u, err := rs.uses(ctx, r, rec)
		return u.Refs, err
	}
	p, err := r.Prepare(ctx, rec)
	if err != nil {
		return nil, err
	}
	return p.Refs(), nil
}

// hide returns err, which refuses req, without what it says of an object that
// its principal may not get and that req does not send, or sends as a revision
// that the principal only names: rendering again what depends on the objects of
// req fails with the values that it holds.
func (a *Applier) hide(ctx context.Context, req Request, err error) error {
	ae, ok := errors.AsType[*Error](err)
	if !a.Serve || !ok {
		return err
	}
	if req.revert && ae.target == (object.Key{}) {
		ae.target = req.Objects[0].Key()
	}
	sent := slices.ContainsFunc(req.Objects, func(o object.Object) bool { return o.Key() == ae.target })
	if ae.target == (object.Key{}) || (sent && !req.revert) {
		return err
	}
	getErr := a.Store.Tx(ctx, func(tx *store.Tx) error {
		j, err := a.judge(ctx, tx, req.Principal, req.Surface)
		if err != nil {
			return err
		}
		rec, err := tx.Get(ctx, ae.target)
		return j.MayOn(kinds.VerbGet, ae.target, "", rec, err)
	})
	if getErr == nil {
		return err
	}
	if sent {
		return errorf(ae.Code, ae.Reason, "the revision cannot be applied; ask someone who may read the object")
	}
	return errorf(ae.Code, ae.Reason, "an object that depends on what the apply changes would no longer be valid; ask someone who may read it")
}

// known returns the object of rec as a when reads it. One that waits for the
// outputs of others is as it is declared, with what templates read from them
// not known. r, which may be nil, renders it then.
func known(ctx context.Context, r *Renderer, rec store.Record) (*object.Object, error) {
	obj, err := rbac.Effective(rec)
	if err != nil || obj != nil {
		return obj, err
	}
	if r == nil {
		return nil, errors.New("the Overlays of before the apply do not load")
	}
	p, err := r.Prepare(ctx, rec)
	if err != nil {
		return nil, err
	}
	o, err := p.Known()
	if err != nil {
		return nil, err
	}
	o.Status = rec.Object.Status
	return &o, nil
}

// checkUses refuses the change from cur, nil for a new object, to rec unless
// the principal has the rights on the Secrets that it makes rec use, and when
// it changes what is written in rec, on each that rec refers to: what runs in
// place of the old may give their values away. It returns what rec uses;
// mayReadRefs judges what its templates read.
func (rs *rights) checkUses(ctx context.Context, tx *store.Tx, now *Renderer, cur *store.Record, rec store.Record) (render.Uses, error) {
	is, err := rs.uses(ctx, now, rec)
	if err != nil {
		// The Overlay that the apply changes or deletes patches an object that
		// does not render. Nobody knows what it uses once it does again.
		return is, rs.judge.Owner("leave an object that no longer renders")
	}
	var was render.Uses
	if cur != nil && rs.old != nil {
		if was, err = rs.uses(ctx, rs.old, *cur); err != nil {
			// What it used is not known any more, so all of it counts as new.
			was = render.Uses{}
		}
	}
	changed := is.Written != was.Written
	for _, s := range is.Secrets {
		if changed || !slices.Contains(was.Secrets, s) {
			if err := rs.mayUse(ctx, tx, rec, s.Secret); err != nil {
				return is, err
			}
		}
	}
	for _, o := range is.Objects {
		if !slices.ContainsFunc(was.Objects, func(w render.Reference) bool {
			return w.Path == o.Path && w.Object == o.Object && w.UID == o.UID && w.Key == o.Key
		}) {
			err := rs.checkReferred(ctx, tx, rec, o)
			if r, ok := errors.AsType[*refusalError](err); ok && rs.mayTell(rec.Object.Key()) && !rs.mayTell(o.Object.Key()) {
				r.error = rbac.Refuse("%s: %s may not use every Secret that %s %s may refer to", describe(rec.Object), rs.judge.Principal, o.Object.Kind, o.Object.Name)
			}
			if err != nil {
				return is, err
			}
		}
	}
	for field, written := range is.Later {
		if w, ok := was.Later[field]; !ok || w != written || (changed && render.Waits(rec)) {
			return is, rs.mayUse(ctx, tx, rec, "")
		}
	}
	return is, nil
}

// uses returns what rec uses, as r renders it.
func (rs *rights) uses(ctx context.Context, r *Renderer, rec store.Record) (render.Uses, error) {
	if rec.Object.APIVersion == kinds.APIVersion {
		if rec.Object.Kind == kinds.Secret {
			return rs.sourceUses(rec)
		}
		if rec.Object.Kind != kinds.Overlay {
			return render.Uses{}, nil
		}
		// What an Overlay adds counts though no object it patches exists yet.
		var spec kinds.OverlaySpec
		if err := value.UnmarshalValue(rec.Object.Spec, &spec); err != nil {
			return render.Uses{}, err
		}
		k, err := rs.cat.Kind(spec.Target.Kind)
		if err != nil {
			return render.Uses{}, err
		}
		return r.r.PatchUses(ctx, k, spec.Patch["spec"])
	}
	p, err := r.Prepare(ctx, rec)
	if err != nil {
		return render.Uses{}, err
	}
	return p.Uses(ctx)
}

// sourceUses returns what the Secret rec uses: the object of its source, whose
// Secrets give its values. Other keys of the Secret are another use, as they
// name other values there.
func (rs *rights) sourceUses(rec store.Record) (render.Uses, error) {
	var spec kinds.SecretSpec
	if err := value.UnmarshalValue(rec.Object.Spec, &spec); err != nil {
		return render.Uses{}, err
	}
	if spec.FromStore() {
		return render.Uses{}, nil
	}
	const path = "/source/ref"
	keys := strings.Join(spec.ValueKeys(), "\x00")
	kindName, name, _ := strings.Cut(spec.Source.Ref, "/")
	k, err := rs.cat.Referred(kindName)
	if err != nil {
		// The kind may come later, with Secrets that nobody knows yet.
		return render.Uses{Later: map[string]string{path: spec.Source.Ref + " " + keys}}, nil //nolint:nilerr // It counts as not known.
	}
	return render.Uses{Objects: []render.Reference{{
		Via: render.ViaRef, Path: path, Key: keys, Object: render.ObjectRef{APIVersion: k.APIVersion(), Kind: k.Names.Kind, Name: name},
	}}}, nil
}

// checkReferred refuses a new reference o of rec to an object that refers to
// Secrets which the principal may not use: a Run on rec may resolve them.
func (rs *rights) checkReferred(ctx context.Context, tx *store.Tx, rec store.Record, o render.Reference) error {
	k, err := rs.cat.ForObject(o.Object.APIVersion, o.Object.Kind)
	if err != nil {
		return err
	}
	if !render.MayHoldSecret(k) {
		return nil
	}
	to, err := tx.Get(ctx, o.Object.Key())
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if err != nil || to.Effective == nil || render.Waits(to) {
		// Which Secrets it will refer to is not known yet.
		return rs.mayUse(ctx, tx, rec, "")
	}
	for _, s := range render.SecretRefs(k, to.Effective) {
		if err := rs.mayUse(ctx, tx, rec, s.Secret); err != nil {
			return err
		}
	}
	return nil
}

// mayUse refuses an apply of rec unless the principal may use the Secret
// named name, or every Secret when name is empty.
func (rs *rights) mayUse(ctx context.Context, tx *store.Tx, rec store.Record, name string) error {
	key := object.Key{APIVersion: kinds.APIVersion, Kind: kinds.Secret, Namespace: object.DefaultNamespace, Name: name}
	return rs.may(ctx, tx, rec, kinds.VerbUse, key, name != "")
}

// may refuses an apply of rec unless the principal has the right verb on the
// object of key, and records what it judged, once for each apply. An object that
// is not known, or does not exist, takes the right on every object of its kind.
func (rs *rights) may(ctx context.Context, tx *store.Tx, rec store.Record, verb kinds.Verb, key object.Key, known bool) error {
	g := grant{target: rec.Object.Key(), on: key, verb: verb}
	if rs.granted[g] {
		return nil
	}
	var on store.Record
	err := store.ErrNotFound
	if known {
		on, err = tx.Get(ctx, key)
	}
	err = rs.judge.MayOn(verb, key, "", on, err)
	denied, refused := errors.AsType[*rbac.Error](err)
	if err != nil && !refused {
		return err
	}
	t := rec.Object
	entry := store.AuditEntry{
		Principal: rs.judge.Principal.String(), Surface: string(rs.judge.Surface),
		Target: store.AuditTarget{APIVersion: t.APIVersion, Kind: t.Kind, Name: t.Metadata.Name},
		Access: &store.AuditAccess{Verb: verb, Object: store.AuditTarget{APIVersion: key.APIVersion, Kind: key.Kind, Name: key.Name}, Refused: refused},
	}
	if refused {
		told := rbac.Refuse("%s: %s", describe(t), denied.Message)
		if !rs.mayTell(t.Key()) {
			told = rbac.Refuse("%s lacks a right that the apply needs for an object that it changes; ask someone who may read it", rs.judge.Principal)
		}
		return &refusalError{error: told, entry: entry}
	}
	rs.granted[g] = true
	if rs.dryRun {
		return nil
	}
	_, err = tx.AppendAudit(ctx, entry)
	return err
}

// recordRefusal records the right that err refuses, if it does, and returns
// err: the transaction of the apply is gone, and its entries with it.
func (a *Applier) recordRefusal(ctx context.Context, err error) error {
	r, ok := errors.AsType[*refusalError](err)
	if !ok {
		return err
	}
	auditErr := a.Store.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.AppendAudit(ctx, r.entry)
		return err
	})
	if auditErr != nil {
		return errors.Join(r.error, fmt.Errorf("record the refusal: %w", auditErr))
	}
	return r.error
}
