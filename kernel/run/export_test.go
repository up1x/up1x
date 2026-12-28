package run

import (
	"context"
	"time"

	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/store"
)

// JudgeUntilDrain judges the Run named name as the Executor does after it looked at
// it, while it drained or not.
func (x *Executor) JudgeUntilDrain(ctx context.Context, name string, draining bool) error {
	return x.judgeUntilDrain(ctx, name, draining)
}

// Resume moves on the Run named name, of an orchestrator that waits, as the Executor does
// after it looked at it.
func (x *Executor) Resume(ctx context.Context, name string) error { return x.resume(ctx, name) }

// Backoff is the wait of x before the automatic retry of an attempt.
func (x *Executor) Backoff(attempt int) time.Duration { return x.opts.Backoff(attempt) }

// HasMask reports whether the Invoker keeps a mask for the Run named name.
func (iv *Invoker) HasMask(name string) bool {
	iv.mu.Lock()
	defer iv.mu.Unlock()
	return iv.maskers[name] != nil
}

// Rebind makes the Run named name, on an instance, look as it does from when the outcome of
// its attempt is written until Invoke returns, and returns what ends that.
func (iv *Invoker) Rebind(name string, inst *plugin.Instance, attempt int) (unbind func()) {
	b := &binding{run: name, instance: inst, answered: make(chan struct{}), attempt: attempt}
	iv.mu.Lock()
	defer iv.mu.Unlock()
	iv.byRun[name] = b
	return func() { iv.unbind(b) }
}

// LetGo makes the invoke of the Run named name look as it does once it no longer takes a
// cancel, though Stop has just found it.
func (iv *Invoker) LetGo(name string) {
	iv.mu.Lock()
	defer iv.mu.Unlock()
	iv.byRun[name].gone = true
}

// Invoking reports whether the Run named name is being invoked, or gets ready to be.
func (iv *Invoker) Invoking(name string) bool {
	iv.mu.Lock()
	defer iv.mu.Unlock()
	return iv.byRun[name] != nil
}

// Cancelling reports whether the invoke of the Run named name knows that the Run is
// cancelled.
func (iv *Invoker) Cancelling(name string) bool {
	iv.mu.Lock()
	b := iv.byRun[name]
	iv.mu.Unlock()
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.cancelled != ""
}

// Sweep lets go of what f holds of Runs that ended a while ago.
func (f *Followed) Sweep(ctx context.Context, s *store.Store) error { return f.sweep(ctx, s) }
