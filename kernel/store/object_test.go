package store_test

import (
	"database/sql"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/store"
)

func TestCreateAssignsKernelFields(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	in := service("web", map[string]any{"image": "nginx"})
	in.Object.Metadata.UID = "chosen-by-caller"
	in.Object.Metadata.Generation = 7
	in.Object.Metadata.ResourceVersion = "99"
	got := create(t, s, in, alice)
	meta := got.Object.Metadata
	if meta.UID == "chosen-by-caller" || meta.Generation != 1 || meta.ResourceVersion != "1" || got.Revision != 1 {
		t.Errorf("Create = uid %q, generation %d, resourceVersion %s, revision %d; want a new uid, 1, 1, 1",
			meta.UID, meta.Generation, meta.ResourceVersion, got.Revision)
	}
}

func TestCreateTakenKeyFails(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	create(t, s, service("web", nil), alice)
	err := s.Tx(t.Context(), func(tx *store.Tx) error {
		// The default namespace written out is the same key.
		rec := service("web", nil)
		rec.Object.Metadata.Namespace = "default"
		_, err := tx.Create(t.Context(), rec, alice)
		return err
	})
	if !errors.Is(err, store.ErrExists) {
		t.Errorf("Create of a taken key = %v, want ErrExists", err)
	}
}

func TestCreateRejectsInvalidKeyAndAuthor(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	tests := map[string]struct {
		rec store.Record
		by  *store.Author
	}{
		"no name":      {rec: service("", nil), by: alice},
		"bad name":     {rec: service("Web_1", nil), by: alice},
		"bad kind":     {rec: store.Record{Object: object.Object{APIVersion: "runtime.up1x.dev/v1", Kind: "service", Metadata: object.Meta{Name: "web"}}}},
		"bad version":  {rec: store.Record{Object: object.Object{APIVersion: "runtime.up1x.dev", Kind: "Service", Metadata: object.Meta{Name: "web"}}}},
		"namespace":    {rec: store.Record{Object: object.Object{APIVersion: "runtime.up1x.dev/v1", Kind: "Service", Metadata: object.Meta{Name: "web", Namespace: "prod"}}}},
		"half author":  {rec: service("web", nil), by: &store.Author{Principal: "user:alice"}},
		"empty author": {rec: service("web", nil), by: &store.Author{}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			err := s.Tx(t.Context(), func(tx *store.Tx) error {
				_, err := tx.Create(t.Context(), tt.rec, tt.by)
				return err
			})
			if !errors.Is(err, store.ErrInvalid) {
				t.Errorf("Create = %v, want ErrInvalid", err)
			}
		})
	}
}

func TestUpdateWithStaleResourceVersionConflicts(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	first := create(t, s, service("web", map[string]any{"image": "nginx:1"}), alice)

	second := first
	second.Object.Spec = map[string]any{"image": "nginx:2"}
	if _, err := update(t.Context(), s, second, alice); err != nil {
		t.Fatal(err)
	}

	// A writer that read the first version cannot overwrite the second.
	stale := first
	stale.Object.Spec = map[string]any{"image": "nginx:3"}
	if _, err := update(t.Context(), s, stale, alice); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("Update with a stale resource version = %v, want ErrConflict", err)
	}
	got, err := s.Get(t.Context(), key("web"))
	if err != nil {
		t.Fatal(err)
	}
	if got.Object.Spec["image"] != "nginx:2" || got.Object.Metadata.ResourceVersion != "2" {
		t.Errorf("after the conflict the object is %v at %s, want nginx:2 at 2",
			got.Object.Spec["image"], got.Object.Metadata.ResourceVersion)
	}

	missing := second
	missing.Object.Metadata.ResourceVersion = ""
	if _, err := update(t.Context(), s, missing, alice); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("Update without a resource version = %v, want ErrInvalid", err)
	}
}

func TestUpdateOfMissingObjectIsNotFound(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	rec := service("web", nil)
	rec.Object.Metadata.ResourceVersion = "1"
	if _, err := update(t.Context(), s, rec, alice); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Update = %v, want ErrNotFound", err)
	}
}

