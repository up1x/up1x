package sdk

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func sourceStart(id, generation int) string {
	return `{"jsonrpc":"2.0","id":` + itoa(id) + `,"method":"source/start","params":{"object":` +
		`{"apiVersion":"test.up1x.dev/v1alpha1","kind":"Widget","metadata":{"name":"w","generation":` + itoa(generation) + `}}}}`
}

func TestStartsInParallelLeaveOneSourceAndShutdownEndsIt(t *testing.T) {
	s := newTestServer()
	var running, most atomic.Int64
	s.Source("Widget", func(ctx context.Context, _ Object) error {
		n := running.Add(1)
		m := most.Load()
		for n > m && !most.CompareAndSwap(m, n) {
			m = most.Load()
		}
		<-ctx.Done()
		running.Add(-1)
		return nil
	})
	k := start(t, s)
	for i := 1; i <= 20; i++ {
		k.send(sourceStart(i, i))
	}
	for range 20 {
		if m := k.recv(); m["result"] == nil {
			t.Fatalf("source/start = %v", m)
		}
	}
	k.send(`{"jsonrpc":"2.0","id":99,"method":"shutdown"}`)
	k.recv()
	select {
	case err := <-k.done:
		if err != nil {
			t.Errorf("Serve = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return: a source was left running")
	}
	if running.Load() != 0 || most.Load() != 1 {
		t.Errorf("%d sources run after shutdown, %d at most at once; want 0 and 1", running.Load(), most.Load())
	}
}

func TestASourceThatEndsOnItsOwnRunsAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int64
		h := func(ctx context.Context, _ Object) error {
			if calls.Add(1) < 3 {
				return errors.New("cannot read")
			}
			<-ctx.Done()
			return nil
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			keepRunning(ctx, h, Object{Kind: "Widget"}, "w")
		}()
		time.Sleep(sourceRestart + 2*sourceRestart + time.Millisecond)
		synctest.Wait()
		if calls.Load() != 3 {
			t.Errorf("the source ran %d times, want again after each end", calls.Load())
		}
		cancel()
		<-done
	})
}
