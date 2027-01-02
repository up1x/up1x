package apply

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/ids"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/policy"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
)

// Applier applies objects to a store.
type Applier struct {
	Store   *store.Store
	Catalog *catalog.Catalog
	Project render.Project
	// Policies are the Policies that the Runs it makes are judged by.
	Policies *policy.Set
	// Now returns the current time. Nil means time.Now.
	Now func() time.Time
	// Validate, when set, asks the plugins that own kinds from Packages
	// whether the objects of those kinds that an apply changes are valid,
	// before anything is stored.
	Validate ValidateFunc
	// Serve is true on a server, which many users share: each request is
	// judged by the rights that Roles give its principal. A local kernel
	// judges none.
	Serve bool
	// Owner is, on a server, the name of its operating system user: see
	// rbac.Load.
	Owner string
}

// Request is an apply: the whole intent of one field manager for the
// objects it sends.
type Request struct {
	Objects []object.Object
	// FieldManager is the field manager that writes: up1x.yaml for the
	// root files, a surface such as cli, web or mcp, plugin/<name>, or
	// package/<name> for the built-in objects of a Package. The caller
	// vouches for it.
	FieldManager string
	// Principal is the origin principal on whose behalf it writes.
	Principal principal.Principal
	// Force moves to FieldManager the parts that another field manager owns
	// and that it writes with another value. An agent never may.
	Force bool
	// DryRun computes the changes without storing any.
	DryRun bool
	// Expect, when set, is the Digest of the Result of a dry run: an apply
	// that would no longer do the same is refused.
	Expect string
	// Surface is the surface of the apply, which the Runs of the converge
	// it causes carry.
	Surface principal.Surface
	// SaveOnly stores the spec without making Runs: the converge, and the
	// prune of the root files, wait for the next apply.
	SaveOnly bool
	// NoSudoCache keeps the passwords of the privileges of the Runs it
	// causes out of the cache of the kernel.
	NoSudoCache bool

	// applyID identifies the apply for the Runs it causes; empty makes one.
	applyID string

	// revert sets the spec of the one object it sends back to the one sent,
	// whichever field managers own the fields, and leaves the rest of the
	// object as it is.
	revert bool

	// release names objects, by their identity alone, from which the
	// field manager takes back every part it owns without declaring them.
	release []object.Object
	// renderAll renders every object from a Package again, as when the
	// request changes an Overlay: Overlays were removed before it, or what
	// is installed changed.
	renderAll bool
	// pruned holds the objects that the caller deletes after it, in the same
	// transaction: they stay as they are.
	pruned map[object.Key]bool
	// alone renders no object but those of the request: a request with
	// renderAll follows in the same transaction.
	alone bool
	// rights, when set, are what the request is judged by in place of those
	// that the transaction sees now.
	rights *rights
	// invalid, when set, collects the stored objects that no longer fit
	// their kinds, rather than fail at the first; the caller then refuses
	// the apply.
	invalid *invalidObjects
}

// Op is what an apply does to an object.
type Op string

// Ops.
const (
	OpCreate Op = "create"
	OpUpdate Op = "update"
	OpDelete Op = "delete"
	OpNone   Op = "none"
)

// Change is what an apply does to one object, as spec/diff.schema.json
// describes it.
type Change struct {
	Target render.ObjectRef `json:"target"`
	Op     Op               `json:"op"`
	// Diff is the change of the effective spec, as a JSON Patch.
	Diff []PatchOp `json:"diff,omitzero"`
	// DroppedLabels are the keys of the labels that the object had before
	// the apply and no longer has, sorted.
	DroppedLabels []string `json:"droppedLabels,omitzero"`
	// UnmatchedPolicies are the Policies that selected the object before
	// the apply and no longer do, because its labels changed, sorted.
	UnmatchedPolicies []string `json:"unmatchedPolicies,omitzero"`
	Warnings          []string `json:"warnings,omitzero"`
	// Started reports that the effective spec no longer has the suspend: true
	// with which the object was stopped.
	Started bool `json:"started,omitzero"`
	// Converge is the Run of the converge of the object that the apply
	// made, or would make for a dry run.
	Converge *RunRef `json:"converge,omitzero"`
	// Prune is the Run of the delete of the object that the apply or the
	// delete made, or would make for a dry run.
	Prune *RunRef `json:"prune,omitzero"`
	// Read reports, of an object that rendered again, that what the objects that refer
	// to it read of it changed.
	Read bool `json:"-"`
	// Rewritten reports that the apply wrote the object, but nothing that a person writes of it
	// or that its templates give: only what the kernel keeps with it, such as the digest of
	// an object that it refers to.
	Rewritten bool `json:"-"`
}

// dropRewrites makes each of changes that is no more than Rewritten OpNone. Before that,
// its Op says that what refers to the object may see another one.
func dropRewrites(changes []Change) {
	for i := range changes {
		if changes[i].Rewritten {
			changes[i].Op = OpNone
		}
	}
}

