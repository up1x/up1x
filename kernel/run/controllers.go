package run

import (
	"context"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/plugin"
)

// DefaultResync is how long an object of a controller goes without a
// reconcile at most, when nothing about it changes.
const DefaultResync = 10 * time.Minute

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

// controllers holds the objects of the controllers that KeepControllers
// keeps, and the reconciles that run.
type controllers struct {
	mu   sync.Mutex
	live map[object.Key]*liveController
	runs sync.WaitGroup
}

// WakeControllers asks KeepControllers to look at the objects of the
// controllers now, as after an apply.
func (iv *Invoker) WakeControllers() {
	select {
	case iv.wakeControllers <- struct{}{}:
	default:
	}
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
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := iv.syncControllers(ctx, cs, log); err != nil && ctx.Err() == nil {
			log.WarnContext(ctx, "keep controllers", "error", err)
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
	wanted, _, err := iv.wantedObjects(ctx, ControllerPlugin)
	if err != nil {
		return err
	}
	cs.mu.Lock()
	for key, lc := range cs.live {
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
		lc.busy = true
		cs.mu.Unlock()
		cs.runs.Go(func() { iv.reconcile(ctx, cs, key, lc, w, log) })
	}
	return nil
}

// reconcile sends object/reconcile for w to the instance of lc, and notes
// what the object holds once it ended, whether it failed or not: what the
// plugin wrote itself, before it failed or not, asks for no reconcile.
func (iv *Invoker) reconcile(ctx context.Context, cs *controllers, key object.Key, lc *liveController, w wantedObject, log *slog.Logger) {
	iv.mu.Lock()
	delete(iv.ownWrites, key)
	iv.mu.Unlock()
	callErr := lc.inst.Call(ctx, plugin.MethodReconcile, plugin.ReconcileParams{Object: w.obj}, nil)
	// The object counts as reconciled as it stands now only when the last
	// write to it was a status the plugin wrote: a change of anyone else
	// asks for another reconcile.
	rv := w.obj.Metadata.ResourceVersion
	iv.mu.Lock()
	own := iv.ownWrites[key]
	delete(iv.ownWrites, key)
	iv.mu.Unlock()
	if cur, err := iv.opts.Store.Get(ctx, key); err == nil && own != "" && cur.Object.Metadata.ResourceVersion == own {
		rv = own
	}
	next := iv.opts.Now().Add(iv.opts.Resync)
	if callErr != nil {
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
