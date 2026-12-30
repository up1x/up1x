package run

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/policy"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/store"
)

// byHand returns policy.Request.ByHand of the Run c: the Run at the top of the ones
// that made it was asked for with api/run by its principal, and none of them runs for an
// agent (forAgent), was caused by an apply, an event or a change of an object, or runs on an
// object that a write through the API shaped or an agent wrote last, and whose steps it may
// so have chosen. What a person applied at the command line does not count as such a write
// for a Run of a person. A retry takes the inputs of the Run that it retries, so that one
// has to be so too, and a Run that is gone does not tell.
func byHand(ctx context.Context, tx *store.Tx, c Created, env Env) (bool, error) {
	for {
		s := c.Spec
		if s.CausedBy != nil || s.OnBehalfOf != "" || c.Lifecycle() == LifecycleAdopt {
			return false, nil
		}
		if agent, err := forAgent(ctx, tx, c, env); err != nil || agent {
			return false, err
		}
		// A step that the kernel retries is judged by the retry of its parent.
		if s.ParentRun == "" {
			if s.CreatedBy != s.Principal || s.RetryOf == "" {
				return s.CreatedBy == s.Principal, nil
			}
			next, ok, err := runAt(ctx, tx, s.RetryOf)
			if err != nil || !ok {
				return false, err
			}
			c = next
			continue
		}
		next, rec, ok, err := above(ctx, tx, c)
		if err != nil || !ok {
			return false, err
		}
		if own, err := shapedByHand(ctx, tx, env, s.Principal, rec); err != nil || !own {
			return false, err
		}
		c = next
	}
}

// shapedByHand reports whether no agent wrote rec last, and no write through the API shaped
// it but, for a Run whose principal by is a person, what a person applied at the command line.
func shapedByHand(ctx context.Context, tx *store.Tx, env Env, by string, rec store.Record) (bool, error) {
	r, _, err := render.ReadRendered(rec)
	if err != nil {
		return false, err
	}
	if len(r.APIContribution) > 0 {
		if p, err := principal.Parse(by); err != nil || p.IsAgent() || !fromCommandLine(rec, r.APIContribution) {
			return false, err
		}
	}
	agents, err := agentsOf(ctx, tx, env, rec)
	return err == nil && len(agents) == 0, err
}

// fromCommandLine returns policy.Subject.FromCommandLine of the object rec, which writes
// through the API shaped as cs says: each of cs is a field of rec, or its declaration, that
// up1x apply -f wrote. Any client may write as that field manager, so the surface of its
// last write has to be the command line too, which an object from before the store kept it
// does not tell. Whether an agent wrote it is for agentsOf to say.
func fromCommandLine(rec store.Record, cs []render.Contribution) bool {
	const cli = string(principal.CLI)
	return len(cs) > 0 && !slices.ContainsFunc(cs, func(c render.Contribution) bool {
		return c.DeclaredBy != cli && (c.Field == "" || c.FieldManager != cli || rec.Writers[cli].Surface != cli)
	})
}

// forAgent reports whether the Run c runs for an agent, other than for one that the user
// trusts as themselves (Env.TrustAgents). One is trusted that asked at the command line for
// the Run at the top of those that made c. So is one for whom that runs, or c alone, as it
// wrote an object, whose writers count by themselves. A model that an action on the way lets
// choose is not.
func forAgent(ctx context.Context, tx *store.Tx, c Created, env Env) (bool, error) {
	by, err := principal.Parse(c.Spec.Principal)
	if err != nil || !by.IsAgent() || !env.TrustAgents {
		return by.IsAgent(), err
	}
	for c.Spec.ParentRun != "" {
		next, rec, ok, err := above(ctx, tx, c)
		if err != nil || !ok {
			return true, err
		}
		if r, _, err := render.ReadRendered(rec); err != nil || r.Actions[next.Spec.Action].Agentic {
			return true, err
		}
		c = next
	}
	if by, err = principal.Parse(c.Spec.Principal); err != nil || !by.IsAgent() {
		return false, err
	}
	s := principal.Surface(c.Spec.Surface)
	return s != principal.CLI && s != principal.Event && s != principal.Controller, nil
}

