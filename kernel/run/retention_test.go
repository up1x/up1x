package run_test

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/ids"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/secret"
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

func TestARunHasEndedOnceThoseAboveItHaveToo(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	web := kerneltest.Object(t, e.ws.Catalog, "web.example.com/Service", "web", `{"image": "nginx"}`)
	at := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	parent := e.mustCreate(t, e.request(t, web, "deploy"))
	req := e.request(t, web, "status")
	req.ParentRun = parent.Record.Object.Metadata.Name
	step := e.mustCreate(t, req)
	ended := func() (ended bool) {
		t.Helper()
		if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
			c, err := run.Get(t.Context(), tx, step.Record.Object.Metadata.Name)
			if err == nil {
				ended, err = run.Ended(t.Context(), tx, c)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return ended
	}
	if ended() {
		t.Error("a step that waits has ended")
	}
	finishAt(t, e, step, kinds.PhaseSucceeded, at)
	if ended() {
		t.Error("a step has ended before its parent, which reads it again as it goes on")
	}
	finishAt(t, e, parent, kinds.PhaseSucceeded, at)
	if !ended() {
		t.Error("a step has not ended though its parent has")
	}
}

func TestTheStepsOfARunThatHasNotEndedAreKept(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	web := kerneltest.Object(t, e.ws.Catalog, "web.example.com/Service", "web", `{"image": "nginx"}`)
	at := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	under := func(parent run.Created, action string) run.Created {
		req := e.request(t, web, action)
		req.ParentRun = parent.Record.Object.Metadata.Name
		return e.mustCreate(t, req)
	}
	top := e.mustCreate(t, e.request(t, web, "deploy"))
	step := under(top, "deploy")
	finishAt(t, e, step, kinds.PhaseSucceeded, at)
	finishAt(t, e, under(step, "deploy"), kinds.PhaseSucceeded, at)
	for range run.ShortKeep + 1 {
		finishAt(t, e, under(top, "status"), kinds.PhaseSucceeded, at)
	}
	later := at.Add(2 * run.LongRetention)
	if n := prune(t, e, later); n != 0 {
		t.Errorf("pruned %d Runs below one that goes on, want none", n)
	}
	finishAt(t, e, top, kinds.PhaseSucceeded, later)
	if n := prune(t, e, later); n != 3 {
		t.Errorf("pruned %d Runs once it ended, want the two that wrote and one that read", n)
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

// sweep makes the Executor, which does not run, look at the Runs once.
func (e *execEnv) sweep() {
	e.t.Helper()
	if err := e.executor.Recover(e.t.Context()); err != nil {
		e.t.Fatal(err)
	}
	e.executor.Sweep(e.t.Context())
}

// putBlob keeps content, which nothing refers to, and returns its digest.
func (e *execEnv) putBlob(content string) string {
	e.t.Helper()
	var b store.Blob
	if err := e.store.Tx(e.t.Context(), func(tx *store.Tx) (err error) {
		b, err = tx.PutBlob(e.t.Context(), strings.NewReader(content))
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	return b.Digest
}

// hasBlob reports whether the store holds the blob with digest.
func (e *execEnv) hasBlob(digest string) bool {
	e.t.Helper()
	_, err := e.store.GetBlob(e.t.Context(), digest, 0, 1)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		e.t.Fatal(err)
	}
	return err == nil
}

func TestASweepRemovesWhatTheStoreNoLongerHasToKeep(t *testing.T) {
	t.Parallel()
	e, a := fileEnv(t, map[string]string{"site/index.html": "one"})
	ctx := t.Context()
	site := func() string {
		m := e.mustApplyMachine(a, "m1", `{"site": "site"}`)
		return m.Effective["site"].(map[string]any)["digest"].(string)
	}
	audit := func(run string) {
		if err := e.store.Tx(ctx, func(tx *store.Tx) error {
			_, err := tx.AppendAudit(ctx, store.AuditEntry{Run: run, Principal: "user:budi", CreatedBy: "user:budi", Surface: "cli", Target: store.AuditTarget{APIVersion: "machines.example.com/v1", Kind: "Machine", Name: "m1"}, Action: "run", Phase: "Succeeded"})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	m2 := e.machine("m2", "")
	for i := range store.RevisionsKept + 4 {
		e.resize("m2", i+1)
	}
	replaced := site()
	e.files(map[string]string{"site/index.html": "two"})
	inUse := site()
	old, young := ids.New(), ids.New()
	audit(old)
	e.clock.add(store.AuditAge + time.Hour)
	audit(young)
	fresh := e.putBlob("not referred to yet")

	e.sweep()
	if e.hasBlob(replaced) {
		t.Error("the snapshot of the folder that nothing refers to stays")
	}
	if !e.hasBlob(inUse) || !e.hasBlob(fresh) {
		t.Errorf("the snapshot the spec holds stays: %v, a blob within its grace: %v, want both", e.hasBlob(inUse), e.hasBlob(fresh))
	}
	if gone, kept := e.phases(old), e.phases(young); len(gone) != 0 || len(kept) != 1 {
		t.Errorf("audit entries: %v past their time and %v within it, want the latter alone", gone, kept)
	}
	revs, err := e.store.Revisions(ctx, m2.Object.Key())
	if err != nil || len(revs) != store.RevisionsKept {
		t.Errorf("%d revisions stay (%v), want the latest %d", len(revs), err, store.RevisionsKept)
	}

	e.clock.add(store.BlobGrace)
	e.sweep()
	if e.hasBlob(fresh) {
		t.Error("a blob that nothing refers to stays past its grace")
	}
}

func TestTheBlobsOfARunGoAnHourAfterTheRun(t *testing.T) {
	t.Parallel()
	e, a := fileEnv(t, map[string]string{"page.txt": "one"})
	m := e.mustApplyMachine(a, "m1", `{"page": "page.txt"}`)
	digest := m.Effective["page"].(map[string]any)["digest"].(string)
	name := e.submit(m, "run", runOptions{})
	e.files(map[string]string{"page.txt": "two"})
	e.mustApplyMachine(a, "m1", `{"page": "page.txt"}`)
	c := e.get(name)
	if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		rec := c.Record
		rec.Object.Status["phase"] = string(kinds.PhaseFailed)
		rec.Object.Status["finishedAt"] = e.clock.Now().UTC().Format(time.RFC3339Nano)
		_, err := tx.Update(t.Context(), rec, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	e.clock.add(run.LongRetention - time.Hour)
	e.sweep()
	if !e.hasBlob(digest) {
		t.Fatal("the blob of a Run that is kept is gone")
	}
	e.clock.add(2 * time.Hour)
	e.sweep()
	if !e.hasBlob(digest) {
		t.Fatal("the blob went with its Run, without its grace")
	}
	e.clock.add(run.PruneEvery)
	e.sweep()
	if e.hasBlob(digest) {
		t.Error("the blob of the Run that was removed stays")
	}
}

func TestThePlanOfAnApprovalThatWaitsLongIsStillRead(t *testing.T) {
	t.Parallel()
	e := newExecEnvWith(t, execSetup{files: machineFiles(), kinds: []string{"Machine"}, actions: execActionNames, storeClock: true})
	e.start()
	unused := e.putBlob("nothing refers to it")
	name, _ := savedPlanRun(t, e, "m1", savedPlan, map[string]any{"plain": "just a note"})
	note := secret.BlobDigest([]byte("just a note")).Digest
	e.clock.add(10 * store.BlobGrace)
	eventually(t, "the store is pruned", func() bool { return !e.hasBlob(unused) })
	if !e.hasBlob(note) {
		t.Error("the plain blob of the plan is gone")
	}
	e.approve(name)
	sum := sha256.Sum256([]byte(savedPlan))
	if c := e.awaitPhase(name, kinds.PhaseSucceeded); c.Status.Outputs["sha256"] != hex.EncodeToString(sum[:]) {
		t.Errorf("the Run read %v, want the plan of its approval", c.Status.Outputs)
	}
}

func TestAWatcherWhoseCursorIsPastTheRetentionIsToldWhatItLost(t *testing.T) {
	t.Parallel()
	e := newExecEnvWith(t, execSetup{files: machineFiles(), kinds: []string{"Machine"}, actions: execActionNames, permissions: mayUseEvents, storeClock: true})
	e.start()
	host := e.machine("ctl", "")
	e.machine("ticks", "")
	e.do(host, map[string]any{"do": "emit", "event": tick("old", nil), "outside": true})
	unused := e.putBlob("nothing refers to it")
	e.clock.add(store.EventAge + time.Hour)
	// The Executor prunes by itself.
	eventually(t, "the store is pruned", func() bool { return !e.hasBlob(unused) })
	if out := e.do(host, map[string]any{"do": "watch", "source": "ticks", "cursor": "0"}); out["lost"] != true {
		t.Errorf("event/watch = %v, want lost", out)
	}
	got := e.read(host, map[string]any{"outside": true, "watch": true, "from": "1", "object": machineRef("")})
	if got["code"] != json.Number("-32013") || got["reason"] != "Compacted" {
		t.Errorf("object/watch from 1 gave %v, want -32013 Compacted", got)
	}
}

func TestAStoreThatCannotBePrunedDoesNotStopTheSweep(t *testing.T) {
	t.Parallel()
	e := newExecEnvWith(t, execSetup{files: machineFiles(), kinds: []string{"Machine"}, actions: execActionNames, storeClock: true})
	unused := e.putBlob("nothing refers to it")
	db, err := sql.Open("sqlite", filepath.Join(e.store.Workspace(), "store.db")+"?_pragma=busy_timeout(60000)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(t.Context(), `CREATE TRIGGER refuse BEFORE DELETE ON blobs
		BEGIN SELECT RAISE(ABORT, 'injected failure'); END`); err != nil {
		t.Fatal(err)
	}
	e.clock.add(2 * store.BlobGrace)
	e.start()
	e.awaitPhase(e.submit(e.machine("m1", ""), "run", runOptions{}), kinds.PhaseSucceeded)
	if !e.hasBlob(unused) {
		t.Fatal("the store was pruned, so nothing failed")
	}
	if _, err := db.ExecContext(t.Context(), `DROP TRIGGER refuse`); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the next sweep prunes", func() bool { return !e.hasBlob(unused) })
}