func TestResourceVersionRisesAcrossKinds(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	web := create(t, s, service("web", nil), alice)
	host := create(t, s, store.Record{Object: object.Object{
		APIVersion: "exec.up1x.dev/v1", Kind: "Host", Metadata: object.Meta{Name: "local"},
	}}, alice)
	web.Object.Status = map[string]any{"ready": true}
	web, err := update(t.Context(), s, web, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := []string{"1", host.Object.Metadata.ResourceVersion, web.Object.Metadata.ResourceVersion}
	if diff := cmp.Diff([]string{"1", "2", "3"}, got); diff != "" {
		t.Errorf("resource versions (-want +got):\n%s", diff)
	}
}

func TestGenerationCountsEffectiveSpecChanges(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	rec := service("web", map[string]any{"replicas": json.Number("1")})
	rec.Effective = map[string]any{"replicas": json.Number("1"), "port": json.Number("80")}
	rec = create(t, s, rec, alice)

	step := func(name string, change func(*store.Record), by *store.Author, generation int64) {
		t.Helper()
		change(&rec)
		var err error
		rec, err = update(t.Context(), s, rec, by)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if rec.Object.Metadata.Generation != generation {
			t.Errorf("%s: generation = %d, want %d", name, rec.Object.Metadata.Generation, generation)
		}
	}
	step("status", func(r *store.Record) { r.Object.Status = map[string]any{"observedGeneration": json.Number("1")} }, nil, 1)
	step("labels", func(r *store.Record) { r.Object.Metadata.Labels = map[string]string{"tier": "web"} }, nil, 1)
	step("same value, other text", func(r *store.Record) {
		r.Effective = map[string]any{"replicas": json.Number("1.0"), "port": json.Number("80")}
	}, nil, 1)
	step("effective spec", func(r *store.Record) {
		r.Effective = map[string]any{"replicas": json.Number("2"), "port": json.Number("80")}
	}, nil, 2)
	// A declared change that the effective spec does not show, as when an
	// Overlay sets the field, keeps the generation.
	step("declared spec only", func(r *store.Record) { r.Object.Spec = map[string]any{"replicas": json.Number("3")} }, alice, 2)
	// The generation follows the caller's record no further than the store.
	step("generation from caller ignored", func(r *store.Record) {
		r.Object.Metadata.Generation = 40
		r.Object.Status = map[string]any{"ready": true}
	}, nil, 2)
	step("rendered only", func(r *store.Record) { r.Rendered = map[string]any{"digest": "sha256:1"} }, nil, 2)
	// The effective spec of a Composition includes those of its children.
	step("composed", func(r *store.Record) { r.Composed = map[string]string{"db": "sha256:a"} }, nil, 3)
	step("composed child changes", func(r *store.Record) { r.Composed = map[string]string{"db": "sha256:b"} }, nil, 4)
	step("composed unchanged", func(r *store.Record) { r.Composed = map[string]string{"db": "sha256:b"} }, nil, 4)
}

func TestDependentsFindsWhatDependsOnAnObject(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	key := func(name string) object.Key {
		rec := service(name, nil)
		return rec.Object.Key()
	}
	db, other := key("db"), key("other")
	web := service("web", nil)
	web.DependsOn = []object.Key{db}
	create(t, s, web, alice)
	api := service("api", nil)
	api.DependsOn = []object.Key{other, db}
	create(t, s, api, alice)
	create(t, s, service("lone", nil), alice)

	names := func(key object.Key) []string {
		t.Helper()
		var out []string
		err := s.Tx(t.Context(), func(tx *store.Tx) error {
			recs, err := tx.Dependents(t.Context(), key)
			for _, r := range recs {
				out = append(out, r.Object.Metadata.Name)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if diff := cmp.Diff([]string{"api", "web"}, names(db)); diff != "" {
		t.Errorf("Dependents(db) (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([]string{"api"}, names(other)); diff != "" {
		t.Errorf("Dependents(other) (-want +got):\n%s", diff)
	}
	noNamespace := db
	noNamespace.Namespace = ""
	if diff := cmp.Diff([]string{"api", "web"}, names(noNamespace)); diff != "" {
		t.Errorf("Dependents without a namespace (-want +got):\n%s", diff)
	}
	if got := names(key("lone")); len(got) != 0 {
		t.Errorf("Dependents(lone) = %v, want none", got)
	}
}

func TestUpdateThatChangesNothingWritesNothing(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	rec := create(t, s, service("web", map[string]any{"image": "nginx"}), alice)
	if rec.Object.Metadata.Namespace != object.DefaultNamespace {
		t.Errorf("Namespace = %q, want the default namespace written out", rec.Object.Metadata.Namespace)
	}
	same := rec
	same.Object.Spec = map[string]any{"image": "nginx"}
	// An empty namespace is the default one, so it changes nothing either.
	same.Object.Metadata.Namespace = ""
	got, err := update(t.Context(), s, same, alice)
	if err != nil {
		t.Fatal(err)
	}
	if got.Object.Metadata.ResourceVersion != rec.Object.Metadata.ResourceVersion {
		t.Errorf("resource version = %s, want %s unchanged", got.Object.Metadata.ResourceVersion, rec.Object.Metadata.ResourceVersion)
	}
	revs, err := s.Revisions(t.Context(), key("web"))
	if err != nil {
		t.Fatal(err)
	}
	if len(revs) != 1 {
		t.Errorf("%d revisions, want 1", len(revs))
	}
}

func TestRevisionsRecordAuthorOfEachSpecChange(t *testing.T) {
	t.Parallel()
	c := newClock()
	s := newStore(t, c)
	rec := create(t, s, service("web", map[string]any{"image": "nginx:1"}), alice)

	c.Advance(time.Minute)
	bob := &store.Author{Principal: "agent:helper", FieldManager: "mcp"}
	rec.Object.Spec = map[string]any{"image": "nginx:2"}
	rec, err := update(t.Context(), s, rec, bob)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Revision != 2 {
		t.Errorf("Revision = %d, want 2", rec.Revision)
	}

	// A status write is no revision and needs no author.
	rec.Object.Status = map[string]any{"ready": true}
	if rec, err = update(t.Context(), s, rec, nil); err != nil {
		t.Fatal(err)
	}
	// A spec change without an author is refused.
	rec.Object.Spec = map[string]any{"image": "nginx:3"}
	if _, err := update(t.Context(), s, rec, nil); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("spec change without an author = %v, want ErrInvalid", err)
	}

	revs, err := s.Revisions(t.Context(), key("web"))
	if err != nil {
		t.Fatal(err)
	}
	start := newClock().Now()
	want := []store.Revision{
		{Number: 1, Spec: map[string]any{"image": "nginx:1"}, Author: *alice, At: start},
		{Number: 2, Spec: map[string]any{"image": "nginx:2"}, Author: *bob, At: start.Add(time.Minute)},
	}
	if diff := cmp.Diff(want, revs); diff != "" {
		t.Errorf("Revisions (-want +got):\n%s", diff)
	}
}

func TestObjectWithoutAuthorHasNoRevisions(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	rec := create(t, s, store.Record{Object: object.Object{
		APIVersion: "up1x.dev/v1", Kind: "Run", Metadata: object.Meta{Name: "019b1d2e-0000-7000-8000-000000000001"},
		Spec: map[string]any{"action": "deploy"},
	}}, nil)
	if rec.Revision != 0 {
		t.Errorf("Revision = %d, want 0", rec.Revision)
	}
	revs, err := s.Revisions(t.Context(), rec.Object.Key())
	if err != nil {
		t.Fatal(err)
	}
	if len(revs) != 0 {
		t.Errorf("Revisions = %v, want none", revs)
	}
}

func TestNumbersKeepTheirText(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	spec := map[string]any{
		"max":   json.Number("9007199254740991"),
		"ratio": json.Number("0.10"),
		"list":  []any{json.Number("1e3"), json.Number("-0")},
	}
	rec := service("web", spec)
	rec.Effective = spec
	rec.Object.Status = map[string]any{"outputs": map[string]any{"port": json.Number("8080.0")}}
	create(t, s, rec, alice)

	got, err := s.Get(t.Context(), key("web"))
	if err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]any{"spec": got.Object.Spec, "effective": got.Effective, "status": got.Object.Status} {
		text, err := jsonv2.Marshal(v, jsonv2.Deterministic(true))
		if err != nil {
			t.Fatal(err)
		}
		want := `{"list":[1e3,-0],"max":9007199254740991,"ratio":0.10}`
		if name == "status" {
			want = `{"outputs":{"port":8080.0}}`
		}
		if string(text) != want {
			t.Errorf("%s = %s, want %s", name, text, want)
		}
	}
	revs, err := s.Revisions(t.Context(), key("web"))
	if err != nil {
		t.Fatal(err)
	}
	if revs[0].Spec["ratio"] != json.Number("0.10") {
		t.Errorf("revision ratio = %#v, want json.Number(\"0.10\")", revs[0].Spec["ratio"])
	}
}

func TestDelete(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	rec := create(t, s, service("web", map[string]any{"image": "nginx"}), alice)
	del := func(rv string) error {
		return s.Tx(t.Context(), func(tx *store.Tx) error {
			return tx.Delete(t.Context(), key("web"), rv)
		})
	}
	if err := del("7"); !errors.Is(err, store.ErrConflict) {
		t.Errorf("Delete at a stale resource version = %v, want ErrConflict", err)
	}
	if err := del(""); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("Delete without a resource version = %v, want ErrInvalid", err)
	}
	if err := del(rec.Object.Metadata.ResourceVersion); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(t.Context(), key("web")); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Get after Delete = %v, want ErrNotFound", err)
	}
	if err := del(rec.Object.Metadata.ResourceVersion); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("second Delete = %v, want ErrNotFound", err)
	}
	// The same name makes a new object with a new UID and revisions of its
	// own.
	again := create(t, s, service("web", map[string]any{"image": "httpd"}), alice)
	if again.Object.Metadata.UID == rec.Object.Metadata.UID {
		t.Error("an object created again kept the old UID")
	}
	revs, err := s.Revisions(t.Context(), key("web"))
	if err != nil {
		t.Fatal(err)
	}
	if len(revs) != 1 || revs[0].Spec["image"] != "httpd" {
		t.Errorf("Revisions = %v, want only the new object's", revs)
	}
}

func TestANewObjectWasNeverInvoked(t *testing.T) {
	t.Parallel()
	rec := service("web", nil)
	rec.Invoked = true
	if got := create(t, newStore(t, nil), rec, alice); got.Invoked {
		t.Error("a new object counts as invoked, as the record it was made from")
	}
}

func TestDeletingAnObjectDeletesWhatGoesWithIt(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	owner := create(t, s, service("web", nil), alice)
	with := service("web-token", nil)
	other := service("db", nil)
	err := s.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Create(t.Context(), store.Record{Object: with.Object, DeleteWith: owner.Object.Metadata.UID}, alice); err != nil {
			return err
		}
		_, err := tx.Create(t.Context(), other, alice)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	changes := s.Watch(t.Context(), owner.Object.Metadata.ResourceVersion)
	if err := s.Tx(t.Context(), func(tx *store.Tx) error {
		return tx.Delete(t.Context(), key("web"), owner.Object.Metadata.ResourceVersion)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(t.Context(), key("web-token")); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Get of the object that goes with the deleted one = %v, want ErrNotFound", err)
	}
	if _, err := s.Get(t.Context(), key("db")); err != nil {
		t.Errorf("an object that goes with nothing was deleted: %v", err)
	}
	var deleted []string
	for ch, err := range changes {
		if err != nil {
			t.Fatal(err)
		}
		if ch.Type == store.Deleted {
			deleted = append(deleted, ch.Key.Name)
		}
		if len(deleted) == 2 {
			break
		}
	}
	if !slices.Equal(deleted, []string{"web", "web-token"}) {
		t.Errorf("deletions watched = %v, want web and then web-token", deleted)
	}
}

func TestTxRollsBackOnError(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	boom := errors.New("boom")
	err := s.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Create(t.Context(), service("web", nil), alice); err != nil {
			return err
		}
		// The transaction sees its own write.
		if _, err := tx.Get(t.Context(), key("web")); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("Tx = %v, want boom", err)
	}
	if _, err := s.Get(t.Context(), key("web")); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Get after rollback = %v, want ErrNotFound", err)
	}
	// The resource version taken by the rolled back write is free again.
	if rec := create(t, s, service("db", nil), alice); rec.Object.Metadata.ResourceVersion != "1" {
		t.Errorf("resource version = %s, want 1", rec.Object.Metadata.ResourceVersion)
	}
}

