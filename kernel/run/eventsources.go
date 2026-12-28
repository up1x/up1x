package run

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/store"
)

// DefaultSourcesEvery is how often KeepSources looks at the sources when
// nothing wakes it.
const DefaultSourcesEvery = time.Second

// DefaultSourceRetry is how long KeepSources waits before it sends again a
// source/start that failed.
const DefaultSourceRetry = 30 * time.Second

// liveSource is the source of an object as the kernel last started it.
type liveSource struct {
	uid        string
	generation int64
	plugin     string
	inst       *plugin.Instance
	// started is true once a source/start for the object succeeded on
	// inst: the plugin may run a source for it until source/stop.
	started bool
	// release lets the instance be stopped as idle again; nil when the
	// last start failed.
	release func()
	// retryAt is when a start that failed is sent again.
	retryAt time.Time
}

// wantedObject is an object whose source should run, or that should be
// reconciled, on the plugin that serves its kind so.
type wantedObject struct {
	obj    object.Object
	plugin string
	// leaving is set once the deletion of the object was asked for.
	leaving bool
}

// WakeSources asks KeepSources to look at the sources now, as after an
// apply.
func (iv *Invoker) WakeSources() {
	select {
	case iv.wakeSources <- struct{}{}:
	default:
	}
}

// KeepSources keeps the event sources running, until ctx ends: it sends
// source/start for every object of a kind that its plugin serves as a
// source, again when its spec changes or its instance is replaced, and
// source/stop once the object is gone. A start that failed is sent again
// after SourceRetry. It looks every interval, and when
// WakeSources is called. Sources only ever run on the instance that serves
// calls outside a Run. An active source holds its instance, so it is not
// stopped as idle; it holds nothing that keeps the kernel alive.
func (iv *Invoker) KeepSources(ctx context.Context, every time.Duration, log *slog.Logger) {
	live := map[object.Key]*liveSource{}
	defer func() {
		// The plugins are shut down with the kernel, which stops their
		// sources.
		for _, ls := range live {
			if ls.release != nil {
				ls.release()
			}
		}
	}()
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := iv.syncSources(ctx, live, log); err != nil && ctx.Err() == nil {
			log.WarnContext(ctx, "keep event sources", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-iv.wakeSources:
		}
	}
}

// syncSources starts and stops sources until live matches what the store
// holds.
func (iv *Invoker) syncSources(ctx context.Context, live map[object.Key]*liveSource, log *slog.Logger) error {
	installed := iv.catalog.Load() != nil
	wanted, leaving, err := iv.wantedObjects(ctx, SourcePlugin)
	if err != nil {
		return err
	}
	if installed {
		if err := iv.freeWebhooks(ctx, wanted, leaving); err != nil {
			return err
		}
	}
	for key, ls := range live {
		if w, ok := wanted[key]; !ok || w.obj.Metadata.UID != ls.uid || w.plugin != ls.plugin {
			iv.stopSource(ctx, key, ls, log)
			delete(live, key)
		}
	}
	// Those of the objects that changed stop before any starts: one that read what
	// another emits must not take, as it was, what that one emits as it is now.
	for key, w := range wanted {
		if ls := live[key]; ls != nil && ls.generation != w.obj.Metadata.Generation {
			// One that did not stop is still owed its source/stop.
			ls.started = !iv.stopSource(ctx, key, ls, log)
			ls.release = nil
		}
	}
	for key, w := range wanted {
		inst, err := iv.opts.Plugins.Get(ctx, w.plugin)
		if err != nil {
			// A plugin in its backoff, or that cannot start, is tried
			// again at the next look.
			log.DebugContext(ctx, "event source waits for its plugin", "plugin", w.plugin, "object", key.Name, "error", err)
			continue
		}
		ls := live[key]
		if ls != nil && ls.inst == inst && ls.generation == w.obj.Metadata.Generation &&
			(ls.release != nil || iv.opts.Now().Before(ls.retryAt)) {
			continue
		}
		next := &liveSource{uid: w.obj.Metadata.UID, generation: w.obj.Metadata.Generation, plugin: w.plugin, inst: inst}
		switch {
		case ls != nil && ls.inst != inst:
			// The source moves to the new instance.
			iv.stopSource(ctx, key, ls, log)
		case ls != nil:
			// A start on the same instance replaces the source there, if
			// one runs; source/stop is still owed if this one fails.
			next.started = ls.started
			if ls.release != nil {
				ls.release()
			}
		}
		iv.startSource(ctx, next, w, log)
		live[key] = next
	}
	return iv.checkWebhooks(ctx)
}

