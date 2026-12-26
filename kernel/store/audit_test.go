package store_test

import (
	"bufio"
	"bytes"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
)

// userTraits are complete traits of an action that needs no root.
var userTraits = kinds.Traits{
	Effect: kinds.EffectWrite, Reversibility: kinds.Reversible,
	Idempotent: new(true), DryRun: new(true), Privilege: kinds.PrivilegeUser,
}

func auditEntry(run string, traits kinds.Traits) store.AuditEntry {
	return store.AuditEntry{
		Run:       run,
		Principal: "user:alice", CreatedBy: "user:alice", Surface: "cli",
		Target: store.AuditTarget{APIVersion: "runtime.up1x.dev/v1alpha1", Kind: "Service", Name: "web"},
		Action: "deploy", Traits: traits,
	}
}

// appendAudit adds entries to the audit log in one transaction and returns
// them as stored.
func appendAudit(t *testing.T, s *store.Store, in ...store.AuditEntry) []store.AuditEntry {
	t.Helper()
	var out []store.AuditEntry
	err := s.Tx(t.Context(), func(tx *store.Tx) error {
		for _, e := range in {
			got, err := tx.AppendAudit(t.Context(), e)
			if err != nil {
				return err
			}
			out = append(out, got)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("AppendAudit: %v", err)
	}
	return out
}

// exportAudit returns the entries that ExportAudit writes, one per line.
func exportAudit(t *testing.T, s *store.Store, f store.AuditFilter) []store.AuditEntry {
	t.Helper()
	var buf bytes.Buffer
	if err := s.ExportAudit(t.Context(), &buf, f); err != nil {
		t.Fatalf("ExportAudit: %v", err)
	}
	var out []store.AuditEntry
	lines := bufio.NewScanner(&buf)
	for lines.Scan() {
		var e store.AuditEntry
		if err := value.Unmarshal(lines.Bytes(), &e); err != nil {
			t.Fatalf("line %q: %v", lines.Text(), err)
		}
		out = append(out, e)
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestExportAuditWritesEachEntryOnALine(t *testing.T) {
	t.Parallel()
	c := newClock()
	s := newStore(t, c)
	userRun := "019b1d2e-0000-7000-8000-000000000001"
	rootRun := "019b1d2e-0000-7000-8000-000000000002"
	evaluated := auditEntry(userRun, userTraits)
	evaluated.Policies = []store.PolicyDecision{
		{Policy: "prod-deploy", Decision: kinds.DecisionRequire},
		{Policy: "agents", Decision: kinds.DecisionAllow},
	}
	answered := auditEntry(userRun, userTraits)
	answered.Answer = &store.AuditAnswer{Input: userRun + "-0", By: "user:alice", Surface: "cli", SelfApproved: true}
	root := userTraits
	root.Privilege = kinds.PrivilegeRoot
	running := auditEntry(rootRun, root)
	running.Phase = "Running"
	// Traits that do not say otherwise ask for root.
	unknown := auditEntry(rootRun, kinds.Traits{Effect: kinds.EffectRead, Reversibility: kinds.Irreversible})
	unknown.Phase, unknown.Reason = "Failed", "Timeout"

	stored := appendAudit(t, s, evaluated, answered, running, unknown)
	for i, e := range stored {
		if e.Seq != int64(i+1) || !e.At.Equal(c.Now()) {
			t.Errorf("entry %d: seq %d at %v, want %d at %v", i, e.Seq, e.At, i+1, c.Now())
		}
	}
	if stored[3].Traits.Privilege != kinds.PrivilegeRoot || *stored[3].Traits.Idempotent {
		t.Errorf("incomplete traits stored as %+v, want them completed with the most dangerous values", stored[3].Traits)
	}

	if diff := cmp.Diff(stored, exportAudit(t, s, store.AuditFilter{})); diff != "" {
		t.Errorf("export (-stored +exported):\n%s", diff)
	}
	if diff := cmp.Diff(stored[2:], exportAudit(t, s, store.AuditFilter{Privileged: true})); diff != "" {
		t.Errorf("privileged export (-want +got):\n%s", diff)
	}
}

func TestExportAuditSelectsByTimeAndRun(t *testing.T) {
	t.Parallel()
	c := newClock()
	s := newStore(t, c)
	start := c.Now()
	run1, run2 := "019b1d2e-0000-7000-8000-000000000001", "019b1d2e-0000-7000-8000-000000000002"
	appendAudit(t, s, auditEntry(run1, userTraits))
	c.Advance(1)
	appendAudit(t, s, auditEntry(run2, userTraits), store.AuditEntry{
		Principal: "user:alice", Surface: "cli",
		Target:      store.AuditTarget{APIVersion: kinds.APIVersion, Kind: kinds.Secret, Name: "tg"},
		SecretValue: &store.AuditSecretValue{Key: "value"},
	})
	c.Advance(1)
	appendAudit(t, s, auditEntry(run1, userTraits))

	far := func(year int) time.Time { return time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC) }
	tests := map[string]struct {
		filter store.AuditFilter
		want   []int64
	}{
		"since holds its own time":         {store.AuditFilter{Since: start.Add(1)}, []int64{2, 3, 4}},
		"since just after an entry":        {store.AuditFilter{Since: start.Add(2)}, []int64{4}},
		"since in another zone":            {store.AuditFilter{Since: start.Add(2).In(time.FixedZone("", 8*60*60))}, []int64{4}},
		"until does not hold its own time": {store.AuditFilter{Until: start.Add(1)}, []int64{1}},
		"since and until":                  {store.AuditFilter{Since: start.Add(1), Until: start.Add(2)}, []int64{2, 3}},
		"times too early for the log":      {store.AuditFilter{Since: far(1), Until: far(1600)}, nil},
		"times too late for the log":       {store.AuditFilter{Since: start, Until: far(9999)}, []int64{1, 2, 3, 4}},
		"since a time too late":            {store.AuditFilter{Since: far(9999)}, nil},
		"run":                              {store.AuditFilter{Run: run1}, []int64{1, 4}},
		"run and since":                    {store.AuditFilter{Run: run1, Since: start.Add(1)}, []int64{4}},
		"after":                            {store.AuditFilter{After: 2}, []int64{3, 4}},
		"a page holds at least one entry":  {store.AuditFilter{MaxBytes: 1}, []int64{1}},
		"the next page":                    {store.AuditFilter{After: 1, MaxBytes: 1}, []int64{2}},
	}
	for name, tc := range tests {
		var got []int64
		for _, e := range exportAudit(t, s, tc.filter) {
			got = append(got, e.Seq)
		}
		if diff := cmp.Diff(tc.want, got); diff != "" {
			t.Errorf("%s: entries (-want +got):\n%s", name, diff)
		}
	}
}

func TestAuditEntriesCannotBeChanged(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "store.db")
	s, err := store.Open(t.Context(), path, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	want := appendAudit(t, s, auditEntry("019b1d2e-0000-7000-8000-000000000001", userTraits))
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, update := range []string{
		`UPDATE audit SET record = '{}'`,
		`UPDATE audit SET privileged = 0`,
		`INSERT OR REPLACE INTO audit (seq, at, privileged, record) SELECT seq, at, privileged, '{}' FROM audit`,
	} {
		if _, err := db.ExecContext(t.Context(), update); err == nil {
			t.Errorf("%s succeeded, want it refused", update)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	s = open(t, path, store.Options{})
	if diff := cmp.Diff(want, exportAudit(t, s, store.AuditFilter{})); diff != "" {
		t.Errorf("audit log after the attempts (-want +got):\n%s", diff)
	}
}

func TestAppendAuditNeedsRunAndWhoAndWhat(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	run := "019b1d2e-0000-7000-8000-000000000001"
	tests := map[string]func(*store.AuditEntry){
		"run not a name": func(e *store.AuditEntry) { e.Run = "web" },
		"no principal":   func(e *store.AuditEntry) { e.Principal = "" },
		"no createdBy":   func(e *store.AuditEntry) { e.CreatedBy = "" },
		"no surface":     func(e *store.AuditEntry) { e.Surface = "" },
		"no target":      func(e *store.AuditEntry) { e.Target = store.AuditTarget{} },
		"no action":      func(e *store.AuditEntry) { e.Action = "" },
	}
	for name, change := range tests {
		e := auditEntry(run, userTraits)
		change(&e)
		err := s.Tx(t.Context(), func(tx *store.Tx) error {
			_, err := tx.AppendAudit(t.Context(), e)
			return err
		})
		if !errors.Is(err, store.ErrInvalid) {
			t.Errorf("%s: AppendAudit = %v, want ErrInvalid", name, err)
		}
	}
}

func TestPruneDropsOldAuditEntriesAndNumbersGoOn(t *testing.T) {
	t.Parallel()
	c := newClock()
	s := newStore(t, c)
	run := "019b1d2e-0000-7000-8000-000000000001"
	appendAudit(t, s, auditEntry(run, userTraits), auditEntry(run, userTraits))
	c.Advance(store.AuditAge)
	kept := appendAudit(t, s, auditEntry(run, userTraits))
	c.Advance(1)
	prune(t, s)
	if diff := cmp.Diff(kept, exportAudit(t, s, store.AuditFilter{})); diff != "" {
		t.Errorf("audit log after prune (-want +got):\n%s", diff)
	}
	c.Advance(store.AuditAge)
	prune(t, s)
	if got := appendAudit(t, s, auditEntry(run, userTraits)); got[0].Seq != 4 {
		t.Errorf("seq after the log was emptied = %d, want 4", got[0].Seq)
	}
}
