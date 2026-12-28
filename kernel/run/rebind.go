package run

import (
	"context"
	"fmt"
	"maps"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/store"
)

// Rebind makes the Runs that no approval binds to the plugins of then go on after the
// Packages of was, which has the digest of each before by name, got other plugins without
// an apply: those that wait to be judged or for a lease, and the orchestrators under way.
// What such a Run is about is the same but for the programs that will do it. One that
// awaits or got an approval and has not started, one whose target is another one in env,
// and any other that would be invoked again become Stale, as their digest says.
func Rebind(ctx context.Context, tx *store.Tx, env Env, was map[string]string) error {
	opts := store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Run}
	for {
		page, err := tx.List(ctx, opts)
		if err != nil {
			return fmt.Errorf("list runs: %w", err)
		}
		for _, rec := range page.Items {
			if err := rebind(ctx, tx, env, was, rec); err != nil {
				return err
			}
		}
		if page.Continue == "" {
			return nil
		}
		opts.Continue = page.Continue
	}
}

func rebind(ctx context.Context, tx *store.Tx, env Env, was map[string]string, rec store.Record) error {
	c, err := Decode(rec)
	if err != nil {
		return err
	}
	s := StateOf(c.Status)
	waits := s.Phase == kinds.PhasePending && len(c.Status.Obligations) == 0
	underWay := c.Status.Orchestrator && (s.Phase == kinds.PhaseRunning || s.Awaiting == AwaitingRequest)
	if !waits && !underWay {
		return nil
	}
	v, err := lookIn(ctx, tx, env, c)
	if err != nil {
		return err
	}
	if v.digest == "" {
		return nil
	}
	before := v.subject
	if p := v.res.Kind.Package; p != nil && was[p.Name()] != "" {
		before.PluginDigest = was[p.Name()]
	}
	before.ChildPlugins = maps.Clone(before.ChildPlugins)
	for name := range before.ChildPlugins {
		if was[name] != "" {
			before.ChildPlugins[name] = was[name]
		}
	}
	if d, err := before.Digest(); err != nil || d != c.Status.Digest {
		return err
	}
	c.Status.Digest = v.digest
	return c.Save(ctx, tx)
}
