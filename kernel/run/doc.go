// Package run creates Runs and Inputs and moves them through their phases.
//
// A Run is written to the store before any plugin is called. Its spec never
// changes after Create. Its digest covers everything its plugin is given and
// everything Policy judged it by, so an approval binds to exactly that: when
// the digest changes before the Run starts, the Run is stale.
//
// An idempotency key returns the Run it was first given, within the scope
// of the target, the action and the key. A key that a caller gives lives in
// the namespace of the origin principal, and the kernel's own keys in one
// that no caller can enter. A dry run, and a Run of an action that only
// reads, is never matched by its key.
package run
