package sdk

import (
	"context"
	"encoding/json"
	"testing"
)

func TestAControllerIsAnnouncedAndAnswersReconcile(t *testing.T) {
	s := newTestServer()
	got := make(chan string, 1)
	s.Reconcile("Widget", func(_ context.Context, o Object) error {
		got <- o.Name()
		return nil
	})
	k := start(t, s)
	k.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersions":["1"],"kernel":"0.1.0","grantedPermissions":[],"project":"shop"}}`)
	res, _ := k.recv()["result"].(map[string]any)
	roles, _ := res["roles"].(map[string]any)
	if c, _ := roles["controllers"].([]any); len(c) != 1 || c[0] != "Widget" {
		t.Fatalf("roles = %v, want the controller Widget", roles)
	}
	k.send(`{"jsonrpc":"2.0","id":2,"method":"object/reconcile","params":{"object":{"apiVersion":"test.up1x.dev/v1alpha1","kind":"Widget","metadata":{"name":"w"}}}}`)
	if m := k.recv(); m["result"] == nil {
		t.Fatalf("object/reconcile = %v", m)
	}
	if name := <-got; name != "w" {
		t.Errorf("reconciled %q, want w", name)
	}
}

// answer reads the next call of the plugin, checks its method, and answers
// it with result, returning its params.
func (k *kernel) answer(method, result string) map[string]any {
	k.t.Helper()
	m := k.recv()
	if m["method"] != method {
		k.t.Fatalf("call = %v, want %s", m, method)
	}
	id, _ := json.Marshal(m["id"])
	k.send(`{"jsonrpc":"2.0","id":` + string(id) + `,"result":` + result + `}`)
	p, _ := m["params"].(map[string]any)
	return p
}

func TestListObjectsReadsEveryPageAndWatchesFromTheFirst(t *testing.T) {
	s := newTestServer()
	k := start(t, s)
	k.send(`{"jsonrpc":"2.0","id":1,"method":"$/health"}`)
	k.recv()
	type listed struct {
		objs []Object
		rv   string
		err  error
	}
	got := make(chan listed, 1)
	go func() {
		objs, rv, err := s.ListObjects(context.Background(), "test.up1x.dev/v1alpha1", "Widget")
		got <- listed{objs, rv, err}
	}()
	obj := func(name string) string {
		return `{"apiVersion":"test.up1x.dev/v1alpha1","kind":"Widget","metadata":{"name":"` + name + `"}}`
	}
	if p := k.answer("object/list", `{"items":[`+obj("a")+`],"continue":"next","resourceVersion":"7"}`); p["continue"] != nil {
		t.Fatalf("first page params = %v, want no continue", p)
	}
	if p := k.answer("object/list", `{"items":[`+obj("b")+`],"resourceVersion":"9"}`); p["continue"] != "next" {
		t.Fatalf("second page params = %v, want continue next", p)
	}
	l := <-got
	if l.err != nil || len(l.objs) != 2 || l.objs[1].Name() != "b" || l.rv != "7" {
		t.Fatalf("ListObjects = %+v, want a and b and the resourceVersion 7 of the first page", l)
	}

	watched := make(chan ObjectEvents, 1)
	go func() {
		ev, err := s.WatchObjects(context.Background(), "test.up1x.dev/v1alpha1", "Widget", "7")
		if err != nil {
			t.Error(err)
		}
		watched <- ev
	}()
	if p := k.answer("object/watch", `{"events":[{"type":"DELETED","object":`+obj("a")+`}],"resourceVersion":"8"}`); p["resourceVersion"] != "7" {
		t.Fatalf("watch params = %v, want resourceVersion 7", p)
	}
	if ev := <-watched; len(ev.Events) != 1 || ev.Events[0].Type != "DELETED" || ev.ResourceVersion != "8" {
		t.Fatalf("WatchObjects = %+v", ev)
	}
}

func TestAnObjectIsNeverReconciledTwiceAtOnce(t *testing.T) {
	s := newTestServer()
	started, release := make(chan string, 4), make(chan struct{})
	s.Reconcile("Widget", func(_ context.Context, o Object) error {
		started <- o.Name()
		<-release
		return nil
	})
	k := start(t, s)
	send := func(id int, name string) {
		k.send(`{"jsonrpc":"2.0","id":` + itoa(id) + `,"method":"object/reconcile","params":{"object":{"apiVersion":"test.up1x.dev/v1alpha1","kind":"Widget","metadata":{"name":"` + name + `"}}}}`)
	}
	send(1, "w")
	<-started
	// The kernel gave up on the first and asks again.
	send(2, "w")
	e, _ := k.recv()["error"].(map[string]any)
	if d, _ := e["data"].(map[string]any); d["reason"] != "AlreadyReconciling" {
		t.Fatalf("second reconcile = %v, want it refused", e)
	}
	// Another object does not wait for it.
	send(3, "other")
	if name := <-started; name != "other" {
		t.Fatalf("reconciled %q, want other", name)
	}
	close(release)
	for range 2 {
		if m := k.recv(); m["error"] != nil {
			t.Fatalf("reconcile = %v", m)
		}
	}
	send(4, "w")
	if m := k.recv(); m["error"] != nil {
		t.Errorf("reconcile after the first ended = %v", m)
	}
}
