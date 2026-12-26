package run

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/events"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
)

// The permissions of the event methods.
const (
	permissionEventsEmit    = "events:emit"
	permissionEventsWatch   = "events:watch"
	permissionSecretResolve = "secret:resolve"
)

// ReasonInvalidEvent is the reason with which event/emit refuses an event
// that is not a CloudEvent 1.0 in JSON, or that up1x does not take.
const ReasonInvalidEvent = "InvalidEvent"

// How much event/watch returns, and how long it waits for an event.
const (
	defaultEventLimit = 100
	maxEventLimit     = 1000
	// eventWait stays below the timeout of a call of a plugin.
	eventWait = 20 * time.Second
)

// mayCall refuses a plugin that does not hold permission.
func mayCall(inst *plugin.Instance, permission, method string) error {
	if slices.Contains(inst.Spec().Permissions, permission) {
		return nil
	}
	return jsonrpc.NewError(jsonrpc.CodeDenied, ReasonMissingPermission,
		fmt.Sprintf("plugin %s does not hold %s for %s", inst.Plugin(), permission, method))
}

// emitEvent answers event/emit: it checks the event and that its source
// is an object of a kind the plugin owns, names in it the Run of its
// runToken, masks it and adds it to the event log, once per source and id.
func (iv *Invoker) emitEvent(ctx context.Context, inst *plugin.Instance, p plugin.EventEmitParams) (any, error) {
	if err := mayCall(inst, permissionEventsEmit, plugin.MethodEventEmit); err != nil {
		return nil, err
	}
	var masker *secret.Masker
	run := ""
	if p.RunToken != "" {
		b, err := iv.binding(inst, p.RunToken)
		if err != nil {
			return nil, err
		}
		masker, run = b.masker, b.run
	}
	cat := iv.catalog.Load()
	if cat == nil {
		return nil, jsonrpc.NewError(jsonrpc.CodeWaiting, ConditionWorkspaceNotLoaded, ErrWorkspaceNotLoaded.Error())
	}
	ev := p.Event
	// Only the kernel names the Run an event was born from.
	delete(ev, events.ExtensionRun)
	if err := checkEvent(ev); err != nil {
		return nil, err
	}
	typ, _ := ev["type"].(string)
	if data, ok := ev["data"]; ok {
		masked, err := events.MaskSensitive(events.SchemaFor(cat, inst.Plugin(), typ), data)
		if err != nil {
			return nil, err
		}
		ev["data"] = masked
	}
	for k, v := range ev {
		// The source is an object the plugin owns, checked below.
		if k != "specversion" && k != "source" {
			ev[k] = masker.Value(v)
		}
	}
	if run != "" {
		ev[events.ExtensionRun] = run
	}
	source, _ := ev["source"].(string)
	err := iv.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		if err := ownedSource(ctx, tx, cat, inst.Plugin(), source); err != nil {
			return err
		}
		depth := 0
		if run != "" {
			c, err := Get(ctx, tx, run)
			if err != nil {
				return err
			}
			depth = c.Spec.Depth
		}
		return events.Append(ctx, tx, ev, depth)
	})
	if e, ok := errors.AsType[*jsonrpc.Error](err); ok {
		return nil, e
	}
	if err != nil {
		return nil, err
	}
	return plugin.Empty{}, nil
}

// checkEvent refuses an event that is not a CloudEvent 1.0 in JSON, or
// that up1x does not take.
func checkEvent(ev map[string]any) error {
	if err := events.Check(ev); err != nil {
		return jsonrpc.NewError(jsonrpc.CodeInvalidParams, ReasonInvalidEvent, err.Error())
	}
	if _, ok := ev["data_base64"]; ok {
		// Data in base64 could not be masked.
		return jsonrpc.NewError(jsonrpc.CodeInvalidParams, ReasonInvalidEvent, "the data of an event is JSON, not data_base64")
	}
	if err := checkNumbers(ev, ""); err != nil {
		// No message can hold such a number, so nobody could read the event,
		// nor any after it.
		return jsonrpc.NewError(jsonrpc.CodeInvalidParams, ReasonInvalidEvent, err.Error())
	}
	return nil
}

