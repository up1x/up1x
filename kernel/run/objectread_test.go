package run_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// read runs action read on host, whose plugin reads objects as inputs
// say, and returns its outputs.
func (e *execEnv) read(host store.Record, inputs map[string]any) map[string]any {
	e.t.Helper()
	inputs["do"] = "get"
	name := e.submit(host, "read", runOptions{inputs: inputs})
	return e.awaitPhase(name, kinds.PhaseSucceeded).Status.Outputs
}

func machineRef(name string) map[string]any {
	return map[string]any{"apiVersion": "machines.example.com/v1", "kind": "Machine", "name": name}
}

func TestOutsideARunAPluginReadsListsAndWatchesTheObjectsOfItsKinds(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t, nil, nil)
	host := e.machine("ctl", "")
	e.machine("web", `{"size": 2}`)
	db := e.machine("db", "")
	got := e.read(host, map[string]any{"outside": true, "object": machineRef("web")})
	if spec, _ := got["spec"].(map[string]any); got["name"] != "web" || spec["size"] == nil {
		t.Fatalf("object/get outside a Run gave %v, want web with its spec", got)
	}
	list := e.read(host, map[string]any{"outside": true, "list": true, "object": machineRef("")})
	if names, _ := list["names"].([]any); len(names) != 3 || names[0] != "ctl" || names[1] != "db" || names[2] != "web" {
		t.Fatalf("object/list gave %v, want ctl, db and web", list)
	}
	if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		cur, err := tx.Get(t.Context(), db.Object.Key())
		if err != nil {
			return err
		}
		return tx.Delete(t.Context(), cur.Object.Key(), cur.Object.Metadata.ResourceVersion)
	}); err != nil {
		t.Fatal(err)
	}
	from, _ := list["resourceVersion"].(string)
	for range 10 {
		w := e.read(host, map[string]any{"outside": true, "watch": true, "from": from, "object": machineRef("")})
		events, _ := w["events"].([]any)
		if len(events) != 1 {
			t.Fatalf("object/watch gave %v, want one change", w)
		}
		ev, _ := events[0].(map[string]any)
		if ev["type"] == "DELETED" && ev["name"] == "db" {
			return
		}
		from, _ = w["resourceVersion"].(string)
	}
	t.Fatal("object/watch never gave the deletion of db")
}

func TestObjectGetOfAKindOfAnotherPluginIsDenied(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t, nil, gadgetFiles())
	host := e.machine("ctl", "")
	e.objectOf("gadgets.example.com/Gadget", "g", "")
	gadget := map[string]any{"apiVersion": "gadgets.example.com/v1", "kind": "Gadget", "name": "g"}
	for name, in := range map[string]map[string]any{
		"get":   {"outside": true, "object": gadget},
		"list":  {"outside": true, "list": true, "object": gadget},
		"watch": {"outside": true, "watch": true, "object": gadget},
	} {
		if got := e.read(host, in); got["code"] != json.Number("-32010") || got["reason"] != run.ReasonNotOwner {
			t.Errorf("%s: gave %v, want -32010 %s", name, got, run.ReasonNotOwner)
		}
	}
}

func TestWithinARunAPluginReadsAnObjectOfItsKindsThatTheTargetDoesNotReferTo(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t, nil, nil)
	host := e.machine("ctl", "")
	e.machine("db", "")
	if got := e.read(host, map[string]any{"object": machineRef("db")}); got["name"] != "db" {
		t.Fatalf("object/get within a Run gave %v, want db", got)
	}
}

func TestObjectWatchFromAResourceVersionNoLongerKeptIsExpired(t *testing.T) {
	t.Parallel()
	e := newExecEnvWith(t, execSetup{files: machineFiles(), kinds: []string{"Machine"}, actions: execActionNames, storeClock: true})
	e.start()
	e.machine("web", "")
	e.clock.add(store.ChangeAge + time.Minute)
	host := e.machine("ctl", "")
	if err := e.store.Prune(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := e.read(host, map[string]any{"outside": true, "watch": true, "from": "1", "object": machineRef("")})
	if got["code"] != json.Number("-32013") || got["reason"] != "Compacted" {
		t.Fatalf("object/watch from 1 gave %v, want -32013 Compacted", got)
	}
}

func TestAReferenceToAnObjectMadeAgainIsRefusedThoughThePluginOwnsItsKind(t *testing.T) {
	t.Parallel()
	e := newSourceEnv(t, "")
	gadget := func(name string) object.Key {
		o := kerneltest.Object(t, e.ws.Catalog, "gadgets.example.com/Gadget", name, "")
		return o.Key()
	}
	e.objectSpec("Gadget", "web2", map[string]any{})
	web1 := e.objectSpec("Gadget", "web1", map[string]any{"peer": "gadget/web2", "test": map[string]any{"do": "get", "object": map[string]any{
		"apiVersion": "gadgets.example.com/v1", "kind": "Gadget", "name": "web2",
	}}})
	get := func() run.Created { return e.invoke(e.start(web1, "run", nil)) }
	wantPhase(t, get(), kinds.PhaseSucceeded, "")
	// web2 is deleted and made again: the peer web1 was rendered with is
	// gone, and the new web2 is not it.
	key := gadget("web2")
	err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		cur, err := tx.Get(t.Context(), key)
		if err != nil {
			return err
		}
		if err := tx.Delete(t.Context(), key, cur.Object.Metadata.ResourceVersion); err != nil {
			return err
		}
		cur.Object.Metadata = object.Meta{Name: "web2", UID: "uid-web2-again"}
		_, err = tx.Create(t.Context(), store.Record{Object: cur.Object, Effective: cur.Effective, Rendered: cur.Rendered}, &store.Author{Principal: "user:budi", FieldManager: "test"})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	wantRefused(t, get(), jsonrpc.CodeDenied, run.ReasonObjectNotReferenced)
}
