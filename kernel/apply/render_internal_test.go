package apply

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/store"
)

var errUnreadable = errors.New("the disk is gone")

// unreadable are objects of a store that cannot be read.
type unreadable struct{ render.Objects }

func (unreadable) Get(context.Context, *catalog.Kind, string) (render.Target, bool, error) {
	return render.Target{}, false, errUnreadable
}

func TestAStoreThatCannotBeReadIsNoFaultOfTheObject(t *testing.T) {
	t.Parallel()
	ws := kerneltest.Install(t, map[string]string{
		"up1x.yaml":                   "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/crew]\n",
		"pkgs/crew/up1x-package.yaml": "package: { name: crew, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n",
		"pkgs/crew/defs/person.yaml": "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: people.crew.example.com }\nspec:\n" +
			"  group: crew.example.com\n  names: { kind: Person, plural: people, singular: person }\n  owner: { data: true }\n" +
			"  versions:\n    - name: v1\n      served: true\n      storage: true\n" +
			"      schema:\n        spec: { type: object, properties: { boss: { type: string, x-up1x-ref: { kind: crew.example.com/Person } } } }\n",
	})
	person := kerneltest.Object(t, ws.Catalog, "Person", "upik", `{"boss": "person/budi"}`)
	err := kerneltest.Store(t, store.Options{}).Tx(t.Context(), func(tx *store.Tx) error {
		r, err := NewRenderer(t.Context(), tx, ws.Catalog, render.Project{Name: "shop"})
		if err != nil {
			return err
		}
		r.read.Objects = unreadable{r.read.Objects}
		rec := store.Record{Object: person}
		if err := r.fail(t.Context(), &rec, r.write(t.Context(), &rec, time.Now()), time.Now()); !errors.Is(err, errUnreadable) || render.Reason(err) != "" {
			t.Errorf("writing again = %v, want the error of the store", err)
		}
		if _, err := r.Render(t.Context(), rec); !errors.Is(err, errUnreadable) {
			t.Errorf("Render = %v, want the error of the store", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
