package sdk

import (
	"context"
	"encoding/json/jsontext"

	"github.com/up1x/up1x/sdk/internal/rpc"
)

// capabilityWebhook is the capability of a kernel that takes requests for
// webhooks, and of a plugin whose sources have them.
const capabilityWebhook = "webhook"

// Webhook says which requests an event source takes: those that a POST to
// /hooks/ and Path of the server brings and that Verify holds for, or any with
// Insecure. The kernel verifies them, so the plugin never gets the key.
type Webhook struct {
	Path     string         `json:"path"`
	Verify   *WebhookVerify `json:"verify,omitzero"`
	Insecure bool           `json:"insecure,omitzero"`
	// IDHeader is the header that names the delivery. Without it, or in a
	// request that lacks it, the digest of the body does.
	IDHeader string `json:"idHeader,omitzero"`
}

// WebhookVerify says how a request is signed: Header holds Prefix and then the
// HMAC-SHA256 of the body with the value of Secret, in Encoding, hex or base64.
// Secret is a reference that a field of the spec of the object holds.
type WebhookVerify struct {
	Secret   SecretRef `json:"secret"`
	Header   string    `json:"header"`
	Prefix   string    `json:"prefix,omitzero"`
	Encoding string    `json:"encoding"`
}

// WebhookRequest is a request for a webhook that the kernel verified.
type WebhookRequest struct {
	// ID is the same for the same delivery.
	ID   string
	Body []byte
}

// WebhookFunc takes a request for the webhook of o, whose source runs. Return
// nil only once Server.EmitEvent has added its event: the sender is then told
// that it arrived, and else that it has to send it again.
type WebhookFunc func(ctx context.Context, o Object, r WebhookRequest) error

type webhookHandler struct {
	of   func(o Object) *Webhook
	take WebhookFunc
}

// Webhook registers the webhooks of the sources of kind, which Source registers
// too: of returns that of an object, or nil for one without, and take gets its
// requests. A kernel that is no server takes none, and of is then not called.
func (s *Server) Webhook(kind string, of func(o Object) *Webhook, take WebhookFunc) {
	s.checkKind(kind)
	s.hooks[kind] = webhookHandler{of: of, take: take}
}

// HasWebhooks reports whether the kernel takes requests for webhooks.
func (k Kernel) HasWebhooks() bool {
	_, ok := k.Capabilities[capabilityWebhook]
	return ok
}

type sourceStartResult struct {
	Webhook *Webhook `json:"webhook,omitzero"`
}

type sourceRequestParams struct {
	Object ObjectRef `json:"object"`
	ID     string    `json:"id"`
	Body   []byte    `json:"body"`
}

// sourceRequest answers source/request.
func (s *Server) sourceRequest(ctx context.Context, params jsontext.Value) (any, error) {
	var p sourceRequestParams
	if err := rpc.Unmarshal(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	p.Object.Namespace = ""
	s.mu.Lock()
	ls := s.live[p.Object]
	s.mu.Unlock()
	h, ok := s.hooks[p.Object.Kind]
	if ls == nil || !ok {
		return nil, &rpc.Error{Code: CodeNotFound, Message: "no source with a webhook runs for the object", Data: &rpc.ErrorData{Reason: "NoHandler"}}
	}
	if err := h.take(ctx, ls.object, WebhookRequest{ID: p.ID, Body: p.Body}); err != nil {
		return nil, wireError(ctx, err)
	}
	return empty{}, nil
}