func TestListFiltersAndPages(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	for i := range 5 {
		rec := service(fmt.Sprintf("svc-%d", i), nil)
		rec.Object.Metadata.Labels = map[string]string{"up1x.dev/parent": "shop", "tier": []string{"web", "db"}[i%2]}
		create(t, s, rec, alice)
	}
	create(t, s, store.Record{Object: object.Object{
		APIVersion: "exec.up1x.dev/v1", Kind: "Host", Metadata: object.Meta{Name: "local", Labels: map[string]string{"tier": "web"}},
	}}, alice)

	names := func(p store.Page) []string {
		var out []string
		for _, r := range p.Items {
			out = append(out, r.Object.Metadata.Name)
		}
		return out
	}

	all, err := s.List(t.Context(), store.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]string{"local", "svc-0", "svc-1", "svc-2", "svc-3", "svc-4"}, names(all)); diff != "" {
		t.Errorf("all objects (-want +got):\n%s", diff)
	}
	if all.ResourceVersion != "6" || all.Continue != "" {
		t.Errorf("ResourceVersion %q, Continue %q; want 6 and none", all.ResourceVersion, all.Continue)
	}

	web, err := s.List(t.Context(), store.ListOptions{
		APIVersion: "runtime.up1x.dev/v1", Kind: "Service",
		Labels: map[string]string{"tier": "web", "up1x.dev/parent": "shop"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]string{"svc-0", "svc-2", "svc-4"}, names(web)); diff != "" {
		t.Errorf("web services (-want +got):\n%s", diff)
	}

	var paged []string
	opts := store.ListOptions{APIVersion: "runtime.up1x.dev/v1", Kind: "Service", Limit: 2}
	for pages := 0; ; pages++ {
		if pages > 3 {
			t.Fatal("paging does not end")
		}
		p, err := s.List(t.Context(), opts)
		if err != nil {
			t.Fatal(err)
		}
		paged = append(paged, names(p)...)
		if p.Continue == "" {
			break
		}
		opts.Continue = p.Continue
	}
	if diff := cmp.Diff([]string{"svc-0", "svc-1", "svc-2", "svc-3", "svc-4"}, paged); diff != "" {
		t.Errorf("paged services (-want +got):\n%s", diff)
	}

	// The last ones first, without the services of a tier, while new ones are made.
	paged = nil
	opts = store.ListOptions{APIVersion: "runtime.up1x.dev/v1", Kind: "Service", Limit: 1, Reverse: true}
	for i := range 10 {
		p, err := s.List(t.Context(), opts)
		if err != nil {
			t.Fatal(err)
		}
		paged = append(paged, names(p)...)
		if opts.Continue = p.Continue; opts.Continue == "" {
			break
		}
		create(t, s, service(fmt.Sprintf("svc-%d", 5+i), nil), alice)
	}
	if diff := cmp.Diff([]string{"svc-4", "svc-3", "svc-2", "svc-1", "svc-0"}, paged); diff != "" {
		t.Errorf("services from the last one (-want +got):\n%s", diff)
	}
	opts = store.ListOptions{APIVersion: "runtime.up1x.dev/v1", Kind: "Service", Reverse: true, Without: []string{"none", "tier"}}
	without, err := s.List(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if got := names(without); slices.Contains(got, "svc-0") || !slices.Contains(got, "svc-5") {
		t.Errorf("services without a tier = %q, want those without one alone", got)
	}

	for name, opts := range map[string]store.ListOptions{
		"kind without apiVersion": {Kind: "Service"},
		"negative limit":          {Limit: -1},
		"foreign token":           {Continue: "not-a-token"},
	} {
		if _, err := s.List(t.Context(), opts); !errors.Is(err, store.ErrInvalid) {
			t.Errorf("%s: List = %v, want ErrInvalid", name, err)
		}
	}
}

func TestTheRunsBelowAnotherAreListedAlsoFromAStoreWithoutTheIndexOnThem(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "store.db")
	s := open(t, path, store.Options{})
	const parent, target = "up1x.dev/child-of", "up1x.dev/target"
	for name, labels := range map[string]map[string]string{
		"c": {parent: "p", target: "1"}, "a": {parent: "p", target: "2"}, "b": {parent: "q", target: "1"}, "d": {target: "1"}, "e": nil,
	} {
		rec := service(name, nil)
		rec.Object.Metadata.Labels = labels
		create(t, s, rec, alice)
	}
	check := func() {
		t.Helper()
		for want, labels := range map[string]map[string]string{
			"a c": {parent: "p"}, "b c d": {target: "1"}, "c": {parent: "p", target: "1"}, "": {parent: "e"},
		} {
			p, err := s.List(t.Context(), store.ListOptions{APIVersion: "runtime.up1x.dev/v1", Kind: "Service", Labels: labels})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, r := range p.Items {
				got = append(got, r.Object.Metadata.Name)
			}
			if strings.Join(got, " ") != want {
				t.Errorf("objects with %v = %q, want %q", labels, got, want)
			}
		}
	}
	check()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(t.Context(), "DROP INDEX objects_child_of; DROP INDEX objects_target"); err != nil {
		t.Fatal(err)
	}
	check()
}

