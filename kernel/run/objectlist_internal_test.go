package run

import (
	"testing"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/store"
)

func TestObjectListGivesPagesThatContinue(t *testing.T) {
	t.Parallel()
	ws := kerneltest.Install(t, map[string]string{
		"up1x.yaml":                       "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/machines]\n",
		"pkgs/machines/up1x-package.yaml": "package: { name: machines, version: 1.0.0 }\nplugin: { type: exec, entry: bin/plugin, protocol: \"1\", roles: { kinds: [Machine] } }\ndefinitions: [\"defs/*.yaml\"]\n",
		"pkgs/machines/bin/plugin":        "#!/bin/sh\n",
		"pkgs/machines/defs/machine.yaml": "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: machines.machines.example.com }\nspec:\n" +
			"  group: machines.example.com\n  names: { kind: Machine, plural: machines, singular: machine }\n  owner: { plugin: machines }\n" +
			"  versions:\n    - name: v1\n      served: true\n      storage: true\n      schema:\n        spec: { type: object }\n",
	})
	st := kerneltest.Store(t, store.Options{})
	for _, name := range []string{"a", "b"} {
		obj := kerneltest.Object(t, ws.Catalog, "machines.example.com/Machine", name, "")
		if err := st.Tx(t.Context(), func(tx *store.Tx) error {
			_, err := tx.Create(t.Context(), store.Record{Object: obj}, &store.Author{Principal: "user:budi", FieldManager: render.FieldManagerRootFiles})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	iv := NewInvoker(InvokerOptions{Store: st, Catalog: ws.Catalog})
	k, err := ws.Catalog.Kind("machines.example.com/Machine")
	if err != nil {
		t.Fatal(err)
	}
	got, err := iv.listPage(t.Context(), k, 1, "")
	if err != nil {
		t.Fatal(err)
	}
	first := got.(plugin.ObjectListResult)
	if len(first.Items) != 1 || first.Items[0].Metadata.Name != "a" || first.Continue == "" || first.ResourceVersion == "" {
		t.Fatalf("first page = %+v, want a, a continue token and a resourceVersion", first)
	}
	got, err = iv.listPage(t.Context(), k, 1, first.Continue)
	if err != nil {
		t.Fatal(err)
	}
	if second := got.(plugin.ObjectListResult); len(second.Items) != 1 || second.Items[0].Metadata.Name != "b" {
		t.Fatalf("second page = %+v, want b", second)
	}
	if _, err := iv.listPage(t.Context(), k, 1, "not-a-token"); err == nil {
		t.Error("a continue token the kernel did not give was taken")
	}
}
