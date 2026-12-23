package run_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// finishAt marks the Run c with phase, finished at at.
func finishAt(t *testing.T, e *env, c run.Created, phase kinds.Phase, at time.Time) {
	t.Helper()
	err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		rec, err := tx.Get(t.Context(), c.Record.Object.Key())
		if err != nil {
			return err
		}
		rec.Object.Status["phase"] = string(phase)
		rec.Object.Status["finishedAt"] = at.UTC().Format(time.RFC3339Nano)
		_, err = tx.Update(t.Context(), rec, nil)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func prune(t *testing.T, e *env, now time.Time) int {
	t.Helper()
	var n int
	err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		n, err = run.PruneRuns(t.Context(), tx, now)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestRetentionKeepsTheLastHundredReadRuns(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	web := kerneltest.Object(t, e.ws.Catalog, "web.example.com/Service", "web", `{"image": "nginx"}`)
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	old := now.Add(-30 * 24 * time.Hour)
	for i := range run.ShortKeep + 3 {
		c := e.mustCreate(t, e.request(t, web, "status"))
		finishAt(t, e, c, kinds.PhaseSucceeded, old.Add(time.Duration(i)*time.Minute))
	}
	recent := e.mustCreate(t, e.request(t, web, "status"))
	finishAt(t, e, recent, kinds.PhaseSucceeded, now.Add(-time.Hour))
	write := e.mustCreate(t, e.request(t, web, "deploy"))
	finishAt(t, e, write, kinds.PhaseSucceeded, old)
	failedRead := e.mustCreate(t, e.request(t, web, "status"))
	finishAt(t, e, failedRead, kinds.PhaseFailed, old)
	pending := e.mustCreate(t, e.request(t, web, "status"))
	// The same name made again is another target, counted on its own.
	again := web
	again.Metadata.UID = "uid-web-2"
	for range 2 {
		c := e.mustCreate(t, e.request(t, again, "status"))
		finishAt(t, e, c, kinds.PhaseSucceeded, old)
	}

	// 104 read Runs: the 100 newest stay, though most are older than 7
	// days. The write Run and the failed read Run are younger than 90 days.
	if n := prune(t, e, now); n != 4 {
		t.Errorf("pruned %d, want 4", n)
	}
	if n := prune(t, e, now.Add(61*24*time.Hour)); n != 2 {
		t.Errorf("pruned %d after 90 days, want the write Run and the failed read Run", n)
	}
	if _, err := e.store.Get(t.Context(), pending.Record.Object.Key()); err != nil {
		t.Errorf("a pending Run was pruned: %v", err)
	}
}

func TestTheRetentionOfARunIsNoChangeOfItsTarget(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	at := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	web := kerneltest.Object(t, e.ws.Catalog, "web.example.com/Service", "web", `{"image": "nginx"}`)
	var before store.Record
	if err := e.store.Tx(ctx, func(tx *store.Tx) (err error) {
		before, err = tx.Create(ctx, store.Record{Object: web, Effective: map[string]any{"cpu": json.Number("0.10")}}, &store.Author{Principal: "user:upik", FieldManager: "test"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	c := e.mustCreate(t, e.request(t, before.Object, "deploy"))
	if err := e.store.Tx(ctx, func(tx *store.Tx) error {
		rec, err := tx.Get(ctx, c.Record.Object.Key())
		if err != nil {
			return err
		}
		rec.Object.Status["startedAt"] = at.Format(time.RFC3339Nano)
		_, err = tx.Update(ctx, rec, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	finishAt(t, e, c, kinds.PhaseSucceeded, at)
	page, err := e.store.List(ctx, store.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}

	if err := e.store.Tx(ctx, func(tx *store.Tx) error {
		n, err := run.PruneRuns(ctx, tx, at.Add(run.LongRetention+time.Hour))
		if w := tx.Written(); n != 1 || !slices.Equal(w, []object.Key{c.Record.Object.Key()}) {
			t.Errorf("the retention deleted %d Runs and wrote %v, want the Run alone", n, w)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for ch, err := range e.store.Watch(ctx, page.ResourceVersion) {
		if err != nil {
			t.Fatal(err)
		}
		if ch.Type != store.Deleted || ch.Key != c.Record.Object.Key() {
			t.Errorf("first change after the retention = %+v, want the Run deleted", ch)
		}
		break
	}
	after, err := e.store.Get(ctx, web.Key())
	if err != nil {
		t.Fatal(err)
	}
	want := before
	want.Invoked = true
	if diff := cmp.Diff(want, after); diff != "" {
		t.Errorf("record of the target (-want +got):\n%s", diff)
	}

	// A writer that read the record before keeps the mark.
	stale := before
	stale.Object.Status = map[string]any{"note": "written"}
	if err := e.store.Tx(ctx, func(tx *store.Tx) error {
		rec, err := tx.Update(ctx, stale, nil)
		if err != nil {
			return err
		}
		invoked, err := run.Invoked(ctx, tx, rec)
		if !invoked {
			t.Error("the target no longer counts as invoked")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