func TestListEachSeesEveryKindAtOneMoment(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	kinds := []string{"Service", "Volume"}
	of := func(kind string, n int) store.Record {
		return store.Record{Object: object.Object{APIVersion: "runtime.up1x.dev/v1", Kind: kind, Metadata: object.Meta{Name: "web"}, Spec: map[string]any{"n": json.Number(fmt.Sprint(n))}}}
	}
	for _, kind := range kinds {
		create(t, s, of(kind, 0), alice)
	}
	done := make(chan error, 1)
	go func() {
		// Both change in one transaction, again and again.
		var err error
		for n := 1; n <= 200 && err == nil; n++ {
			err = s.Tx(t.Context(), func(tx *store.Tx) error {
				for _, kind := range kinds {
					want := of(kind, n)
					rec, err := tx.Get(t.Context(), want.Object.Key())
					if err != nil {
						return err
					}
					rec.Object.Spec = want.Object.Spec
					if _, err := tx.Update(t.Context(), rec, alice); err != nil {
						return err
					}
				}
				return nil
			})
		}
		done <- err
	}()
	for {
		pages, err := s.ListEach(t.Context(), store.ListOptions{APIVersion: "runtime.up1x.dev/v1", Kind: "Service"}, store.ListOptions{APIVersion: "runtime.up1x.dev/v1", Kind: "Volume"})
		if err != nil || len(pages) != 2 || len(pages[0].Items) != 1 || len(pages[1].Items) != 1 {
			t.Fatalf("ListEach = %+v, %v; want one object of each kind", pages, err)
		}
		if a, b := pages[0].Items[0].Object, pages[1].Items[0].Object; a.Kind != "Service" || b.Kind != "Volume" || fmt.Sprint(a.Spec["n"]) != fmt.Sprint(b.Spec["n"]) {
			t.Fatalf("ListEach = %s %v and %s %v, want both as one transaction left them", a.Kind, a.Spec, b.Kind, b.Spec)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			return
		default:
		}
	}
}