// startSource sends source/start for w to the instance of ls.
func (iv *Invoker) startSource(ctx context.Context, ls *liveSource, w wantedObject, log *slog.Logger) {
	// The source may have written its cursor since w was listed: until its
	// instance ended, or until it was stopped.
	rec, err := iv.opts.Store.Get(ctx, w.obj.Key())
	if errors.Is(err, store.ErrNotFound) || err == nil && (rec.Object.Metadata.UID != ls.uid || rec.Object.Metadata.Generation != ls.generation) {
		// It changed, or went, since it was listed, and so may others have that are
		// to stop before it starts: that is for the next look, which comes at once.
		iv.WakeSources()
		return
	}
	if err == nil {
		w.obj = rec.Object
		w.obj.Spec = rec.Effective
	}
	// Held from before the call: between it and a later hold the instance would be idle.
	release := ls.inst.Hold()
	var res plugin.SourceStartResult
	if err == nil {
		err = ls.inst.Call(ctx, plugin.MethodSourceStart, plugin.SourceStartParams{Object: w.obj}, &res)
	}
	if err == nil {
		ls.started = true
		err = iv.openWebhook(ctx, ls, w, res.Webhook)
	}
	if err != nil {
		release()
		ls.retryAt = iv.opts.Now().Add(iv.opts.SourceRetry)
		log.WarnContext(ctx, "event source did not start", "plugin", w.plugin, "kind", w.obj.Kind, "object", w.obj.Metadata.Name, "error", err, "retryIn", iv.opts.SourceRetry)
		return
	}
	ls.release = release
}

// stopSource sends source/stop for key to the instance it runs on, unless
// that instance is gone, and reports whether no source runs there any more.
func (iv *Invoker) stopSource(ctx context.Context, key object.Key, ls *liveSource, log *slog.Logger) bool {
	if ls.release != nil {
		defer ls.release()
	}
	if !ls.started {
		return true
	}
	select {
	case <-ls.inst.Gone():
	default:
		ref := plugin.ObjectRef{APIVersion: key.APIVersion, Kind: key.Kind, Namespace: key.Namespace, Name: key.Name}
		if err := ls.inst.Call(ctx, plugin.MethodSourceStop, plugin.SourceStopParams{Object: ref}, nil); err != nil {
			log.WarnContext(ctx, "event source did not stop", "plugin", ls.plugin, "object", key.Name, "error", err)
			return false
		}
	}
	return true
}

// wantedObjects returns the objects of the kinds that served names a
// plugin for, with that plugin, unless their deletion was asked for: with
// SourcePlugin, the objects whose sources should run. Those whose deletion was
// asked for are leaving, by UID: it may still not come to that.
func (iv *Invoker) wantedObjects(ctx context.Context, served func(*catalog.Kind) string) (out map[object.Key]wantedObject, leaving map[string]wantedObject, err error) {
	out, leaving = map[object.Key]wantedObject{}, map[string]wantedObject{}
	cat := iv.catalog.Load()
	if cat == nil {
		return out, leaving, nil
	}
	var names []string
	var opts []store.ListOptions
	for _, k := range cat.Kinds() {
		if name := served(k); name != "" {
			names = append(names, name)
			opts = append(opts, store.ListOptions{APIVersion: k.APIVersion(), Kind: k.Names.Kind})
		}
	}
	// All as they are at one moment: objects of two kinds may change together.
	pages, err := iv.opts.Store.ListEach(ctx, opts...)
	if err != nil {
		return nil, nil, fmt.Errorf("list the objects of the plugins: %w", err)
	}
	for i, page := range pages {
		for _, rec := range page.Items {
			obj := rec.Object
			obj.Spec = rec.Effective
			if _, deleting := rec.Object.Status[StatusDeletionRequested]; deleting {
				leaving[obj.Metadata.UID] = wantedObject{obj: obj, plugin: names[i], leaving: true}
				continue
			}
			out[rec.Object.Key()] = wantedObject{obj: obj, plugin: names[i]}
		}
	}
	return out, leaving, nil
}

// SourcePlugin returns the plugin that serves the objects of k as event
// sources: the plugin of its Package, when it owns k and its manifest
// names k in roles.sources. It returns "" for any other kind.
func SourcePlugin(k *catalog.Kind) string {
	if k.Package == nil || k.Package.Spec.Plugin == nil {
		return ""
	}
	return servedBy(k, k.Package.Spec.Plugin.Roles.Sources)
}

// servedBy returns the plugin of the Package of k when it owns k and names
// it in role, the kinds of one role of its manifest, and "" otherwise.
func servedBy(k *catalog.Kind, role []string) string {
	if k.Package == nil || k.Spec == nil || k.Package.Spec.Plugin == nil || k.Spec.Owner.Plugin != k.Package.Name() {
		return ""
	}
	if !slices.ContainsFunc(role, func(n string) bool { return n == k.Names.Kind || n == k.Name() }) {
		return ""
	}
	return k.Spec.Owner.Plugin
}
