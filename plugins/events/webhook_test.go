package events

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/up1x/up1x/sdk"
)

func TestARequestOfAWebhookIsOneEventHoweverOftenItComes(t *testing.T) {
	t.Parallel()
	k := &fakeKernel{}
	o := sourceObject(map[string]any{"type": "webhook", "path": "p", "insecure": true}, "")
	for body, want := range map[string]string{
		"{\"id\": 820982911946154508,\n \"ok\": [true, 12, -1.50, 1e3]}":                            `{"json":{"id":"820982911946154508","ok":[true,12,-1.50,1e3]}}`,
		`[9007199254740991, 9007199254740992, 0.1, 0.10000000000000000555, 1e999, 1e-999, 0.0, -0]`: `{"json":[9007199254740991,"9007199254740992",0.1,"0.10000000000000000555","1e999","1e-999",0.0,-0]}`,
		"plain":         `{"text":"plain"}`,
		`{"a":1,"a":2}`: `{"text":"{\"a\":1,\"a\":2}"}`,
		"":              `{"text":""}`,
		"\xff\xfe":      `{}`,
	} {
		for range 2 {
			if err := takeWebhook(t.Context(), k, o, sdk.WebhookRequest{ID: "of " + body, Body: []byte(body)}); err != nil {
				t.Fatal(err)
			}
		}
		ev := k.event("u1/of " + body)
		data, err := json.Marshal(ev["data"])
		if err != nil || string(data) != want || ev["type"] != "dev.up1x.events.webhook" || ev["source"] != "tick" {
			t.Errorf("event of %q = %v with the data %s (%v), want %s", body, ev, data, err, want)
		}
	}
	if len(k.logged()) != 6 {
		t.Errorf("events = %q, want one for each request", k.logged())
	}
}

func TestASourceOfAWebhookSaysHowItsRequestsAreVerified(t *testing.T) {
	t.Parallel()
	verify := map[string]any{"secret": map[string]any{"secret": "gh", "key": "value"}, "header": "X-Sig"}
	for name, c := range map[string]struct {
		spec map[string]any
		want string
	}{
		"verified":          {map[string]any{"path": "github", "verify": verify, "idHeader": "X-Id"}, ""},
		"insecure":          {map[string]any{"path": "a/b.c", "insecure": true}, ""},
		"neither":           {map[string]any{"path": "github"}, "needs verify"},
		"insecure is false": {map[string]any{"path": "github", "insecure": false}, "needs verify"},
		"both":              {map[string]any{"path": "github", "verify": verify, "insecure": true}, "write one of them"},
		"no path":           {map[string]any{"verify": verify}, "needs the path"},
		"an absolute path":  {map[string]any{"path": "/github", "verify": verify}, "needs the path"},
		"a path upwards":    {map[string]any{"path": "a/../b", "verify": verify}, "needs the path"},
		"a url":             {map[string]any{"path": "github", "verify": verify, "url": "https://example.com"}, "url is not a field of a Source of type webhook"},
	} {
		c.spec["type"] = "webhook"
		problems := check(c.spec, true)
		if (c.want == "") != (len(problems) == 0) || (c.want != "" && !strings.Contains(problems[0].Message, c.want)) {
			t.Errorf("check of %s = %v, want %q", name, problems, c.want)
		}
	}
	h := webhookOf(map[string]any{"type": "webhook", "path": "github", "verify": verify, "idHeader": "X-Id"})
	if h.Path != "github" || h.IDHeader != "X-Id" || h.Insecure || *h.Verify != (sdk.WebhookVerify{Secret: sdk.SecretRef{Secret: "gh", Key: "value"}, Header: "X-Sig", Encoding: "hex"}) {
		t.Errorf("webhook = %+v %+v", h, h.Verify)
	}
}
