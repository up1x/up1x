package store_test

import (
	"maps"
	"testing"

	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/store"
)

func TestAPathOfAWebhookBelongsToOneObjectUntilThatIsGone(t *testing.T) {
	t.Parallel()
	s := newStore(t, newClock())
	ctx := t.Context()
	recs := map[string]store.Record{}
	uid := func(name string) string { return recs[name].Object.Metadata.UID }
	claim := func(path, name string) (mine bool) {
		t.Helper()
		if err := s.Tx(ctx, func(tx *store.Tx) (err error) {
			mine, err = tx.ClaimWebhook(ctx, path, uid(name))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return mine
	}
	want := func(want map[string]string) {
		t.Helper()
		got, err := s.Webhooks(ctx)
		if err != nil || !maps.Equal(got, want) {
			t.Errorf("webhooks = %v (%v), want %v", got, err, want)
		}
		for _, path := range []string{"x", "y"} {
			if has, err := s.HasWebhook(ctx, path); err != nil || has != (want[path] != "") {
				t.Errorf("HasWebhook(%s) = %v (%v)", path, has, err)
			}
		}
	}
	if err := s.Tx(ctx, func(tx *store.Tx) error {
		for _, name := range []string{"a", "b"} {
			rec, err := tx.Create(ctx, store.Record{Object: object.Object{APIVersion: "events.up1x.dev/v1alpha1", Kind: "Source", Metadata: object.Meta{Name: name}}}, nil)
			if err != nil {
				return err
			}
			recs[name] = rec
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !claim("x", "a") || claim("x", "b") || !claim("x", "a") {
		t.Error("want x to be of a, whoever asks after it")
	}
	want(map[string]string{"x": uid("a")})
	if !claim("y", "a") || !claim("x", "b") || claim("y", "b") {
		t.Error("want x free once a has y, and y not")
	}
	// Who asks for the path of another gives up its own.
	want(map[string]string{"y": uid("a")})
	if err := s.Tx(ctx, func(tx *store.Tx) error {
		a := recs["a"]
		return tx.Delete(ctx, a.Object.Key(), a.Object.Metadata.ResourceVersion)
	}); err != nil {
		t.Fatal(err)
	}
	want(map[string]string{})
	if !claim("y", "b") {
		t.Error("want y free once a is gone")
	}
	if err := s.Tx(ctx, func(tx *store.Tx) error { return tx.ReleaseWebhook(ctx, uid("b")) }); err != nil {
		t.Fatal(err)
	}
	want(map[string]string{})
}
