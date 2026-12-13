package run_test

import (
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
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
