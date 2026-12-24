package run

import "context"

// JudgeUntilDrain judges the Run named name as the Executor does after it looked at
// it, while it drained or not.
func (x *Executor) JudgeUntilDrain(ctx context.Context, name string, draining bool) error {
	return x.judgeUntilDrain(ctx, name, draining)
}

// HasMask reports whether the Invoker keeps a mask for the Run named name.
func (iv *Invoker) HasMask(name string) bool {
	iv.mu.Lock()
	defer iv.mu.Unlock()
	return iv.maskers[name] != nil
}
