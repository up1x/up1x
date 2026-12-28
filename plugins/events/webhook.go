package events

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"time"
	"unicode/utf8"

	"github.com/up1x/up1x/sdk"
)

// typeNameWebhook is the type of a Source that takes requests.
const typeNameWebhook = "webhook"

// hookOf returns the webhook of the Source o, or nil for one that takes no
// requests, as while it is suspended.
func hookOf(o sdk.Object) *sdk.Webhook {
	if o.Spec["type"] != typeNameWebhook || o.Spec["suspend"] == true {
		return nil
	}
	return webhookOf(o.Spec)
}

// webhookOf returns the webhook that spec, that of a Source of type webhook,
// asks the kernel for.
func webhookOf(spec map[string]any) *sdk.Webhook {
	text := func(m map[string]any, name string) string {
		s, _ := m[name].(string)
		return s
	}
	h := &sdk.Webhook{Path: text(spec, "path"), IDHeader: text(spec, "idHeader")}
	h.Insecure, _ = spec["insecure"].(bool)
	if v, ok := spec["verify"].(map[string]any); ok {
		h.Verify = &sdk.WebhookVerify{Header: text(v, "header"), Prefix: text(v, "prefix"), Encoding: text(v, "encoding")}
		h.Verify.Secret, _ = sdk.SecretRefOf(v["secret"])
		if h.Verify.Encoding == "" {
			h.Verify.Encoding = "hex"
		}
	}
	return h
}

// takeWebhook emits the event of the request r for the webhook of o. A request
// that comes again has the same id, so the kernel keeps its event once.
func takeWebhook(ctx context.Context, k kernel, o sdk.Object, r sdk.WebhookRequest) error {
	uid, _ := o.Metadata["uid"].(string)
	data := map[string]any{}
	if v, ok := jsonOf(r.Body); ok {
		data["json"] = v
	} else if utf8.Valid(r.Body) {
		data["text"] = string(r.Body)
	}
	return k.EmitEvent(ctx, map[string]any{
		"specversion": "1.0", "source": o.Name(), "id": uid + "/" + r.ID, "type": typeHook,
		"time": time.Now().UTC().Format(time.RFC3339Nano), "datacontenttype": "application/json", "data": data,
	})
}

// jsonOf returns body as a value of JSON, and false when it is none.
func jsonOf(body []byte) (any, bool) {
	if !jsontext.Value(body).IsValid() {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	return sendable(v), true
}

// sendable returns v with each number that no message to the kernel can hold,
// such as an id beyond 2^53-1, as a string with its digits.
func sendable(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			x[k] = sendable(e)
		}
	case []any:
		for i, e := range x {
			x[i] = sendable(e)
		}
	case json.Number:
		if !sdk.ExactNumber(string(x)) {
			return string(x)
		}
	}
	return v
}
