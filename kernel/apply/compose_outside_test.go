package apply_test

import (
	"maps"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// nestFiles are siteFiles with a Composition Nest of a Site, site.
func nestFiles() map[string]string {
	files := siteFiles("")
	files["pkgs/svc/defs/nest.yaml"] = composedKind("Nest", "nests",
		"dbTest: { type: object, additionalProperties: true }, webTest: { type: object, additionalProperties: true }",
		"    - { id: site, template: { apiVersion: svc.example.com/v1, kind: Site, spec: { dbTest: \"${self.spec.dbTest}\", webTest: \"${self.spec.webTest}\" } } }\n")
	return files
}

// hostOf makes the Db of a Site give host as it converges, and its App do what
// web says.
func hostOf(host, web string) string {
	return `{"dbTest": {"do": "status", "status": {"outputs": {"host": "` + host + `"}}}, "webTest": ` + web + `}`
}

func TestAnObjectOutsideACompositionGetsTheNewOutputsOfAChild(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ kind, db string }{
		"of a Composition":                  {kind: "Site", db: "shop-db"},
		"of a Composition in a Composition": {kind: "Nest", db: "shop-site-db"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newLifecycleEnvWith(t, nestFiles())
			parent := func(host, web string) object.Object { return e.object(tc.kind, "shop", hostOf(host, web)) }
			reader := e.object("App", "outside", `{"host": "${refs['db/`+tc.db+`'].status.outputs.host}"}`)
			// wants waits for n converges of the reader in all, the last with host.
			wants := func(what, host string, n int) {
				t.Helper()
				e.awaitIdle()
				runs := e.runs(reader, run.LifecycleConverge)
				if len(runs) != n {
					t.Fatalf("%s: %d converges of the reader, want %d", what, len(runs), n)
				}
				for _, c := range runs {
					if c := e.settled(c.Record.Object.Metadata.Name); c.Status.Phase != kinds.PhaseSucceeded {
						t.Errorf("%s: converge of the reader = %s %+v, want Succeeded", what, c.Status.Phase, c.Status.Error)
					}
				}
				rec, _ := e.lookup(reader)
				if rec.Effective["host"] != host || converged(rec) != rec.Object.Metadata.Generation {
					t.Errorf("%s: host = %v, generation %d of which %d converged; want %s converged", what, rec.Effective["host"], rec.Object.Metadata.Generation, converged(rec), host)
				}
			}
			e.settled(e.apply(parent("one", "{}"), reader).Runs[0])
			wants("the first converge", "one", 1)
			e.converge(parent("two", "{}"))
			wants("another host", "two", 2)
			e.converge(parent("two", `{"do": "succeed"}`))
			wants("the same host", "two", 2)
			// The second child fails once the first gave its host.
			c := e.settled(e.apply(parent("three", `{"do": "fail"}`)).Runs[0])
			if c.Status.Phase != kinds.PhaseFailed {
				t.Fatalf("converge = %s, want Failed at the App", c.Status.Phase)
			}
			wants("a converge that failed later", "three", 3)
		})
	}
}

func TestAnObjectOutsideGetsTheOutputsThatAnActionOfTheCompositionChanged(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, siteFiles(""))
	reader := e.object("App", "outside", `{"host": "${refs['db/shop-db'].status.outputs.host}"}`)
	e.converge(e.site(hostOf("one", "{}"), nil))
	e.converge(reader)
	site := e.site(hostOf("two", "{}"), nil)
	if _, err := e.try(apply.Request{Objects: []object.Object{site}, SaveOnly: true}); err != nil {
		t.Fatal(err)
	}
	// The action calls the converge of the Db, and then that of the App.
	if c := e.settled(e.request(site, "deploy")); c.Status.Phase != kinds.PhaseSucceeded {
		t.Fatalf("deploy = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
	}
	e.awaitIdle()
	if rec, _ := e.lookup(reader); rec.Effective["host"] != "two" || converged(rec) != rec.Object.Metadata.Generation {
		t.Errorf("host of the reader = %v, generation %d of which %d converged; want the one that deploy gave, converged", rec.Effective["host"], rec.Object.Metadata.Generation, converged(rec))
	}
	if n := len(e.runs(reader, run.LifecycleConverge)); n != 2 {
		t.Errorf("%d converges of the reader, want 2", n)
	}
	if n := len(e.runs(site, run.LifecycleConverge)); n != 1 {
		t.Errorf("%d converges of the Site, want none after its first", n)
	}
}

// awaitIdle waits until every Run has ended and its outcome is written, with the
// Runs that this makes.
func (e *lcEnv) awaitIdle() {
	e.t.Helper()
	e.eventually("every Run to settle", func() bool {
		page, err := e.store.List(e.t.Context(), store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Run})
		if err != nil {
			e.t.Fatal(err)
		}
		return !slices.ContainsFunc(page.Items, func(rec store.Record) bool {
			c, err := run.Decode(rec)
			return err != nil || !c.Status.Phase.Final() || c.Unsettled()
		})
	})
}

// A converge that is cancelled while a child runs has ended, and its outcome is
// written, before that child gives its outputs.
func TestAnObjectOutsideGetsTheOutputsOfAChildThatEndedAfterItsParent(t *testing.T) {
	t.Parallel()
	var armed atomic.Bool
	halted := make(chan struct{})
	e, stop := newStoppableEnv(t, siteFiles(""), func(c run.Created, halt func()) {
		if armed.Load() && c.Spec.Target.Name == "shop-db" {
			armed.Store(false)
			halt()
			close(halted)
		}
	})
	reader := e.object("App", "outside", `{"host": "${refs['db/shop-db'].status.outputs.host}"}`)
	e.converge(e.site(hostOf("one", "{}"), nil))
	e.converge(reader)
	armed.Store(true)
	site := e.site(hostOf("two", "{}"), nil)
	parent := e.apply(site).Runs[0]
	<-halted
	stop()
	ctx := t.Context()
	if err := e.store.Tx(ctx, func(tx *store.Tx) error {
		c, err := run.Get(ctx, tx, parent)
		if err != nil {
			return err
		}
		if err := c.Advance(run.Cancel, "", "cancelled", time.Now()); err != nil {
			return err
		}
		if err := c.Save(ctx, tx); err != nil {
			return err
		}
		rec := c.Record
		rec.Object.Metadata.Labels = maps.Clone(rec.Object.Metadata.Labels)
		delete(rec.Object.Metadata.Labels, run.LabelSettle)
		_, err = tx.Update(ctx, rec, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	e.restart()
	e.awaitIdle()
	if rec, _ := e.lookup(reader); rec.Effective["host"] != "two" || converged(rec) != rec.Object.Metadata.Generation {
		t.Errorf("host of the reader = %v, generation %d of which %d converged; want two, converged", rec.Effective["host"], rec.Object.Metadata.Generation, converged(rec))
	}
	if n := len(e.runs(reader, run.LifecycleConverge)); n != 2 {
		t.Errorf("%d converges of the reader, want 2", n)
	}
	// Whoever cancelled the converge of the Site gets no other until an apply.
	if n := len(e.runs(site, run.LifecycleConverge)); n != 2 {
		t.Errorf("%d converges of the Site, want none after the one that was cancelled", n)
	}
	if again := e.apply(site); len(again.Runs) != 1 {
		t.Errorf("the next apply made Runs %v, want the converge of the Site", again.Runs)
	}
	e.awaitIdle()
}