// ownedSource refuses source unless it names an object of a kind that the
// plugin owner owns, such as one of its Sources, and no object of a kind
// another plugin owns: a name that two plugins share would let one speak
// for the other.
func ownedSource(ctx context.Context, tx *store.Tx, cat *catalog.Catalog, owner, source string) error {
	if source == events.SourceSystem || strings.Contains(source, "/") {
		return jsonrpc.NewError(jsonrpc.CodeDenied, ReasonNotOwner,
			fmt.Sprintf("the source %s of the event is no object of a kind that plugin %s owns", source, owner))
	}
	owned := false
	for _, k := range cat.Kinds() {
		if k.Spec == nil || k.Spec.Owner.Plugin == "" {
			continue
		}
		_, err := tx.Get(ctx, object.Key{APIVersion: k.APIVersion(), Kind: k.Names.Kind, Namespace: object.DefaultNamespace, Name: source})
		switch {
		case errors.Is(err, store.ErrNotFound):
		case err != nil:
			return err
		case k.Spec.Owner.Plugin == owner:
			owned = true
		default:
			return jsonrpc.NewError(jsonrpc.CodeDenied, ReasonNotOwner,
				fmt.Sprintf("the source %s of the event is also the %s %s of plugin %s; rename one of them", source, k.Names.Kind, source, k.Spec.Owner.Plugin))
		}
	}
	if !owned {
		return jsonrpc.NewError(jsonrpc.CodeDenied, ReasonNotOwner,
			fmt.Sprintf("the source %s of the event is no object of a kind that plugin %s owns", source, owner))
	}
	return nil
}

// watchEvents answers event/watch: the events after the cursor, waiting a
// while for one when there is none yet.
func (iv *Invoker) watchEvents(ctx context.Context, inst *plugin.Instance, p plugin.EventWatchParams) (any, error) {
	if err := mayCall(inst, permissionEventsWatch, plugin.MethodEventWatch); err != nil {
		return nil, err
	}
	// A plugin that watches is busy, so it is not stopped as idle.
	defer inst.Hold()()
	limit := p.Limit
	if limit <= 0 {
		limit = defaultEventLimit
	}
	limit = min(limit, maxEventLimit)
	var after int64
	var err error
	if p.Cursor == "" {
		after, err = iv.opts.Store.LastEvent(ctx)
	} else if after, err = strconv.ParseInt(p.Cursor, 10, 64); err != nil || after < 0 {
		return nil, jsonrpc.NewError(jsonrpc.CodeInvalidParams, "InvalidParams", "cursor "+p.Cursor+" is not one event/watch returned")
	}
	if err != nil {
		return nil, err
	}
	wctx, cancel := context.WithTimeout(ctx, eventWait)
	defer cancel()
	read := iv.opts.Store.WaitEvents
	if p.NoWait {
		read = iv.opts.Store.EventsAfter
	}
	got, lost, err := read(wctx, after, p.Source, limit)
	if err != nil {
		return nil, err
	}
	out := plugin.EventWatchResult{Events: []map[string]any{}, Lost: lost}
	for _, e := range got {
		v, err := value.Decode(e.JSON)
		if err != nil {
			return nil, fmt.Errorf("read event %s/%s: %w", e.Source, e.ID, err)
		}
		m, _ := v.(map[string]any)
		out.Events = append(out.Events, m)
		after = e.Seq
	}
	if lost && len(got) == 0 {
		if after, err = iv.opts.Store.LastEvent(ctx); err != nil {
			return nil, err
		}
	}
	out.Cursor = strconv.FormatInt(after, 10)
	return out, nil
}
