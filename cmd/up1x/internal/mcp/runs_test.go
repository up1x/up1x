package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/ids"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// runStore is a store of Runs that the tools read through the API.
type runStore struct {
	t *testing.T
	*store.Store
}

func newRunStore(t *testing.T) *runStore {
	t.Helper()
	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "store.db"), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return &runStore{t, st}
}

// add makes n Runs, each with three steps that were made after it, and returns their names.
func (s *runStore) add(n int) (names []string) {
	s.t.Helper()
	err := s.Tx(s.t.Context(), func(tx *store.Tx) error {
		for range n {
			top := ids.New()
			names = append(names, top)
			for i := range 4 {
				o := runWith(map[string]any{
					"phase": "Failed", "startedAt": "2026-12-01T10:00:00Z", "finishedAt": "2026-12-01T10:00:03Z",
					"contexts": map[string]any{"": map[string]any{"digest": strings.Repeat("c", 2000)}}, "lease": map[string]any{"holder": "h", "fencing": 1},
					"error": map[string]any{"reason": "CallFailed", "message": strings.Repeat("m", 3000), "details": map[string]any{"failed": "send"}},
				})
				if o.Metadata.Name = top; i > 0 {
					o.Metadata.Name = ids.New()
					o.Metadata.Labels = map[string]string{run.LabelChildOf: top, run.LabelStep: fmt.Sprintf("step-%d", i)}
				}
				if _, err := tx.Create(s.t.Context(), store.Record{Object: o}, nil); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		s.t.Fatal(err)
	}
	return names
}

func (s *runStore) answer(method string, params any) (any, error) {
	b, err := jcs.Marshal(params)
	if err != nil {
		return nil, err
	}
	return (&api.Server{Store: s.Store}).Handle(context.Background(), api.Caller{}, method, b)
}

func TestTheRunsThatAnAgentListsAreTheNewestInShortWithoutTheirSteps(t *testing.T) {
	t.Parallel()
	s := newRunStore(t)
	want := s.add(200)
	slices.Reverse(want)
	server := fake(s.answer)
	type page struct {
		Items    []listedRun
		Continue string
	}
	list := func(args map[string]any) (p page, body string) {
		t.Helper()
		body, failed := server.callForTest(t, "up1x_list", args)
		if err := json.Unmarshal([]byte(body), &p); failed || err != nil {
			t.Fatalf("up1x_list = %s (%v)", body, err)
		}
		return p, body
	}
	args := map[string]any{"kind": "run"}
	first, body := list(args)
	if len(first.Items) != 20 || first.Items[0].Run != want[0] || len(body) > 10000 {
		t.Errorf("the first page has %d Runs in %d characters, want the newest 20 in short", len(first.Items), len(body))
	}
	r := first.Items[0]
	if r.Target != "machine/m1" || r.Action != "go" || r.Phase != "Failed" || r.Principal != "agent:a" || r.Created.IsZero() || r.FinishedAt == "" ||
		r.Error == nil || r.Error.Reason != "CallFailed" || len(r.Error.Message) != maxPackageText || r.Error.Details != nil {
		t.Errorf("a Run of the list = %+v, want what tells it, with the start of why it failed", r)
	}
	got, pages := []string{}, 0
	for p := first; ; p, _ = list(args) {
		for _, r := range p.Items {
			got = append(got, r.Run)
		}
		if pages++; p.Continue == "" || pages > 20 {
			break
		}
		args["continue"] = p.Continue
		s.add(1) // It is newer than all that is still to come.
	}
	if !slices.Equal(got, want) {
		t.Errorf("the pages hold %d Runs, want each of the %d once, the newest first", len(got), len(want))
	}
	if last, body := list(map[string]any{"kind": "run", "limit": 1}); len(last.Items) != 1 || len(body) > 1000 {
		t.Errorf("the last Run = %s, want it in short", body)
	}
}

func TestAnAgentListsTheStepsThatItAsksFor(t *testing.T) {
	t.Parallel()
	s := newRunStore(t)
	top := s.add(2)[0]
	for selector, want := range map[string]int{
		run.LabelChildOf + "=" + top: 3, run.LabelStep + "=step-1": 2, "!" + run.LabelLifecycle + "," + run.LabelStep + "=step-1": 2,
		"!" + run.LabelStep: 2, "!" + run.LabelLifecycle: 2, "": 2,
	} {
		body, failed := fake(s.answer).callForTest(t, "up1x_list", map[string]any{"kind": "run", "labelSelector": selector})
		if n := strings.Count(body, `"created":`); failed || n != want {
			t.Errorf("up1x_list of the Runs with %q = %d Runs, want %d: %s", selector, n, want, body)
		}
	}
}

func TestAnAgentReadsARunWithoutWhatTheKernelKeepsForItself(t *testing.T) {
	t.Parallel()
	s := newRunStore(t)
	name := s.add(1)[0]
	for _, sub := range []string{"", api.SubStatus} {
		body, failed := fake(s.answer).callForTest(t, "up1x_get", map[string]any{"up1x_target": "run/" + name, "subresource": sub})
		if failed || !strings.Contains(body, `"phase":"Failed"`) {
			t.Errorf("up1x_get with the subresource %q = %s, want the Run", sub, body)
		}
		for _, member := range []string{"judged", "contexts", "lease", "obligations"} {
			if strings.Contains(body, `"`+member+`":`) {
				t.Errorf("up1x_get with the subresource %q has %s: %s", sub, member, body)
			}
		}
	}
}