// Result is what an apply did, or would do for a dry run: the objects it
// sends first, in their order, then the objects that depend on them and
// that it rendered again.
type Result struct {
	// ApplyID identifies the apply, for the Runs it causes.
	ApplyID string   `json:"applyId,omitzero"`
	Changes []Change `json:"changes"`
	// Digest is, for a dry run of an apply of objects and for an apply that
	// expects one, the digest of what it changes and of the objects as it
	// leaves them, and for a delete that of digestDelete. Both have the same
	// one, unless something else changed the objects in between.
	Digest string `json:"digest,omitzero"`
	// Runs are the Runs of its changes that have not ended, those it made and
	// those that were there already, for the kernel to hand to its Executor.
	Runs []string `json:"runs,omitzero"`
	// Hidden are more of these, of objects that the principal may not get.
	Hidden []string `json:"-"`
}

var errDryRun = errors.New("dry run")

// Apply stores the objects of req in one transaction, renders them and the
// objects that depend on them, and returns what changed. Nothing is stored
// when it fails, or for a dry run. With Validate, a dry run first finds
// the objects to validate, and the apply is refused when they changed by
// the time it stores them.
func (a *Applier) Apply(ctx context.Context, req Request) (*Result, error) {
	res, err := a.applyValid(ctx, req)
	return res, a.hide(ctx, req, a.recordRefusal(ctx, err))
}

