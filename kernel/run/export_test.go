package run

import (
	"context"
	"time"

	"github.com/up1x/up1x/kernel/store"
)

// JudgeUntilDrain judges the Run named name as the Executor does after it looked at
// it, while it drained or not.
func (x *Executor) JudgeUntilDrain(ctx context.Context, name string, draining bool) error {
	return x.judgeUntilDrain(ctx, name, draining)
}

// Backoff is the wait of x before the automatic retry of an attempt.
func (x *Executor) Backoff(attempt int) time.Duration { return x.opts.Backoff(attempt) }

// HasMask reports whether the Invoker keeps a mask for the Run named name.
func (iv *Invoker) HasMask(name string) bool {
	iv.mu.Lock()
	defer iv.mu.Unlock()
	return iv.maskers[name] != nil
}

// Sweep lets go of what f holds of Runs that ended a while ago.
func (f *Followed) Sweep(ctx context.Context, s *store.Store) error { return f.sweep(ctx, s) }