// above returns the Run that made the Run c and the target of that, and false when either
// is gone.
func above(ctx context.Context, tx *store.Tx, c Created) (Created, store.Record, bool, error) {
	next, ok, err := runAt(ctx, tx, c.Spec.ParentRun)
	if err != nil || !ok {
		return Created{}, store.Record{}, false, err
	}
	rec, err := tx.Get(ctx, targetKey(next))
	if errors.Is(err, store.ErrNotFound) {
		return Created{}, store.Record{}, false, nil
	}
	return next, rec, err == nil, err
}

// runAt returns the Run named name, and false when it is gone.
func runAt(ctx context.Context, tx *store.Tx, name string) (Created, bool, error) {
	c, err := Get(ctx, tx, name)
	if errors.Is(err, store.ErrNotFound) {
		return Created{}, false, nil
	}
	return c, err == nil, err
}

// targetKey returns the key of the target of the Run c.
func targetKey(c Created) object.Key {
	t := c.Spec.Target
	return object.Key{APIVersion: t.APIVersion, Kind: t.Kind, Namespace: object.DefaultNamespace, Name: t.Name}
}

// agentsOf returns policy.Subject.Agents of the object rec: the agents that were the last
// to write what a field manager declares of its spec, or of that of an Overlay that patches
// it as it renders (Env.Overlays). One that the user trusts as themselves (Env.TrustAgents)
// is none for what it applied from the files at the command line. An object without a
// revision, one of whose Overlays nothing tells, and a child that its Composition no longer
// declares, do not tell.
func agentsOf(ctx context.Context, tx *store.Tx, env Env, rec store.Record) ([]string, error) {
	for render.IsChild(rec) {
		key, uid := render.ParentKey(rec)
		parent, err := tx.Get(ctx, key)
		if errors.Is(err, store.ErrNotFound) || err == nil && parent.Object.Metadata.UID != uid {
			return []string{policy.UnknownAgent}, nil
		}
		if err != nil {
			return nil, err
		}
		rec = parent
	}
	own, err := WritersOf(ctx, tx, rec)
	if err != nil {
		return nil, err
	}
	wrote := []map[string]store.Writer{own}
	if env.Overlays != nil {
		overlays, err := env.Overlays(ctx, rec)
		if err != nil {
			return nil, err
		}
		if overlays == nil {
			return []string{policy.UnknownAgent}, nil
		}
		for _, name := range slices.Sorted(maps.Keys(overlays)) {
			wrote = append(wrote, overlays[name])
		}
	}
	var out []string
	for _, by := range wrote {
		if len(by) == 0 {
			return []string{policy.UnknownAgent}, nil
		}
		for _, m := range slices.Sorted(maps.Keys(by)) {
			p, err := principal.Parse(by[m].Principal)
			if err != nil {
				return nil, err
			}
			trusted := env.TrustAgents && m == render.FieldManagerRootFiles && by[m].Surface == string(principal.CLI)
			if p.IsAgent() && !trusted {
				out = append(out, p.String())
			}
		}
	}
	return out, nil
}

// WritersOf returns store.Record.Writers of rec, or nil when nothing tells who wrote it.
func WritersOf(ctx context.Context, tx *store.Tx, rec store.Record) (map[string]store.Writer, error) {
	if len(rec.Writers) > 0 {
		return rec.Writers, nil
	}
	// It was written before the store kept them.
	last, _, ok, err := LastApplier(ctx, tx, rec.Object.Key())
	if err != nil || !ok {
		return nil, err
	}
	return map[string]store.Writer{"": {Principal: last.String()}}, nil
}