func (a *Applier) applyValid(ctx context.Context, req Request) (*Result, error) {
	if a.Validate == nil {
		return a.applyOnce(ctx, req, nil)
	}
	c := checker{cat: a.Catalog, validate: a.Validate}
	dry := req
	dry.DryRun = true
	var res *Result
	ctx, validated, err := c.first(ctx, a.Store, func(tx *store.Tx) error {
		var err error
		// What req expects is compared in the end only: until the plugins
		// named their calls, more may seem to change.
		if res, err = a.apply(ctx, tx, dry); err == nil && !a.Serve {
			err = warnMissing(ctx, tx, res.Changes)
		}
		if err == nil && req.DryRun {
			err = res.digest(ctx, tx)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	if req.DryRun && !slices.ContainsFunc(validated, func(v validation) bool { return v.calls != nil }) {
		return res, nil
	}
	// A dry run too renders again with the calls the plugins named, which
	// the apply then checks.
	return a.applyOnce(ctx, req, func(tx *store.Tx) error { return c.check(ctx, a.Store, tx, validated) })
}

// applyOnce applies req in one transaction, which check, when set, may
// refuse before it commits.
func (a *Applier) applyOnce(ctx context.Context, req Request, check func(*store.Tx) error) (*Result, error) {
	var res *Result
	err := a.Store.Tx(ctx, func(tx *store.Tx) error {
		var err error
		if res, err = a.apply(ctx, tx, req); err == nil && check != nil {
			err = check(tx)
		}
		if err == nil && !a.Serve {
			err = warnMissing(ctx, tx, res.Changes)
		}
		if err == nil && (req.DryRun || req.Expect != "") {
			err = res.digest(ctx, tx)
		}
		if err == nil && req.Expect != "" && req.Expect != res.Digest {
			err = errorf(jsonrpc.CodeConflict, ReasonDiffChanged, "the objects changed since the dry run, or others are sent; make the dry run again and read its new diff")
		}
		if err == nil && req.DryRun {
			return errDryRun
		}
		return err
	})
	if err != nil && !errors.Is(err, errDryRun) {
		return nil, err
	}
	return res, nil
}

// digest sets the Digest of res, what an apply did within tx.
func (res *Result) digest(ctx context.Context, tx *store.Tx) error {
	states := make([]any, len(res.Changes))
	for i, ch := range res.Changes {
		rec, err := tx.Get(ctx, ch.Target.Key())
		if err != nil {
			return err
		}
		meta, op := rec.Object.Metadata, ch.Op
		if ch.Rewritten {
			op = OpUpdate
		}
		states[i] = []any{ch.Target, op, ch.Diff, rec.Object.Spec, meta.Labels, meta.Annotations, rec.Effective}
	}
	d, err := jcs.Digest(states)
	if err != nil {
		return fmt.Errorf("digest of the apply: %w", err)
	}
	res.Digest = d
	return nil
}

// item is an object of a request: what the store holds of it, that less what the
// apply takes back of it whatever it sends (see resumed), and the record to write.
type item struct {
	cur  *store.Record
	from *store.Record
	rec  store.Record
	// held reports an object that did not render before the apply, which
	// leaves its declaration as it was: when it does not render now either,
	// that is no fault of the apply.
	held bool
	// says reports that the request says whether the object is observed.
	says bool
}

func (a *Applier) apply(ctx context.Context, tx *store.Tx, req Request) (*Result, error) {
	now := time.Now()
	if a.Now != nil {
		now = a.Now()
	}
	seen, err := a.checkAll(req)
	if err != nil {
		return nil, err
	}
	items, rs, err := a.prepareAll(ctx, tx, req, now)
	if err != nil {
		return nil, err
	}

	author := &store.Author{Principal: req.Principal.String(), FieldManager: req.FieldManager}
	res := &Result{Changes: make([]Change, len(items))}
	changed := map[object.Key]bool{}
	write := func(r *Renderer, i int) error {
		ch, visible, err := a.store(ctx, tx, r, rs, &items[i], author, now)
		if err != nil {
			return err
		}
		res.Changes[i] = ch
		if visible {
			changed[items[i].rec.Object.Key()] = true
		}
		return nil
	}

	// The objects of kernel kinds first, so that the objects of Packages
	// render with the Overlays and Secrets that the request writes.
	r, err := NewRenderer(ctx, tx, a.Catalog, a.Project)
	if err != nil {
		return nil, err
	}
	r.rights, r.pruned = rs, req.pruned
	renderAll := req.renderAll
	var fromPackages []int
	for i, it := range items {
		if it.rec.Object.APIVersion != kinds.APIVersion {
			fromPackages = append(fromPackages, i)
			continue
		}
		if err := write(r, i); err != nil {
			return nil, err
		}
		if it.rec.Object.Kind == kinds.Overlay && res.Changes[i].Op != OpNone {
			renderAll = true
		}
	}
	if renderAll {
		if r, err = NewRenderer(ctx, tx, a.Catalog, a.Project); err != nil {
			return nil, err
		}
		r.rights, r.pruned = rs, req.pruned
	}
	order, err := a.order(ctx, r, items, fromPackages, req.invalid)
	if err != nil {
		return nil, err
	}
	for _, i := range order {
		if err := write(r, i); err != nil && !req.invalid.add(items[i].cur, err) {
			return nil, err
		}
	}

	if err := a.rerenderOthers(ctx, tx, r, rs, req, items, seen, changed, renderAll, res, now); err != nil {
		return nil, err
	}
	if req.invalid.err() != nil {
		return res, nil
	}
	if err := a.keepApplied(ctx, tx, r, rs, req, items, renderAll, res, now); err != nil || req.invalid.err() != nil {
		return res, err
	}
	if err := rs.check(ctx, tx, r, res.Changes, len(items)); err != nil {
		return nil, err
	}
	if err := a.convergeChanges(ctx, tx, r, req, res, now); err != nil {
		return nil, err
	}
	dropRewrites(res.Changes)
	return res, rs.seen(ctx, tx, res)
}

// rerenderOthers is rerender after the objects of req, items, rendered, and adds
// the changes to res, whose changes are those of items.
func (a *Applier) rerenderOthers(ctx context.Context, tx *store.Tx, r *Renderer, rs *rights, req Request, items []item, sent, changed map[object.Key]bool, all bool, res *Result, now time.Time) error {
	if req.alone {
		return nil
	}
	again, err := a.rerender(ctx, tx, r, rs, sent, changed, all, false, req.invalid, now)
	if err != nil {
		return err
	}
	return a.addAgain(ctx, tx, items, again, res)
}

// keepApplied writes the children of the Compositions that the apply rendered and that no
// Run converges, and adds to res, as rerenderOthers does, what rendered again with them.
func (a *Applier) keepApplied(ctx context.Context, tx *store.Tx, r *Renderer, rs *rights, req Request, items []item, all bool, res *Result, now time.Time) error {
	if req.alone {
		return nil
	}
	var keys []object.Key
	for _, ch := range res.Changes {
		keys = append(keys, ch.Target.Key())
	}
	if all {
		stored, err := listAll(ctx, tx)
		if err != nil {
			return err
		}
		keys = slices.SortedFunc(maps.Keys(stored), compareKeys)
	}
	again, err := a.keepChildren(ctx, tx, r, rs, keys, false, req.invalid, now)
	if err != nil {
		return err
	}
	return a.addAgain(ctx, tx, items, again, res)
}

// addAgain adds to res, whose first changes are those of items, the changes again of
// objects that rendered again. One of an item is then that of all of its renderings.
func (a *Applier) addAgain(ctx context.Context, tx *store.Tx, items []item, again []Change, res *Result) error {
	for _, ch := range again {
		i := slices.IndexFunc(res.Changes, func(c Change) bool { return c.Target == ch.Target })
		if i >= len(items) {
			ch.Diff = slices.Concat(res.Changes[i].Diff, ch.Diff)
			ch.Read, ch.Rewritten = ch.Read || res.Changes[i].Read, ch.Rewritten && res.Changes[i].Rewritten
			res.Changes[i] = ch
			continue
		}
		if i < 0 {
			res.Changes = append(res.Changes, ch)
			continue
		}
		rec, err := tx.Get(ctx, ch.Target.Key())
		if err != nil {
			return err
		}
		if res.Changes[i], _, err = changeOf(a.Catalog, items[i].cur, rec); err != nil {
			return err
		}
	}
	return nil
}

// convergeChanges makes the Runs of the converge that the changes of res
// make due, all caused by the apply.
func (a *Applier) convergeChanges(ctx context.Context, tx *store.Tx, r *Renderer, req Request, res *Result, now time.Time) error {
	res.ApplyID = req.applyID
	if res.ApplyID == "" {
		res.ApplyID = ids.New()
	}
	c := cause{principal: req.Principal, surface: req.Surface, saveOnly: req.SaveOnly, dryRun: req.DryRun, noSudoCache: req.NoSudoCache}
	for i, ch := range res.Changes {
		rec, err := tx.Get(ctx, ch.Target.Key())
		if err != nil {
			return err
		}
		c.causedBy = &kinds.CausedBy{Apply: &kinds.ApplyCause{ID: res.ApplyID, Principal: req.Principal.String(), Revision: rec.Revision}}
		ref, err := a.converge(ctx, tx, r, rec, c, now)
		if err != nil {
			return err
		}
		res.Changes[i].Converge = ref
		if ref.open() {
			res.Runs = append(res.Runs, ref.Name)
		}
	}
	return nil
}

// checkAll refuses a request without a field manager, one of an agent that
// forces, and one with an object that its field manager may
// not apply, or with an object sent twice, and returns the keys of the
// objects, those it only releases included.
func (a *Applier) checkAll(req Request) (map[object.Key]bool, error) {
	if req.FieldManager == "" {
		return nil, errors.New("apply without a field manager")
	}
	if req.Force && req.Principal.IsAgent() {
		return nil, errorf(jsonrpc.CodeDenied, ReasonForceByAgent, "an agent cannot force the parts that another field manager owns")
	}
	seen := map[object.Key]bool{}
	for _, obj := range req.Objects {
		if err := a.check(obj, req.FieldManager); err != nil {
			return nil, err
		}
		if seen[obj.Key()] {
			return nil, invalid("%s is sent twice", describe(obj))
		}
		seen[obj.Key()] = true
	}
	for _, obj := range req.release {
		seen[obj.Key()] = true
	}
	return seen, nil
}

// check refuses an object that the field manager m may not apply.
func (a *Applier) check(obj object.Object, m string) error {
	k, err := a.Catalog.ForObject(obj.APIVersion, obj.Kind)
	if err != nil {
		return invalidObject(obj, err)
	}
	if k.Abstract() {
		return invalid("%s: %s is an Interface, which has no objects of its own; declare an object of a kind that implements it", describe(obj), k.Name())
	}
	if err := mayWrite(obj.APIVersion, obj.Kind, m == render.FieldManagerRootFiles); err != nil {
		return err
	}
	for field, keys := range map[string]map[string]string{"label": obj.Metadata.Labels, "annotation": obj.Metadata.Annotations} {
		for key := range keys {
			if !strings.HasPrefix(key, kinds.Group+"/") || field == "annotation" && key == object.AnnotationOwnership {
				continue
			}
			return reserved(obj, field, key, fmt.Sprintf("the %s %q starts with %s/, which only the kernel writes", field, key, kinds.Group))
		}
	}
	if k.Origin == kinds.OriginKernel {
		err = kinds.Validate(obj)
	} else if err = kinds.ValidateMeta(obj.Kind, obj.Metadata); err == nil && obj.Status != nil {
		err = errors.New("status is written by the owner of the kind, never in an apply")
	}
	if err != nil {
		return invalidObject(obj, err)
	}
	return nil
}

// reserved refuses the key key of a field of the metadata of obj, label or annotation, as
// msg says.
func reserved(obj object.Object, field, key, msg string) error {
	e := errorf(jsonrpc.CodeDenied, ReasonReservedLabel, "%s: %s", describe(obj), msg)
	e.target, e.problems = obj.Key(), []schema.Problem{{Pointer: "/metadata/" + field + "s/" + escape(key), Message: msg}}
	return e
}

// checkOwnership refuses it when the request says whether it is observed and it is a child
// that its Composition has: that converges and deletes its children whatever they say. A
// Composition that does not render counts as one that has it.
func (it item) checkOwnership(ctx context.Context, r *Renderer) error {
	if !it.says || !render.IsChild(it.rec) {
		return nil
	}
	_, err := r.renderChild(ctx, it.rec)
	if isLeft(err) {
		return nil
	}
	if err != nil && render.Reason(err) == "" {
		return err
	}
	parent, _ := render.ParentKey(it.rec)
	return reserved(it.rec.Object, "annotation", object.AnnotationOwnership, fmt.Sprintf(
		"it is a child of %s/%s, which converges and deletes it, so it does not take the annotation %s", parent.Kind, parent.Name, object.AnnotationOwnership))
}

// onlyOwnership reports whether rec differs from cur, nil for a new object, at most in what
// says whether it is observed.
func onlyOwnership(cur *store.Record, rec store.Record) (bool, error) {
	if cur == nil || !maps.Equal(cur.Object.Metadata.Labels, rec.Object.Metadata.Labels) {
		return false, nil
	}
	was, is := maps.Clone(cur.Object.Metadata.Annotations), maps.Clone(rec.Object.Metadata.Annotations)
	delete(was, object.AnnotationOwnership)
	delete(is, object.AnnotationOwnership)
	if !maps.Equal(was, is) {
		return false, nil
	}
	return sameValue(cur.Object.Spec, rec.Object.Spec)
}

// mayWrite refuses to write or delete an object of a kind that only the kernel writes,
// and, unless files says that the files of the workspace do it, one that only they
// declare.
func mayWrite(apiVersion, kind string, files bool) error {
	if apiVersion != kinds.APIVersion {
		return nil
	}
	switch kind {
	case kinds.Package, kinds.Definition, kinds.Plugin, kinds.Run, kinds.Input:
		return errorf(jsonrpc.CodeDenied, ReasonKindNotApplicable, "%s objects are written by the kernel only", kind)
	case kinds.Project, kinds.Policy, kinds.Role, kinds.RoleBinding:
		if !files {
			return errorf(jsonrpc.CodeDenied, ReasonKindNotApplicable, "%s objects are declared by the files of the workspace only; change the file, or git revert it", kind)
		}
	}
	return nil
}

// prepareAll prepares the objects that req sends, then those it only
// releases, and refuses the request when parts that it sends are owned by
// other field managers, or when the principal may not apply their kinds at
// all. It returns the rights that the rest of the apply is judged by, nil on a
// local kernel.
func (a *Applier) prepareAll(ctx context.Context, tx *store.Tx, req Request, now time.Time) ([]item, *rights, error) {
	rs, err := a.rightsOf(ctx, tx, req)
	if err != nil {
		return nil, nil, err
	}
	sent := append(slices.Clip(req.Objects), req.release...)
	items := make([]item, len(sent))
	var conflicts []Conflict
	for i, obj := range sent {
		it, cs, err := a.prepare(ctx, tx, obj, req, i < len(req.Objects), now)
		if err != nil {
			return nil, nil, err
		}
		if req.invalid == nil {
			if it.held, err = staysFailed(it.from, it.rec); err != nil {
				return nil, nil, err
			}
		}
		_, it.says = obj.Metadata.Annotations[object.AnnotationOwnership]
		items[i] = it
		conflicts = append(conflicts, cs...)
	}
	if len(conflicts) > 0 {
		e := errorf(jsonrpc.CodeConflict, ReasonFieldConflict, "%d parts are owned by other field managers", len(conflicts))
		if req.revert && slices.ContainsFunc(conflicts, func(c Conflict) bool { return c.Owner == render.FieldManagerRootFiles }) {
			e.Message = "the revision has other values for fields that the files of the workspace own, or removed; change the file, or git revert it"
		}
		e.Details = ConflictDetails{Conflicts: conflicts}
		return nil, nil, e
	}
	return items, rs, nil
}

// prepare reads what the store holds of obj and merges obj into it. An
// object that is declared, rather than only released, takes back the
// deletion it waits for.
func (a *Applier) prepare(ctx context.Context, tx *store.Tx, obj object.Object, req Request, declares bool, now time.Time) (item, []Conflict, error) {
	var it item
	cur, err := tx.Get(ctx, obj.Key())
	switch {
	case errors.Is(err, store.ErrNotFound):
	case err != nil:
		return item{}, nil, err
	default:
		it.cur, it.from = &cur, &cur
		if declares && !req.SaveOnly && ofFiles(req.FieldManager) {
			it.from = resumed(&cur)
		}
	}
	var merged object.Object
	var owners store.Owners
	var conflicts []Conflict
	switch {
	case !req.revert:
		merged, owners, conflicts, err = merge(it.from, obj, req.FieldManager, req.Force)
	case it.cur == nil:
		// It was deleted since its revision was read.
		return item{}, nil, errorf(jsonrpc.CodeNotFound, ReasonNotFound, "%s does not exist", describe(obj))
	default:
		revs, rerr := tx.Revisions(ctx, obj.Key())
		if rerr != nil {
			return item{}, nil, rerr
		}
		merged, owners, conflicts, err = revertSpec(cur, revs, obj.Spec, req.FieldManager, !req.Principal.IsAgent())
	}
	if err != nil {
		return item{}, nil, fmt.Errorf("apply %s: %w", describe(obj), err)
	}
	for i := range conflicts {
		conflicts[i].Target = refOf(obj)
	}
	if it.cur == nil {
		it.rec = store.Record{Object: merged, Owners: owners}
		it.rec.Writers, err = writers(nil, it.rec, req)
		return it, conflicts, err
	}
	it.rec = cur
	it.rec.Object.Spec = merged.Spec
	it.rec.Object.Metadata = merged.Metadata
	it.rec.Owners = owners
	if it.rec.Writers, err = writers(&cur, it.rec, req); err != nil {
		return item{}, nil, err
	}
	if declares && len(conflicts) == 0 {
		if err := redeclare(ctx, tx, &it.rec, now); err != nil {
			return item{}, nil, err
		}
	}
	return it, conflicts, nil
}

// redeclare takes back the deletion that rec waits for: the Run that
// deletes it becomes Stale while it has not been invoked, and the object
// no longer names it. An object whose deletion has started, or whose
// outcome is not known, keeps its name until the Run ends: declaring it
// again is a conflict.
func redeclare(ctx context.Context, tx *store.Tx, rec *store.Record, now time.Time) error {
	name, _ := rec.Object.Status[run.StatusDeletionRequested].(string)
	inProgress := func() error {
		e := errorf(jsonrpc.CodeConflict, ReasonDeletionInProgress, "%s is being deleted by Run %s; declare it again after the Run ends", describe(rec.Object), name)
		e.Details = DeletionDetails{Target: refOf(rec.Object), Run: name}
		return e
	}
	if rec.Object.Metadata.DeletionTimestamp != nil {
		return inProgress()
	}
	if name == "" {
		return nil
	}
	c, err := run.Get(ctx, tx, name)
	switch {
	case errors.Is(err, store.ErrNotFound):
	case err != nil:
		return err
	case c.Spec.Target.UID != rec.Object.Metadata.UID:
		// It was to be forgotten after that Run, which deletes another object.
	case !c.Status.Phase.Final():
		if err := c.Advance(run.Redeclared, run.LifecycleDelete, "the object is declared again", now); err != nil {
			if _, ok := errors.AsType[*run.TransitionError](err); ok {
				return inProgress()
			}
			return err
		}
		if err := c.SaveAside(ctx, tx); err != nil {
			return err
		}
	}
	status := value.Clone(rec.Object.Status).(map[string]any)
	delete(status, run.StatusDeletionRequested)
	if len(status) == 0 {
		status = nil
	}
	rec.Object.Status = status
	return nil
}

// staysFailed reports whether cur, nil for a new object, does not render, and
// rec declares it as it is.
func staysFailed(cur *store.Record, rec store.Record) (bool, error) {
	if cur == nil || failure(*cur) == "" {
		return false, nil
	}
	was, is := cur.Object, rec.Object
	if !maps.Equal(was.Metadata.Labels, is.Metadata.Labels) || !maps.Equal(was.Metadata.Annotations, is.Metadata.Annotations) {
		return false, nil
	}
	return sameValue(was.Spec, is.Spec)
}

// store renders the record of it and writes it, and returns the change and
// whether what the objects that depend on it read of it changed.
func (a *Applier) store(ctx context.Context, tx *store.Tx, r *Renderer, rs *rights, it *item, by *store.Author, now time.Time) (Change, bool, error) {
	rec := it.rec
	if err := rs.mayReadRefs(ctx, tx, r, rec, true); err != nil {
		return Change{}, false, err
	}
	mirrorOwnership(&rec.Object)
	err := r.write(ctx, &rec, now)
	if err != nil && it.held {
		err = r.fail(ctx, &rec, err, now)
	}
	if isLeft(err) || render.IsObservedChild(err) && render.IsChild(rec) {
		// Nothing renders it any more. It stays as it was made, and may say that up1x only
		// reads it, so that its delete only forgets it. Once its parent has it again, that does
		// not render until it no longer says so.
		if only, serr := onlyOwnership(it.cur, rec); only || serr != nil {
			err = serr
		}
	}
	if err != nil {
		return Change{}, false, renderError(rec.Object, err)
	}
	var out store.Record
	if it.cur == nil {
		out, err = tx.Create(ctx, rec, by)
	} else {
		out, err = tx.Update(ctx, rec, by)
	}
	if err != nil {
		return Change{}, false, fmt.Errorf("apply %s: %w", describe(rec.Object), err)
	}
	it.rec = out
	return changeOf(a.Catalog, it.cur, out)
}

// mirrorOwnership writes into the status of obj whether it is observed.
func mirrorOwnership(obj *object.Object) {
	was, is := obj.Status[StatusOwnership] == string(object.Observed), obj.Metadata.Observed()
	if is == was {
		return
	}
	obj.Status = cloneStatus(obj.Status)
	if is {
		obj.Status[StatusOwnership] = string(object.Observed)
	} else if delete(obj.Status, StatusOwnership); len(obj.Status) == 0 {
		obj.Status = nil
	}
}

// changeOf returns the change from cur, nil for a new object, to out, and
// whether what the objects that depend on it read of it changed. It warns of
// one that does not render. cat is what says now which fields are sensitive.
func changeOf(cat *catalog.Catalog, cur *store.Record, out store.Record) (Change, bool, error) {
	ch := Change{Target: refOf(out.Object), Op: OpCreate}
	var before map[string]any
	from := out.Object
	if cur != nil {
		from = cur.Object
		from.Spec = cur.Effective
		before = cur.Effective
		ch.Op = OpUpdate
		if cur.Object.Metadata.ResourceVersion == out.Object.Metadata.ResourceVersion {
			ch.Op = OpNone
		}
	}
	d, err := diff(placeOf(cat, from), before, out.Effective)
	if err != nil {
		return Change{}, false, fmt.Errorf("diff %s: %w", describe(out.Object), err)
	}
	ch.Diff = d
	if why := failure(out); why != "" {
		ch.Warnings = append(ch.Warnings, warnFailed+": "+why)
	}
	if cur == nil {
		return ch, true, nil
	}
	ch.Started = before[fieldSuspend] == true && out.Effective[fieldSuspend] != true
	if ch.Op == OpUpdate && len(ch.Diff) == 0 {
		if ch.Rewritten, err = sameValue(writtenOf(*cur), writtenOf(out)); err != nil {
			return Change{}, false, err
		}
	}
	same, err := sameValue(seen(*cur), seen(out))
	return ch, !same, err
}

// writtenOf returns what a person wrote of rec, and what that gives: the effective spec, of a
// Composition with those of its children, which the digest covers, and the labels and annotations.
func writtenOf(rec store.Record) any {
	meta := rec.Object.Metadata
	return []any{rec.Object.Spec, meta.Labels, meta.Annotations, rec.Rendered["digest"], rec.Rendered["labels"], rec.Rendered["annotations"]}
}

// seen returns what the objects that refer to rec read of it: the digest
// of its effective spec, how writes through the API shaped it, its actions
// and its outputs.
func seen(rec store.Record) any {
	out := map[string]any{"outputs": rec.Object.Status["outputs"]}
	for _, k := range []string{"digest", "apiContribution", "actions"} {
		out[k] = rec.Rendered[k]
	}
	return out
}

// order returns the indexes of the objects from Packages among items, in
// the order of their dependencies, without those that bad takes. It refuses
// what checkOwnership does.
func (a *Applier) order(ctx context.Context, r *Renderer, items []item, all []int, bad *invalidObjects) ([]int, error) {
	var idx []int
	var refs []render.ObjectRef
	var deps, calls [][]render.ObjectRef
	for _, i := range all {
		if err := items[i].checkOwnership(ctx, r); err != nil {
			return nil, err
		}
		p, err := r.Prepare(ctx, items[i].rec)
		if bad.add(items[i].cur, err) {
			continue
		}
		if err != nil && !items[i].held {
			return nil, err
		}
		on := refsOf(items[i].rec.DependsOn)
		if err == nil {
			on = p.DependsOn()
		}
		idx = append(idx, i)
		refs = append(refs, refOf(items[i].rec.Object))
		deps = append(deps, on)
		calls = append(calls, refsOf(items[i].rec.Calls))
	}
	o, err := orderCalls(refs, deps, calls)
	if err != nil {
		return nil, invalid("%v", err)
	}
	out := make([]int, len(o))
	for j, k := range o {
		out[j] = idx[k]
	}
	return out, nil
}

// rerender renders again the objects that depend on those whose keys
// changed, directly or through others, and with all every object from a
// Package, in the order of their dependencies. The objects of the request,
// whose keys sent holds, rendered already: they are left out, unless they
// depend on one that renders again; so are those that bad takes. One that no
// longer renders is an error, which refuses an apply that would break it; with
// keep, and when it did not render before either, unless bad takes that too, it only
// notes that (see Renderer.fail) and the others go on. One that is being deleted keeps its
// spec: see Renderer.goes. It refuses, by rs, one that comes to
// read an object that the principal may not get, or outside an apply grants, by
// rs, the Secrets that each comes to use.
func (a *Applier) rerender(ctx context.Context, tx *store.Tx, r *Renderer, rs *rights, sent, changed map[object.Key]bool, all, keep bool, bad *invalidObjects, now time.Time) ([]Change, error) {
	affected, err := dependents(ctx, tx, sent, changed, all)
	if err != nil {
		return nil, err
	}
	keys, err := renderOrder(affected, keep)
	if err != nil {
		return nil, invalid("%v", err)
	}
	var changes []Change
	for _, key := range keys {
		cur, err := tx.Get(ctx, key)
		if err != nil {
			return nil, err
		}
		rec := cur
		if err := rs.mayReadRefs(ctx, tx, r, rec, false); err != nil {
			return nil, err
		}
		same, err := r.writeGoing(ctx, &rec, now)
		if same {
			continue
		}
		if err != nil && !bad.refuses(cur, keep) {
			err = r.fail(ctx, &rec, err, now)
		}
		if err != nil {
			if err = renderError(rec.Object, err); bad.add(&cur, err) {
				continue
			}
			return nil, err
		}
		if rs != nil && rs.later {
			if err := rs.regrant(ctx, r, rec); err != nil {
				return nil, err
			}
		}
		out, err := tx.Update(ctx, rec, nil)
		if err != nil {
			return nil, fmt.Errorf("render %s again: %w", describe(rec.Object), err)
		}
		ch, read, err := changeOf(a.Catalog, &cur, out)
		if err != nil {
			return nil, err
		}
		if ch.Read = read; ch.Op != OpNone || len(ch.Warnings) > 0 {
			changes = append(changes, ch)
		}
	}
	return changes, nil
}

// writeGoing is write, and reports whether rec, which is being deleted, stays as it is:
// only the defaults of another version of its kind are something to store.
func (r *Renderer) writeGoing(ctx context.Context, rec *store.Record, now time.Time) (bool, error) {
	cur := *rec
	if err := r.write(ctx, rec, now); err != nil || !r.goes(cur) {
		return false, err
	}
	return sameValue(cur.Effective, rec.Effective)
}

// renderOrder returns the keys of recs in the order of their dependencies. With
// keep, for which there is no apply to refuse, those in a cycle are no error:
// all are then in the order of their keys.
func renderOrder(recs map[object.Key]store.Record, keep bool) ([]object.Key, error) {
	keys := slices.SortedFunc(maps.Keys(recs), compareKeys)
	refs := make([]render.ObjectRef, len(keys))
	deps := make([][]render.ObjectRef, len(keys))
	calls := make([][]render.ObjectRef, len(keys))
	for i, k := range keys {
		rec := recs[k]
		refs[i], deps[i], calls[i] = refOf(rec.Object), refsOf(rec.DependsOn), refsOf(rec.Calls)
	}
	o, err := orderCalls(refs, deps, calls)
	if _, cycle := errors.AsType[*render.CycleError](err); cycle && keep {
		return keys, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]object.Key, len(o))
	for i, j := range o {
		out[i] = keys[j]
	}
	return out, nil
}

// orderCalls is render.Order that also puts objs[i] after the objects calls[i]
// that it only calls, unless that makes a cycle: those may refer to it.
//
// shortcut: in a cycle the traits stored for what calls may be those of before;
// render such an object once more when more than another orchestrator reads them.
func orderCalls(objs []render.ObjectRef, deps, calls [][]render.ObjectRef) ([]int, error) {
	all := make([][]render.ObjectRef, len(objs))
	for i := range objs {
		all[i] = slices.Concat(deps[i], calls[i])
	}
	o, err := render.Order(objs, all)
	if _, cycle := errors.AsType[*render.CycleError](err); cycle {
		return render.Order(objs, deps)
	}
	return o, err
}

// dependents returns the records of the objects that depend on those whose
// keys changed holds, directly or through others, and with all every object
// from a Package, leaving out those whose keys sent holds and that depend on
// none of the others. With all it leaves out the children of Compositions too:
// each parent renders its own, and a child that its kind no longer has renders
// no more.
func dependents(ctx context.Context, tx *store.Tx, sent, changed map[object.Key]bool, all bool) (map[object.Key]store.Record, error) {
	affected := map[object.Key]store.Record{}
	var queue []object.Key
	visit := func(rec store.Record, sent bool) {
		k := rec.Object.Key()
		if _, ok := affected[k]; ok || sent || all && render.IsChild(rec) {
			return
		}
		affected[k] = rec
		queue = append(queue, k)
	}
	if all {
		opts := store.ListOptions{}
		for {
			page, err := tx.List(ctx, opts)
			if err != nil {
				return nil, err
			}
			for _, rec := range page.Items {
				if rec.Object.APIVersion != kinds.APIVersion {
					visit(rec, sent[rec.Object.Key()])
				}
			}
			if page.Continue == "" {
				break
			}
			opts.Continue = page.Continue
		}
	}
	queue = append(queue, slices.SortedFunc(maps.Keys(changed), compareKeys)...)
	for len(queue) > 0 {
		k := queue[0]
		queue = queue[1:]
		deps, err := tx.Dependents(ctx, k)
		if err != nil {
			return nil, err
		}
		// What is sent rendered after what else is sent, but before the rest.
		_, again := affected[k]
		for _, d := range deps {
			visit(d, sent[d.Object.Key()] && !again)
		}
	}
	return affected, nil
}

func refsOf(keys []object.Key) []render.ObjectRef {
	out := make([]render.ObjectRef, len(keys))
	for i, k := range keys {
		out[i] = render.ObjectRef{APIVersion: k.APIVersion, Kind: k.Kind, Name: k.Name}
	}
	return out
}

func compareKeys(a, b object.Key) int {
	return strings.Compare(a.APIVersion+"/"+a.Kind+"/"+a.Name, b.APIVersion+"/"+b.Kind+"/"+b.Name)
}
