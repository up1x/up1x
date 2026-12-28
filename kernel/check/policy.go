package check

import (
	"fmt"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/policy"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/value"
	"github.com/up1x/up1x/kernel/yamlval"
)

// Codes of the checks of Policies, Roles and their expressions.
const (
	AllowsAnyCommand    = "AllowsAnyCommand"
	AllowsByLabel       = "AllowsByLabel"
	ApprovalMerged      = "ApprovalMerged"
	RoleNotInForce      = "RoleNotInForce"
	TimeWithoutZone     = "TimeWithoutZone"
	UnguardedMapKey     = "UnguardedMapKey"
	builtInPrefix       = "package/"
	ownerGroup          = "group:" + principal.OwnerGroup
	suggestionForZone   = "give the zone, as in now().getHours(project.timezone)"
	suggestionForMapKey = "test it with has() or in, or read it as an optional, as in object.metadata.labels[?'env'].orValue('')"
)

func (c *checker) policies() {
	for _, p := range c.w.Policies.Policies {
		if p.Spec.Decision == kinds.DecisionAllow {
			c.allowsByLabel(p)
		}
		c.merged(p)
		if p.When() != nil && p.Package == "" {
			c.expression(p.When(), p.Position("/spec/when"), "Policy/"+p.Name)
		}
	}
	for i := range c.w.Objects {
		if o := &c.w.Objects[i]; strings.HasPrefix(o.Owners.Object, builtInPrefix) {
			c.allowsAnyCommand(o)
		}
	}
}

// expression checks an expression, written at pos in the object obj.
func (c *checker) expression(p *expr.Program, pos yamlval.Position, obj string) {
	for _, fn := range p.WithoutZone() {
		c.warn(pos, TimeWithoutZone, obj, fn+"() without a zone reads the time in UTC, not in the time zone of the Project", suggestionForZone)
	}
	for _, key := range p.UnguardedKeys() {
		c.warn(pos, UnguardedMapKey, obj, key+" may be missing, and reading a missing key is an error, which denies the Run", suggestionForMapKey)
	}
}

// allowsByLabel checks that p does not let actions run for a label alone
// that claim nothing about what they do.
func (c *checker) allowsByLabel(p *policy.Policy) {
	if m := p.Spec.Match; len(m.Actions) == 0 && (m.Traits == nil ||
		(!slices.Contains(m.Traits.Reversibility, kinds.Irreversible) && !slices.Contains(m.Traits.Privilege, kinds.PrivilegeRoot))) {
		// It names neither an action nor its traits, so it takes no approval
		// away.
		return
	}
	if len(p.Spec.Match.Labels) == 0 && (p.When() == nil || !p.When().Reads("object", "metadata", "labels")) {
		return
	}
	var actions []string
	for _, k := range c.w.Catalog.Kinds() {
		if k.Origin != kinds.OriginPackage || k.Abstract() || k.Composition() != nil {
			continue
		}
		for _, a := range k.Spec.Actions {
			t := kinds.Traits{}
			if a.Traits != nil {
				t = *a.Traits
			}
			if t.Effect == "" && t.Reversibility == "" && !a.Orchestrates && p.Covers(k, a.Name, k.MostTraits(a.Name, t)) {
				actions = append(actions, a.Name+" of "+k.Name())
			}
		}
	}
	if len(actions) == 0 {
		return
	}
	slices.Sort(actions)
	c.warn(p.Position("/spec/match/labels"), AllowsByLabel, "Policy/"+p.Name,
		fmt.Sprintf("the Policy %s lets %s run for a label, but the traits of the action do not say what it does: every object with the label runs without approval, also for an agent or an event, whatever it is", p.Name, strings.Join(actions, ", ")),
		"name the objects in match.names")
}

