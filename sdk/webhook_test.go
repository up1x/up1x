package sdk

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

// webhookServer is a server whose Widgets have the webhook w, and that keeps
// the requests it takes.
func webhookServer(got chan<- string) *Server {
	s := newTestServer()
	s.Source("Widget", func(ctx context.Context, _ Object) error { <-ctx.Done(); return nil })
	s.Webhook("Widget", func(o Object) *Webhook { return &Webhook{Path: o.Name(), Insecure: true} },
		func(_ context.Context, o Object, r WebhookRequest) error {
			if len(r.Body) == 0 {
				return errors.New("nothing in it")
			}
			got <- fmt.Sprintf("%s %s %s", o.Name(), r.ID, r.Body)
			return nil
		})
	return s
}

const helloWebhook = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersions":["1"],"kernel":"0.1.0","capabilities":{"webhook":{}},"grantedPermissions":[],"project":"p"}}`

func sourceRequest(id int, name, body string) string {
	return `{"jsonrpc":"2.0","id":` + itoa(id) + `,"method":"source/request","params":{"object":{"apiVersion":"test.up1x.dev/v1alpha1","kind":"Widget","namespace":"default","name":"` + name + `"},"id":"d-1","body":"` + body + `"}}`
}

func TestAWebhookIsAskedForAndTakesTheRequestsOfItsObject(t *testing.T) {
	got := make(chan string, 1)
	k := start(t, webhookServer(got))
	k.send(helloWebhook)
	res, _ := k.recv()["result"].(map[string]any)
	if caps, _ := res["capabilities"].(map[string]any); caps["webhook"] == nil {
		t.Errorf("initialize = %v, want the capability webhook", res)
	}
	k.send(sourceRequest(2, "w", "aGk="))
	if m := k.recv(); m["error"] == nil {
		t.Errorf("a request before the source started = %v, want an error", m)
	}
	k.send(sourceStart(3, 1))
	res, _ = k.recv()["result"].(map[string]any)
	if hook, _ := res["webhook"].(map[string]any); hook["path"] != "w" || hook["insecure"] != true {
		t.Errorf("source/start = %v, want the webhook", res)
	}
	k.send(sourceRequest(4, "w", "aGk="))
	if m := k.recv(); m["error"] != nil || <-got != "w d-1 hi" {
		t.Errorf("source/request = %v", m)
	}
	k.send(sourceRequest(5, "w", ""))
	if m := k.recv(); m["error"] == nil {
		t.Errorf("a request that the plugin cannot take = %v, want an error", m)
	}
	k.send(sourceRequest(6, "other", "aGk="))
	if m := k.recv(); m["error"] == nil {
		t.Errorf("a request for another object = %v, want an error", m)
	}
}

func TestAKernelWithoutWebhooksIsAskedForNone(t *testing.T) {
	k := start(t, webhookServer(nil))
	k.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersions":["1"],"kernel":"0.1.0","grantedPermissions":[],"project":"p"}}`)
	k.recv()
	k.send(sourceStart(2, 1))
	if m := k.recv(); m["error"] != nil || len(m["result"].(map[string]any)) != 0 {
		t.Errorf("source/start = %v, want an empty answer", m)
	}
}

func TestTheCallbackOfAWebhookMayCallTheServerAndTheKernel(t *testing.T) {
	s := newTestServer()
	s.Source("Widget", func(ctx context.Context, _ Object) error { <-ctx.Done(); return nil })
	s.Webhook("Widget", func(o Object) *Webhook {
		if _, err := s.SetStatus(t.Context(), ObjectRef{Kind: "Widget", Name: o.Name()}, map[string]any{"project": s.Kernel().Project}); err != nil {
			t.Error(err)
		}
		return &Webhook{Path: o.Name(), Insecure: true}
	}, nil)
	k := start(t, s)
	k.send(helloWebhook)
	k.recv()
	k.send(sourceStart(2, 1))
	got := make(chan map[string]any)
	go func() { got <- k.recv() }()
	select {
	case m := <-got:
		if m["method"] != "object/status" {
			t.Fatalf("message = %v, want the call of the callback", m)
		}
		k.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%v,"result":{"resourceVersion":"1"}}`, m["id"]))
	case <-time.After(20 * time.Second):
		t.Fatal("the callback hangs")
	}
	if m := k.recv(); m["error"] != nil {
		t.Errorf("source/start = %v", m)
	}
}
