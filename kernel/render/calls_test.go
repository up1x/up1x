package render_test

import (
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/render"
)

func TestACallNamedByATargetIsResolvedAsAReference(t *testing.T) {
	cat := newCatalog(t, testFiles)
	run := render.StaticCall{Action: "restart"}
	got, err := render.Named(cat, run, "service.web.example.com/shop")
	if err != nil || got != (render.StaticCall{APIVersion: "web.example.com/v1", Kind: "Service", Name: "shop", Action: "restart"}) {
		t.Errorf("Named = %+v %v, want the Service shop", got, err)
	}
	if got, err := render.Named(cat, render.StaticCall{APIVersion: "a/v1", Kind: "K", Name: "n", Action: "x"}, ""); err != nil || got.Name != "n" {
		t.Errorf("Named without a target = %+v %v, want the call as it is", got, err)
	}
	for target, want := range map[string]string{
		"shop":           "a target is <kind>/<name>",
		"service//shop":  "a target is <kind>/<name>",
		"service/shop/x": "a target is <kind>/<name>",
		"service/":       "a target is <kind>/<name>",
		"nope/shop":      `no kind from a Package is named "nope"`,
	} {
		if _, err := render.Named(cat, run, target); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Named(%q) = %v, want an error saying %q", target, err, want)
		}
	}
	if _, err := render.Named(cat, render.StaticCall{Kind: "Service", Action: "restart"}, "service/shop"); err == nil || !strings.Contains(err.Error(), "also by kind and name") {
		t.Errorf("Named of a call with a target and a kind = %v, want it refused", err)
	}
}