// agentsAbove returns policy.Request.Agents and InputAgents of the Run c: wrote are those of
// the targets of the Runs above it, and chose, when it has inputs, those that chose them.
// That is the principal of the Run, or whoever wrote the object on whose behalf it runs, and
// the same of the Runs above it, which give it its inputs, and of one that it retries, whose
// inputs it takes. What made the retried Run gave it those inputs alone, not what runs now.
// A Run or an object that is gone does not tell.
func agentsAbove(ctx context.Context, tx *store.Tx, c Created, env Env) (wrote, chose []string, err error) {
	made := &wrote // what the targets of the Runs further up count as
	for inputs := hasInputs(c.Spec); ; {
		s := c.Spec
		if inputs && hasInputs(s) {
			agent, err := forAgent(ctx, tx, c, env)
			if err != nil {
				return nil, nil, err
			}
			if agent {
				chose = append(chose, s.Principal)
			}
			more, err := agentsOnBehalf(ctx, tx, env, s.OnBehalfOf)
			if err != nil {
				return nil, nil, err
			}
			chose = append(chose, more...)
		}
		var next Created
		var ok bool
		var err error
		switch {
		case s.ParentRun != "":
			var rec store.Record
			if next, rec, ok, err = above(ctx, tx, c); ok {
				var more []string
				more, err = agentsOf(ctx, tx, env, rec)
				*made = append(*made, more...)
			}
		case inputs && s.RetryOf != "":
			made = &chose
			next, ok, err = runAt(ctx, tx, s.RetryOf)
		default:
			return wrote, chose, nil
		}
		if err != nil {
			return nil, nil, err
		}
		if !ok {
			*made = append(*made, policy.UnknownAgent)
			return wrote, chose, nil
		}
		c = next
	}
}

// hasInputs reports whether someone may have given the inputs of a Run with spec s. One
// that the kernel made by itself, such as a converge, has the defaults of its action alone.
func hasInputs(s kinds.RunSpec) bool {
	return len(s.Inputs) > 0 && (s.CreatedBy != principal.Kernel || s.ParentRun != "")
}

// agentsOnBehalf is agentsOf of the object that ref, a RunSpec.OnBehalfOf, names, or
// nothing for a Run on behalf of none.
func agentsOnBehalf(ctx context.Context, tx *store.Tx, env Env, ref string) ([]string, error) {
	if ref == "" {
		return nil, nil
	}
	kind, name, _ := strings.Cut(ref, "/")
	k, err := render.KindNamed(env.Catalog, kind)
	if err != nil {
		return []string{policy.UnknownAgent}, nil //nolint:nilerr // A kind that is gone tells of nobody.
	}
	return agentsAt(ctx, tx, env, object.Key{APIVersion: k.APIVersion(), Kind: k.Names.Kind, Namespace: object.DefaultNamespace, Name: name})
}

// agentsAt is agentsOf of the object with key.
func agentsAt(ctx context.Context, tx *store.Tx, env Env, key object.Key) ([]string, error) {
	rec, err := tx.Get(ctx, key)
	if errors.Is(err, store.ErrNotFound) {
		return []string{policy.UnknownAgent}, nil
	}
	if err != nil {
		return nil, err
	}
	return agentsOf(ctx, tx, env, rec)
}

// fromAgent reports whether what the Run c runs comes from an agent: one asked for the Run
// or chose its inputs, or was the last to write the spec of its target or of that of a Run
// above it. One that the user trusts is an agent here all the same.
func (iv *Invoker) fromAgent(ctx context.Context, tx *store.Tx, c Created) (bool, error) {
	if by, err := principal.Parse(c.Spec.Principal); err != nil || by.IsAgent() {
		return true, err
	}
	var env Env
	if iv.opts.Env != nil {
		var err error
		if env, err = iv.opts.Env(ctx, tx); err != nil {
			return false, err
		}
		env.TrustAgents = false
	}
	agents, err := agentsAt(ctx, tx, env, targetKey(c))
	if err != nil || len(agents) > 0 {
		return true, err
	}
	wrote, chose, err := agentsAbove(ctx, tx, c, env)
	return len(wrote)+len(chose) > 0, err
}
