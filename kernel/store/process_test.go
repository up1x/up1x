package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/store"
)

func TestProcessesAreRecordedReplacedAndForgotten(t *testing.T) {
	t.Parallel()
	s := kerneltest.Store(t, store.Options{})
	ctx := t.Context()
	at := time.Unix(100, 0)
	err := s.Tx(ctx, func(tx *store.Tx) error {
		for _, p := range []store.Process{
			{PID: 10, Start: 1, Plugin: "a", Started: at},
			{PID: 11, Start: 2, Plugin: "b", Started: at},
			{PID: 10, Start: 3, Plugin: "c", Started: at},
		} {
			if err := tx.RecordProcess(ctx, p); err != nil {
				return err
			}
		}
		// Another process with PID 11 is not this record.
		return tx.ForgetProcess(ctx, 11, 9)
	})
	if err != nil {
		t.Fatal(err)
	}
	got := processes(ctx, t, s)
	want := []store.Process{{PID: 10, Start: 3, Plugin: "c", Started: at}, {PID: 11, Start: 2, Plugin: "b", Started: at}}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("processes (-want +got):\n%s", diff)
	}
	if err := s.Tx(ctx, func(tx *store.Tx) error { return tx.ForgetProcess(ctx, 11, 2) }); err != nil {
		t.Fatal(err)
	}
	if got := processes(ctx, t, s); len(got) != 1 || got[0].PID != 10 {
		t.Errorf("after forget = %v", got)
	}
}

func processes(ctx context.Context, t *testing.T, s *store.Store) []store.Process {
	t.Helper()
	ps, err := s.Processes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return ps
}
