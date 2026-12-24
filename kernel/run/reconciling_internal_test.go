package run

import (
	"testing"

	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/store"
)

// The kernel gives up on a reconcile after a while, but its plugin goes on.
func TestAReconcileThatTheKernelGaveUpOnMayNotWriteOnceTheObjectChanged(t *testing.T) {
	t.Parallel()
	iv := NewInvoker(InvokerOptions{})
	at := func(uid, rv string) store.Record {
		return store.Record{Object: object.Object{Kind: "Machine", Metadata: object.Meta{Name: "web", UID: uid, ResourceVersion: rv}}}
	}
	key := func() object.Key { r := at("", ""); return r.Object.Key() }()
	timeout := jsonrpc.NewError(jsonrpc.CodeTimeout, "Timeout", "timed out")
	still := jsonrpc.NewError(jsonrpc.CodeConflict, reasonStillReconciling, "a reconcile still runs")
	check := func(what string, rec store.Record, ok bool) {
		t.Helper()
		if err := iv.checkReconciled(rec); (err == nil) != ok {
			t.Errorf("%s: %v, want it allowed: %v", what, err, ok)
		}
	}
	check("a write to an object that is not reconciled", at("a", "7"), true)

	iv.beginReconcile(key, "a", "1")
	check("a write to the object as it was sent", at("a", "1"), true)
	iv.wroteReconciled(at("a", "2"))
	if last, refused, runs := iv.endReconcile(key, timeout); last != "2" || refused || !runs {
		t.Errorf("end = %s, refused %v, runs %v; want 2, and that it may still run", last, refused, runs)
	}
	check("a late write to the object as the reconcile left it", at("a", "2"), true)
	check("a late write to the object that changed", at("a", "3"), false)
	check("a late write to the object made again", at("b", "2"), false)

	// Another reconcile is refused by the plugin, as the first still runs: what
	// comes meanwhile is from the first.
	iv.beginReconcile(key, "a", "3")
	check("a late write while another reconcile is sent", at("a", "3"), false)
	if _, _, runs := iv.endReconcile(key, still); !runs {
		t.Error("the first reconcile does not count as running any more")
	}
	check("a late write after that", at("a", "3"), false)

	// One that the plugin takes tells that the first has ended.
	iv.beginReconcile(key, "a", "3")
	if _, _, runs := iv.endReconcile(key, nil); runs {
		t.Error("a reconcile that was answered counts as running")
	}
	iv.beginReconcile(key, "a", "3")
	check("a write of the next reconcile", at("a", "3"), true)
	if _, refused, _ := iv.endReconcile(key, nil); refused {
		t.Error("the next reconcile counts as refused")
	}
}
