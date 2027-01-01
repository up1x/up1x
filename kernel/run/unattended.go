package run

import (
	"context"

	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/policy"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/store"
)

// Unattended is a Run that the plugin of an object would make for an event, or the plugins
// of orchestrators below that one, as run/create does.
type Unattended struct {
	// By is the object that makes a Run for an event, and OnBehalfOf how its plugin names it.
	By         object.Key
	OnBehalfOf string
	// Steps end in the Run itself. Those before it are the orchestrators that lead to it,
	// the outermost first.
	Steps []UnattendedStep
}

// UnattendedStep is an action on the object of Target.
type UnattendedStep struct {
	Target object.Key
	Action string
}

// Evaluate judges the Run by the Policies of env, without making it. Its depth is that for
// an event born from no Run. owner is the owner of the workspace. The inputs of an action
// with steps count as not known yet, as the event gives them: a step whose when reads one
// counts as a step that runs.
//
// shortcut: it leaves out the agents that chose the inputs of the Run; take them once a
// check misses an approval for them.
func (u Unattended) Evaluate(ctx context.Context, tx *store.Tx, env Env, owner principal.Principal) (policy.Decision, error) {
	by, _, ok, err := LastApplier(ctx, tx, u.By)
	if err != nil {
		return policy.Decision{}, err
	}
	if !ok {
		by = owner
	}
	req := policy.Request{Principal: by, Surface: principal.Event, Owner: owner.Name, OnBehalfOf: u.OnBehalfOf, Depth: len(u.Steps) - 1}
	maker := u.By
	for _, s := range u.Steps[:len(u.Steps)-1] {
		rec, err := tx.Get(ctx, s.Target)
		if err != nil {
			return policy.Decision{}, err
		}
		k, err := env.Catalog.ForObject(s.Target.APIVersion, s.Target.Kind)
		if err != nil {
			return policy.Decision{}, err
		}
		causes := []principal.Principal{req.Principal}
		if by, _, ok, err := LastApplier(ctx, tx, s.Target); err != nil {
			return policy.Decision{}, err
		} else if ok {
			causes = append(causes, by)
		}
		if req.Principal, err = principal.Derive(k.Agentic(s.Action), causes...); err != nil {
			return policy.Decision{}, err
		}
		agents, err := agentsOf(ctx, tx, env, rec)
		if err != nil {
			return policy.Decision{}, err
		}
		req.Agents = append(req.Agents, agents...)
		req.Surface, maker = principal.Orchestrator, s.Target
	}
	k, err := env.Catalog.ForObject(maker.APIVersion, maker.Kind)
	if err != nil {
		return policy.Decision{}, err
	}
	switch {
	case k.Spec == nil:
	case k.Spec.Owner.Plugin == "":
		req.CreatedBy = principal.Kernel
	default:
		req.CreatedBy = principal.CreatedByPlugin(k.Spec.Owner.Plugin)
	}
	last := u.Steps[len(u.Steps)-1]
	rec, err := tx.Get(ctx, last.Target)
	if err != nil {
		return policy.Decision{}, err
	}
	res, err := env.Render(ctx, rec)
	if err != nil {
		return policy.Decision{}, err
	}
	if in := res.Inputs(last.Action); in != nil && res.Steps(last.Action) != nil {
		req.Inputs = map[string]any{}
		for _, name := range in.Root().Properties() {
			req.Inputs[name] = map[string]any{expr.UnknownKey: []any{"inputs." + name}}
		}
	}
	return Evaluate(ctx, tx, env, rec, res, last.Action, req)
}