// merged checks that p asks for no approval that local mode gives to the
// owner alone.
func (c *checker) merged(p *policy.Policy) {
	if p.Spec.Decision != kinds.DecisionRequire || c.w.Serve {
		return
	}
	in := p.Spec.Require.Input
	var what []string
	if slices.ContainsFunc(in.From, func(f string) bool { return f != ownerGroup && f != "user:"+c.w.Owner }) {
		what = append(what, "from "+strings.Join(in.From, ", "))
	}
	if in.Quorum > 1 {
		what = append(what, fmt.Sprintf("a quorum of %d", in.Quorum))
	}
	if !c.w.Policies.SelfApprove(in.SelfApprove) {
		what = append(what, "selfApprove: false")
	}
	if len(what) == 0 {
		return
	}
	c.warn(p.Position("/spec/require"), ApprovalMerged, "Policy/"+p.Name,
		fmt.Sprintf("the Policy %s asks for an approval with %s, but on this machine the owner alone gives it: there is one user", p.Name, strings.Join(what, " and ")),
		"count on it only under up1x serve")
}

// allowsAnyCommand checks that no Policy frees an action of o, a built-in
// object of a Package, from approval whatever arguments it is given.
func (c *checker) allowsAnyCommand(o *Object) {
	if o.Kind == nil || o.Result == nil {
		return
	}
	for _, p := range c.w.Policies.Policies {
		if p.Spec.Decision != kinds.DecisionAllow {
			continue
		}
		var free []string
		for _, a := range o.Kind.Spec.Actions {
			if o.Kind.ArgsInput(a.Name) != "" && c.frees(p, o, a.Name) {
				free = append(free, a.Name)
			}
		}
		if len(free) > 0 {
			c.warn(p.Position(""), AllowsAnyCommand, "Policy/"+p.Name,
				fmt.Sprintf("the Policy %s lets %s of %s run with any arguments without approval", p.Name, strings.Join(free, " and "), o.name()),
				"declare each command as an object of its own and name those, or limit the arguments in run.inputs with when")
		}
	}
}

// frees reports whether p lets the owner or an agent of theirs run action on
// o without approval, on any surface, whatever its inputs are.
func (c *checker) frees(p *policy.Policy, o *Object, action string) bool {
	s, err := policy.SubjectOf(policy.Target{Object: o.Object, Result: o.Result, Owners: o.Owners}, action, nil)
	if err != nil {
		return false
	}
	s.Unknown = []expr.Attribute{{"run", "inputs"}}
	owner := principal.User(c.w.Owner)
	return slices.ContainsFunc([]principal.Principal{owner, owner.AsAgent()}, func(who principal.Principal) bool {
		return slices.ContainsFunc(principal.Surfaces, func(sf principal.Surface) bool {
			return c.w.Policies.Frees(p, s, policy.Request{Principal: who, Surface: sf, Owner: c.w.Owner})
		})
	})
}

// role checks a Role or a RoleBinding, which only up1x serve judges.
func (c *checker) role(o *Object) {
	if !c.w.Serve {
		c.warn(o.at(""), RoleNotInForce, o.name(), o.name()+" is not in force on this machine: only up1x serve judges Roles",
			"limit what an agent may do here with a Policy")
	}
	if o.Object.Kind != kinds.Role {
		return
	}
	if o.Kind != nil {
		c.rules(&Target{Catalog: c.w.Catalog, Kind: o.Kind, Object: o.Object, Spec: o.Object.Spec, Position: o.at}, false)
	}
	var spec kinds.RoleSpec
	if err := value.UnmarshalValue(o.Object.Spec, &spec); err != nil {
		return
	}
	for i, r := range spec.Rules {
		if r.When == "" {
			continue
		}
		env := expr.Role(c.w.Expr, nil, nil)
		if len(r.Kinds) == 1 {
			if k, err := c.w.Catalog.Kind(r.Kinds[0]); err == nil && !k.Abstract() {
				env = expr.Role(c.w.Expr, k.Schema, k.StatusOutputs)
			}
		}
		if p, err := env.Compile(r.When); err == nil {
			c.expression(p, o.at(fmt.Sprintf("/spec/rules/%d/when", i)), o.name())
		}
	}
}
