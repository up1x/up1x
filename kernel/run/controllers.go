package run

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/store"
)

// DefaultResync is how long an object of a controller goes without a
// reconcile at most, when nothing about it changes.
const DefaultResync = time.Minute

// DefaultFirstReconcile is how long AwaitReconciled waits at most.
const DefaultFirstReconcile = 3 * time.Second

// liveController is an object of a controller as the kernel last
// reconciled it.
type liveController struct {
	uid    string
	plugin string
	inst   *plugin.Instance
	// resourceVersion is that of the object once its last reconcile
	// ended, so that what the reconcile wrote itself asks for no other.
	resourceVersion string
	// next is when the object is reconciled again though nothing changed.
	next time.Time
	// busy is set while a reconcile of the object runs: an object never
	// has two at once.
	busy bool
	// release lets the instance be stopped as idle again.
	release func()
}

// ReasonObjectChanged refuses what a reconcile writes or asks for once anyone
// but its plugin changed the object since the kernel sent it: the plugin
// compared the tool with what the object was.
const ReasonObjectChanged = "ObjectChanged"

// reasonStillReconciling is how a plugin refuses a reconcile of an object while
// one runs that the kernel gave up on.
const reasonStillReconciling = "AlreadyReconciling"

// reconciling is the reconcile of an object that its plugin works on.
type reconciling struct {
	// uid and last are the UID and the resourceVersion of the object as it was
	// sent, or as the plugin itself left it since.
	uid, last string
	// late is set once the kernel gave up waiting for its answer: the plugin may
	// write all the same.
	late bool
	// outdated is set when a late reconcile of an object that changed since may
	// still run: what comes now may be from that one.
	outdated bool
	// refused is set once something of it was refused.
	refused bool
}

// beginReconcile notes that the object of key, which has the UID uid and the
// resourceVersion rv, is sent to its plugin to reconcile.
func (iv *Invoker) beginReconcile(key object.Key, uid, rv string) {
	iv.mu.Lock()
	defer iv.mu.Unlock()
	r := &reconciling{uid: uid, last: rv}
	if was := iv.reconciling[key]; was != nil && was.late {
		r.outdated = was.outdated || was.uid != uid || was.last != rv
	}
	iv.reconciling[key] = r
}

// endReconcile notes that the reconcile of the object of key ended with err, and
// returns the resourceVersion that its plugin left it with, whether anything
// of it was refused, and whether it may still run.
func (iv *Invoker) endReconcile(key object.Key, err error) (last string, refused, runs bool) {
	iv.mu.Lock()
	defer iv.mu.Unlock()
	r := iv.reconciling[key]
	if e, ok := errors.AsType[*jsonrpc.Error](err); ok && (e.Code == jsonrpc.CodeTimeout || e.Reason() == reasonStillReconciling) {
		r.late = true
		return r.last, r.refused, true
	}
	delete(iv.reconciling, key)
	return r.last, r.refused, false
}

// checkReconciled refuses what a plugin writes to rec, or asks for on behalf of
// it, outside a Run while it reconciles that object, unless rec is as it was sent, but for
// what the plugin wrote itself.
func (iv *Invoker) checkReconciled(rec store.Record) error {
	iv.mu.Lock()
	defer iv.mu.Unlock()
	m := rec.Object.Metadata
	r := iv.reconciling[rec.Object.Key()]
	if r == nil || (r.uid == m.UID && r.last == m.ResourceVersion && !r.outdated) {
		return nil
	}
	r.refused = true
	return errorf(CodeConflict, ReasonObjectChanged, "%s changed since its reconcile was sent; the kernel sends it again", describe(rec))
}

// wroteReconciled notes that the plugin of rec wrote its status outside a Run,
// which gave it the resourceVersion that it has.
func (iv *Invoker) wroteReconciled(rec store.Record) {
	iv.mu.Lock()
	defer iv.mu.Unlock()
	if r := iv.reconciling[rec.Object.Key()]; r != nil {
		r.last = rec.Object.Metadata.ResourceVersion
	}
}

// controllers holds the objects of the controllers that KeepControllers
// keeps, and the reconciles that run.
type controllers struct {
	mu   sync.Mutex
	live map[object.Key]*liveController
	runs sync.WaitGroup
	// first counts the reconciles that the first look at the objects starts; nil at
	// any other look.
	first *sync.WaitGroup
}

