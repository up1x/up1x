package events

import (
	"context"
	"sync"

	"github.com/up1x/up1x/kernel/store"
)

// SystemEvents exposes systemEvents to the tests.
var SystemEvents = systemEvents

// FailWrites makes the next n write transactions of the recorder fail with
// err, until the test ends. Tests that call it must not run in parallel.
func FailWrites(t interface{ Cleanup(func()) }, n int, err error) {
	orig := writeTx
	var mu sync.Mutex
	writeTx = func(st *store.Store, ctx context.Context, fn func(*store.Tx) error) error {
		mu.Lock()
		fail := n > 0
		n--
		mu.Unlock()
		if fail {
			return err
		}
		return orig(st, ctx, fn)
	}
	t.Cleanup(func() { writeTx = orig })
}
