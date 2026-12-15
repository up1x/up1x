package events

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/store"
)

// Record makes the system events of each change of st and adds them to the
// event log, until ctx ends or st is closed. It goes on after the last change
// it handled before, so a kernel that restarts misses no change it kept;
// events are built from the object as it stands when the change is handled,
// so a condition that passed quickly may be left out, never the last one.
// A failed read or write, or an end of the changes while st is open, is
// logged to log and tried again after a backoff.
// now gives the time of the events.
func Record(ctx context.Context, st *store.Store, now func() time.Time, log *slog.Logger) {
	wait := retryFirst
	for {
		handled, err := recordFromLast(ctx, st, now)
		if ctx.Err() != nil || st.Closed() {
			return
		}
		if err == nil {
			err = errors.New("the changes of the store ended")
		}
		if handled {
			wait = retryFirst
		}
		log.WarnContext(ctx, "system events failed, trying again", "error", err, "in", wait)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(2*wait, retryMax)
	}
}

// The backoff of Record after a failure: it doubles from retryFirst up to
// retryMax, and starts again from retryFirst once a change is handled.
const (
	retryFirst = 100 * time.Millisecond
	retryMax   = 30 * time.Second
)

// recordFromLast records the changes after the last one handled. handled
// tells whether it handled one.
func recordFromLast(ctx context.Context, st *store.Store, now func() time.Time) (handled bool, err error) {
	from, err := st.SystemEventsThrough(ctx)
	for err == nil {
		var h bool
		h, err = record(ctx, st, from, now)
		handled = handled || h
		if !errors.Is(err, store.ErrCompacted) {
			break
		}
		err = nil
		// The changes since the last one handled are gone; go on with the
		// next one.
		from = ""
	}
	return handled, err
}

// writeTx runs a write transaction of the recorder; the tests make it fail.
var writeTx = (*store.Store).Tx

func record(ctx context.Context, st *store.Store, from string, now func() time.Time) (handled bool, err error) {
	for ch, err := range st.Watch(ctx, from) {
		if err != nil {
			return handled, err
		}
		err := writeTx(st, ctx, func(tx *store.Tx) error { return recordChange(ctx, tx, ch, now()) })
		if err != nil {
			return handled, fmt.Errorf("record system events: %w", err)
		}
		handled = true
	}
	return handled, nil
}

// recordChange adds the system events of ch to the event log within tx,
// and records that ch is handled.
func recordChange(ctx context.Context, tx *store.Tx, ch store.Change, at time.Time) error {
	var obj *object.Object
	if ch.Type != store.Deleted {
		rec, err := tx.Get(ctx, ch.Key)
		switch {
		case err == nil && rec.Object.Metadata.UID == ch.UID:
			obj = &rec.Object
		case err != nil && !errors.Is(err, store.ErrNotFound):
			return err
		}
	}
	depths := map[string]int{}
	for _, ev := range systemEvents(ch, obj, at) {
		run, _ := ev[ExtensionRun].(string)
		if _, ok := depths[run]; !ok && run != "" {
			d, err := runDepth(ctx, tx, run)
			if err != nil {
				return err
			}
			depths[run] = d
		}
		if err := Append(ctx, tx, ev, depths[run]); err != nil {
			return err
		}
	}
	return tx.SetSystemEventsThrough(ctx, ch.ResourceVersion)
}

// Append adds the CloudEvent ev to the event log within tx, with depth,
// that of the Run it was born from.
func Append(ctx context.Context, tx *store.Tx, ev map[string]any, depth int) error {
	data, err := jsonv2.Marshal(ev, jsonv2.Deterministic(true))
	if err != nil {
		return err
	}
	source, _ := ev["source"].(string)
	id, _ := ev["id"].(string)
	_, err = tx.AppendEvent(ctx, source, id, depth, data)
	return err
}

// runDepth returns the depth of the Run named name, or 0 when it is gone.
func runDepth(ctx context.Context, tx *store.Tx, name string) (int, error) {
	rec, err := tx.Get(ctx, object.Key{APIVersion: kinds.APIVersion, Kind: kinds.Run, Namespace: object.DefaultNamespace, Name: name})
	if errors.Is(err, store.ErrNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n, _ := rec.Object.Spec["depth"].(json.Number)
	d, _ := n.Int64()
	return int(d), nil
}

// System returns a system event of type typ with id, about the object
// kind/name, born from the Run run if any.
func System(typ, id, kind, name, run string, data map[string]any, at time.Time) map[string]any {
	ev := map[string]any{
		"specversion": SpecVersion, "id": id, "source": SourceSystem, "type": typ, "subject": strings.ToLower(kind) + "/" + name,
		"time": at.UTC().Format(time.RFC3339Nano), "datacontenttype": "application/json", "data": data,
	}
	if run != "" {
		ev[ExtensionRun] = run
	}
	return ev
}

// systemEvents returns the system events of the change ch, with obj the
// object as it stands now, or nil when it is gone. Each id is the same for
// the same happening, so a change handled twice adds no event. The phases
// of Runs are not among them: a Run adds them as it enters each.
func systemEvents(ch store.Change, obj *object.Object, at time.Time) []map[string]any {
	kernel := ch.Key.APIVersion == kinds.APIVersion
	run := ch.Run
	if kernel && ch.Key.Kind == kinds.Run {
		run = ch.Key.Name
	}
	ref := map[string]any{
		"apiVersion": ch.Key.APIVersion, "kind": ch.Key.Kind, "namespace": ch.Key.Namespace, "name": ch.Key.Name, "uid": ch.UID,
	}
	mk := func(typ, id, run string, data map[string]any) map[string]any {
		return System(typ, id, ch.Key.Kind, ch.Key.Name, run, data, at)
	}
	out := []map[string]any{mk(TypeObjectChanged, ch.UID+"/"+ch.ResourceVersion, run, map[string]any{
		"type": string(ch.Type), "object": ref, "resourceVersion": ch.ResourceVersion,
	})}
	if obj == nil {
		return out
	}
	for _, c := range conditions(obj) {
		id := strings.Join([]string{ch.UID, str(c["type"]), str(c["status"]), str(c["lastTransitionTime"])}, "/")
		out = append(out, mk(TypeObjectCondition, id, run, map[string]any{"object": ref, "condition": c}))
		if kernel && ch.Key.Kind == kinds.Plugin && c["type"] == kinds.ConditionReady {
			out = append(out, mk(TypePluginHealth, "health/"+id, run, map[string]any{
				"plugin": ch.Key.Name, "healthy": c["status"] == string(object.ConditionTrue), "reason": str(c["reason"]), "message": str(c["message"]),
			}))
		}
	}
	if kernel && ch.Key.Kind == kinds.Input && ch.Type == store.Added {
		data := map[string]any{"input": ch.Key.Name, "run": str(obj.Spec["runRef"]), "type": str(obj.Spec["type"])}
		if p := str(obj.Spec["prompt"]); p != "" {
			data["prompt"] = p
		}
		out = append(out, mk(TypeInputRequested, ch.UID, str(obj.Spec["runRef"]), data))
	}
	return out
}

// conditions returns the conditions of the status of obj.
func conditions(obj *object.Object) []map[string]any {
	list, _ := obj.Status["conditions"].([]any)
	var out []map[string]any
	for _, c := range list {
		if m, ok := c.(map[string]any); ok && str(m["type"]) != "" {
			out = append(out, m)
		}
	}
	return out
}

func str(v any) string {
	s, _ := v.(string)
	return s
}