// holds reports whether the object of key holds an instance that runs, the one that
// it was reconciled on last: after an upgrade that may be the old one.
func (cs *controllers) holds(key object.Key) bool {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	lc := cs.live[key]
	if lc == nil {
		return false
	}
	select {
	case <-lc.inst.Gone():
		return false
	default:
		return true
	}
}

// WakeControllers asks KeepControllers to look at the objects of the
// controllers now, as after an apply.
func (iv *Invoker) WakeControllers() {
	select {
	case iv.wakeControllers <- struct{}{}:
	default:
	}
}

// AwaitReconciled waits until the kernel has reconciled once, since it started, the
// objects of its controllers: their status may be from before. It waits only for what
// the status of an object of kind may come from, or for all with an empty kind, no
// longer than FirstReconcile after the kernel first looked at them, and not for an
// object whose plugin does not start.
func (iv *Invoker) AwaitReconciled(ctx context.Context, apiVersion, kind string) {
	cat := iv.catalog.Load()
	if cat == nil {
		return
	}
	if kind != "" {
		if k, err := cat.ForObject(apiVersion, kind); err != nil || !reconciled(k) {
			return
		}
	}
	select {
	case <-iv.reconciled:
	case <-ctx.Done():
	}
}

// reconciled reports whether a controller writes the status of the objects of k, or
// of children that those of a Composition derive theirs from.
func reconciled(k *catalog.Kind) bool {
	if comp := k.Composition(); comp != nil {
		return slices.ContainsFunc(comp.Children, func(t *catalog.ChildTemplate) bool { return reconciled(t.Kind) })
	}
	return ControllerPlugin(k) != ""
}

// KeepControllers keeps the objects of the controllers reconciled, until
// ctx ends: it sends object/reconcile, outside any Run, for every object of
// a kind that its plugin serves as a controller, once on each instance it
// lands on (so once when the kernel starts), again when the object changes,
// its spec or its status, and again after Resync when nothing did. A
// reconcile that failed is sent again after SourceRetry. It looks every
// interval, and when WakeControllers is called. The reconciles of objects
// run at the same time, one at a time for each object. Reconciles only ever
// go to the instance that serves calls outside a Run. An object of a
// controller holds its instance, so it is not stopped as idle; it holds
// nothing that keeps the kernel alive.
func (iv *Invoker) KeepControllers(ctx context.Context, every time.Duration, log *slog.Logger) {
	cs := &controllers{live: map[object.Key]*liveController{}}
	defer func() {
		cs.runs.Wait()
		for _, lc := range cs.live {
			lc.release()
		}
	}()
	looked := false
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		// Nothing is known to reconcile before the workspace is loaded, which wakes this. A
		// look that found it loaded only half way would not count as the first.
		if iv.catalog.Load() != nil {
			if !looked {
				looked, cs.first = true, &sync.WaitGroup{}
				defer time.AfterFunc(iv.opts.FirstReconcile, iv.setReconciled).Stop()
			}
			if err := iv.syncControllers(ctx, cs, log); err != nil && ctx.Err() == nil {
				log.WarnContext(ctx, "keep controllers", "error", err)
			}
		}
		if first := cs.first; first != nil {
			cs.first = nil
			cs.runs.Go(func() {
				first.Wait()
				iv.setReconciled()
			})
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-iv.wakeControllers:
		}
	}
}

// syncControllers starts the reconciles of the objects of the controllers
// that changed or are due, and forgets those that are gone.
func (iv *Invoker) syncControllers(ctx context.Context, cs *controllers, log *slog.Logger) error {
	wanted, leaving, err := iv.wantedObjects(ctx, ControllerPlugin)
	if err != nil {
		return err
	}
	// An object whose deletion waits is not reconciled, but holds its instance all
	// the same: what that runs for it, such as a process, would end with it.
	for _, w := range leaving {
		wanted[w.obj.Key()] = w
	}
	cs.mu.Lock()
	for key, lc := range cs.live {
		if lc.busy {
			// An object made again under the name waits for the reconcile of the
			// one before.
			continue
		}
		if w, ok := wanted[key]; !ok || w.obj.Metadata.UID != lc.uid || w.plugin != lc.plugin {
			lc.release()
			delete(cs.live, key)
		}
	}
	cs.mu.Unlock()
	for key, w := range wanted {
		if ctx.Err() != nil {
			return nil
		}
		if w.leaving && cs.holds(key) {
			continue
		}
		inst, err := iv.opts.Plugins.Get(ctx, w.plugin)
		if err != nil {
			log.DebugContext(ctx, "controller waits for its plugin", "plugin", w.plugin, "object", key.Name, "error", err)
			continue
		}
		cs.mu.Lock()
		lc := cs.live[key]
		due := lc == nil || lc.inst != inst || newer(w.obj.Metadata.ResourceVersion, lc.resourceVersion) || !iv.opts.Now().Before(lc.next)
		if !due || (lc != nil && lc.busy) {
			cs.mu.Unlock()
			continue
		}
		if lc == nil || lc.inst != inst {
			if lc != nil {
				lc.release()
			}
			lc = &liveController{uid: w.obj.Metadata.UID, plugin: w.plugin, inst: inst, release: inst.Hold()}
			cs.live[key] = lc
		}
		if w.leaving {
			cs.mu.Unlock()
			continue
		}
		lc.busy = true
		cs.mu.Unlock()
		cs.start(func() { iv.reconcile(ctx, cs, key, lc, w, log) })
	}
	return nil
}

// start runs reconcile, which counts among the first ones during the first look.
func (cs *controllers) start(reconcile func()) {
	first := cs.first
	if first != nil {
		first.Add(1)
	}
	cs.runs.Go(func() {
		reconcile()
		if first != nil {
			first.Done()
		}
	})
}

// reconcile sends object/reconcile for w to the instance of lc, and notes
// what the object holds once it ended, whether it failed or not: what the
// plugin wrote itself, before it failed or not, asks for no reconcile.
func (iv *Invoker) reconcile(ctx context.Context, cs *controllers, key object.Key, lc *liveController, w wantedObject, log *slog.Logger) {
	// The object may have changed since w was listed, while its instance
	// started: also by a status that the previous instance wrote last.
	rec, err := iv.opts.Store.Get(ctx, key)
	_, deleting := rec.Object.Status[StatusDeletionRequested]
	if err != nil || rec.Object.Metadata.UID != lc.uid || deleting {
		// The next look at the objects tells what became of it.
		cs.mu.Lock()
		lc.busy = false
		cs.mu.Unlock()
		return
	}
	w.obj = rec.Object
	w.obj.Spec = rec.Effective
	rv := w.obj.Metadata.ResourceVersion
	iv.beginReconcile(key, lc.uid, rv)
	callErr := lc.inst.Call(ctx, plugin.MethodReconcile, plugin.ReconcileParams{Object: w.obj}, nil)
	// The object counts as reconciled as it stands now only when nothing but
	// statuses of the plugin was written since it was sent: a change of anyone
	// else, before or after those, asks for another reconcile.
	last, refused, runs := iv.endReconcile(key, callErr)
	if cur, err := iv.opts.Store.Get(ctx, key); err == nil && last == cur.Object.Metadata.ResourceVersion {
		rv = last
	}
	next := iv.opts.Now().Add(iv.opts.Resync)
	switch {
	case refused && !runs:
		// No failure of the plugin: it gets the object as it is now at once.
		next = iv.opts.Now()
		defer iv.WakeControllers()
	case callErr != nil:
		next = iv.opts.Now().Add(iv.opts.SourceRetry)
		if ctx.Err() == nil {
			log.WarnContext(ctx, "reconcile failed", "plugin", w.plugin, "kind", key.Kind, "object", key.Name, "error", callErr, "retryIn", iv.opts.SourceRetry)
		}
	}
	cs.mu.Lock()
	lc.resourceVersion, lc.next, lc.busy = rv, next, false
	cs.mu.Unlock()
}

// newer reports whether the resourceVersion rv comes after seen. A list read
// before a reconcile ended gives an older one, which asks for nothing.
func newer(rv, seen string) bool {
	a, errA := strconv.ParseInt(rv, 10, 64)
	b, errB := strconv.ParseInt(seen, 10, 64)
	if errA != nil || errB != nil {
		return rv != seen
	}
	return a > b
}

// ControllerPlugin returns the plugin that serves the objects of k as a
// controller: the plugin of its Package, when it owns k and its manifest
// names k in roles.controllers. It returns "" for any other kind.
func ControllerPlugin(k *catalog.Kind) string {
	if k.Package == nil || k.Package.Spec.Plugin == nil {
		return ""
	}
	return servedBy(k, k.Package.Spec.Plugin.Roles.Controllers)
}
