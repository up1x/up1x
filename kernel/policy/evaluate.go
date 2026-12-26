package policy

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/yamlval"
)

// Message IDs of the prompts of the default obligations.
const (
	PromptIrreversible = "approval.irreversible"
	PromptRoot         = "approval.root"
	PromptProgram      = "approval.program"
	PromptAgent        = "approval.agent"
)

// UnknownAgent stands in Subject.Agents and Request.Agents for a writer that the store
// does not tell. It is no principal, so that no Policy names it.
const UnknownAgent = "agent:"

// ReasonPolicyNeedsRuntimeValue is the reason of a Run whose Policy decision
// depends on a value that is not known before the Run starts.
const ReasonPolicyNeedsRuntimeValue = "PolicyNeedsRuntimeValue"

// Subject is the target and the action of one Run, or of one node of the
// tree of a Composition, as Policy judges them.
type Subject struct {
	// Kind is the kind of the target.
	Kind *catalog.Kind
	// Object is the target with its effective spec and its effective labels
	// and annotations, whoever wrote them.
	Object object.Object
	// RootLabels and RootAnnotations are the labels and annotations of the
	// target that the root files own. They alone count for allow.
	RootLabels      map[string]string
	RootAnnotations map[string]string
	// NameFromRoot reports a target that the root files or a Package declare.
	// Only then may match.names of an allow match it: every allow is of the
	// root files, so one that names a built-in object of a Package is how they
	// name it.
	NameFromRoot bool
	// PackageSpec reports a target of which a Package declares a part of the
	// spec. An allow frees it only when it names it.
	PackageSpec bool
	// APIContribution reports a target whose effective spec, or that of an
	// object it refers to, holds anything written through the API. allow
	// never frees such a target.
	APIContribution bool
	// Agents are the agents that were the last to write a part of the spec of the
	// target, or of an Overlay that patches it. For a child of a Composition they are those
	// of the Composition at the top, and for an object in a slot also those of the
	// Composition that calls it. One that the user trusts as themselves is none of them.
	Agents []string
	// Action is the action, Implements the action of an Interface that it
	// implements, and Traits its effective traits.
	Action       string
	Implements   *kinds.RunImplements
	Traits       kinds.Traits
	Orchestrates bool
	Agentic      bool
	// own, when set, are what the profile serve denies an agent by, in place of
	// Traits: those that do not come from an orchestrator alone, whose steps are
	// each judged as a Run of their own.
	own *kinds.Traits
	// Unknown are the attributes not known yet, for a child of a
	// Composition whose spec reads the outputs of another child.
	Unknown []expr.Attribute
}

// Request is what Policy knows of the Run besides its subject.
type Request struct {
	Principal principal.Principal
	Surface   principal.Surface
	// Owner is the name of the owner in local mode.
	Owner      string
	DryRun     bool
	Inputs     map[string]any
	Depth      int
	CreatedBy  string
	OnBehalfOf string
	// ByHand reports a Run that its principal, a user or an agent that they trust as
	// themselves, asked for by itself, or a child of one: none that an apply, an event or
	// a controller made, or whose steps an agent wrote last.
	ByHand bool
	// Agents are the agents that the Run comes from besides its target: those that were
	// the last to write the targets of the Runs above it, and those that chose its inputs.
	// One that the user trusts as themselves is none of them.
	Agents []string
}

// Obligation is an Input that a Run must have answered before it runs.
type Obligation struct {
	// Policies are the Policies whose require made it, empty for one that is a
	// default obligation alone.
	Policies    []string
	From        []string
	Quorum      int
	SelfApprove bool
	ExpiresIn   time.Duration
	// Prompt is the message of the Policies, or the message ID of the
	// default obligation, such as approval.irreversible.
	Prompt string
}

// Decision is what Policy decides for a Run.
type Decision struct {
	// Denied reports a Run that may not run, DeniedBy the Policy that
	// denied it, or empty for a default of the profile, and Message why.
	Denied   bool
	DeniedBy string
	Message  string
	// Node is the node of the tree of a Composition that was denied, or
	// empty for the Run's own target.
	Node string
	// Obligations are what the Run must have answered first.
	Obligations []Obligation
	// Matched are the Policies that matched the Run, in the order of the
	// set, each with what it decides.
	Matched []Match
}

// Match is a Policy that matched a Run, and what it decides.
type Match struct {
	Policy   string
	Decision kinds.Decision
}

// Error reports a Policy that cannot be judged. The Run is denied.
type Error struct {
	Policy string
	Reason string
	Err    error
}

func (e *Error) Error() string {
	return fmt.Sprintf("policy %s: %v", e.Policy, e.Err)
}

func (e *Error) Unwrap() error { return e.Err }

// Evaluate judges a Run of the subject s. A Policy that fails to evaluate
// denies the Run: the decision then has Denied and the error says why. A Run
// of an orchestrator, whose traits come from its steps, is judged only for
// that and for a deny: each step is judged for what it asks, and for what the
// profile denies, as a Run of its own.
func (set *Set) Evaluate(s Subject, req Request) (Decision, error) {
	if s.Orchestrates {
		d, _, _, err := set.match(s, req)
		return d, err
	}
	d, requires, def, err := set.evaluate(s, req)
	if err != nil || d.Denied {
		return d, err
	}
	var defaults []Obligation
	if def != nil {
		defaults = append(defaults, *def)
	}
	d.Obligations = set.obligations(requires, defaults)
	return d, nil
}

// evaluate judges a Run of s. Unless it denies the Run, it returns the
// require Policies that match and the default obligation.
func (set *Set) evaluate(s Subject, req Request) (Decision, []*Policy, *Obligation, error) {
	d, allows, requires, err := set.match(s, req)
	if err != nil || d.Denied {
		return d, nil, nil, err
	}
	def, denied := set.defaults(s, req, allows)
	if denied != "" {
		return Decision{Denied: true, Message: denied, Matched: d.Matched}, nil, nil, nil
	}
	return d, requires, def, nil
}

// match judges a Run of s by the Policies alone: whether one denies it, and
// otherwise the allow and the require Policies that match.
func (set *Set) match(s Subject, req Request) (d Decision, allows, requires []*Policy, err error) {
	for _, p := range set.Policies {
		allow := p.Spec.Decision == kinds.DecisionAllow
		ok, err := set.matches(p, s, req, allow)
		if err != nil {
			return Decision{Denied: true, DeniedBy: p.Name, Message: err.Error(), Matched: d.Matched}, nil, nil, err
		}
		if !ok {
			continue
		}
		d.Matched = append(d.Matched, Match{Policy: p.Name, Decision: p.Spec.Decision})
		switch p.Spec.Decision {
		case kinds.DecisionDeny:
			if !d.Denied {
				d.Denied, d.DeniedBy, d.Message = true, p.Name, p.Spec.Message
			}
		case kinds.DecisionRequire:
			requires = append(requires, p)
		case kinds.DecisionAllow:
			allows = append(allows, p)
		default:
		}
	}
	return d, allows, requires, nil
}

// judged returns the traits that a Run is matched by: a dry run reads,
// unless the Policy matches dry runs by name.
func judged(p *Policy, s Subject, req Request) kinds.Traits {
	if req.DryRun && (p == nil || p.Spec.Match.DryRun == nil || !*p.Spec.Match.DryRun) {
		return kinds.Traits{Effect: kinds.EffectRead, Reversibility: kinds.Reversible, Privilege: kinds.PrivilegeUser, RunsPrograms: new(false)}
	}
	return s.Traits
}

// matches reports whether p matches the Run, as allow sees it when allow.
func (set *Set) matches(p *Policy, s Subject, req Request, allow bool) (bool, error) {
	m := &p.Spec.Match
	if allow && s.APIContribution {
		return false, nil
	}
	if m.DryRun != nil && *m.DryRun != req.DryRun {
		return false, nil
	}
	if len(p.kinds) > 0 && !slices.ContainsFunc(p.kinds, func(k *catalog.Kind) bool { return kindMatches(k, s.Kind) }) {
		return false, nil
	}
	if len(m.Actions) > 0 && !slices.ContainsFunc(m.Actions, func(a string) bool {
		return a == s.Action || (s.Implements != nil && a == s.Implements.Action)
	}) {
		return false, nil
	}
	named := slices.ContainsFunc(p.names, func(t target) bool { return t.kind == s.Kind && t.name == s.Object.Metadata.Name })
	if len(p.names) > 0 && (!named || allow && !s.NameFromRoot) || allow && s.PackageSpec && !named {
		return false, nil
	}
	if m.Traits != nil && !traitsMatch(m.Traits, judged(p, s, req)) {
		return false, nil
	}
	labels := s.Object.Metadata.Labels
	if allow {
		labels = s.RootLabels
	}
	for k, v := range m.Labels {
		if got, ok := labels[k]; !ok || got != v {
			return false, nil
		}
	}
	if len(m.Principals) > 0 && !slices.ContainsFunc(m.Principals, func(pr string) bool { return set.isPrincipal(pr, req) }) {
		return false, nil
	}
	if len(m.Surfaces) > 0 && !slices.Contains(m.Surfaces, kinds.Surface(req.Surface)) {
		return false, nil
	}
	if p.when == nil {
		return true, nil
	}
	return set.when(p, s, req, allow)
}

// Frees reports whether the allow p, by itself, takes away the approval that
// a Run of the subject s asks for by default, which one of an orchestrator
// never does.
func (set *Set) Frees(p *Policy, s Subject, req Request) bool {
	if s.Orchestrates {
		return false
	}
	if ok, err := set.matches(p, s, req, true); err != nil || !ok {
		return false
	}
	asks := func(allows ...*Policy) bool {
		def, denied := set.defaults(s, req, allows)
		return def != nil || denied != ""
	}
	return asks() && !asks(p)
}

// Covers reports whether p may match a Run of the action a on some object of
// the kind k, whose traits are t, by its match.kinds, match.names,
// match.actions and match.traits.
func (p *Policy) Covers(k *catalog.Kind, a string, t kinds.Traits) bool {
	m := &p.Spec.Match
	if len(p.kinds) > 0 && !slices.ContainsFunc(p.kinds, func(pk *catalog.Kind) bool { return kindMatches(pk, k) }) {
		return false
	}
	if len(p.names) > 0 && !slices.ContainsFunc(p.names, func(n target) bool { return n.kind == k }) {
		return false
	}
	if len(m.Actions) > 0 && !slices.Contains(m.Actions, a) && !slices.ContainsFunc(k.Implementations(), func(im *catalog.Implementation) bool {
		return slices.ContainsFunc(m.Actions, func(ia string) bool { return im.Actions[ia] == a })
	}) {
		return false
	}
	return m.Traits == nil || traitsMatch(m.Traits, t)
}

// When returns the compiled when, or nil when p has none.
func (p *Policy) When() *expr.Program { return p.when }

// Position returns where the value at the JSON Pointer ptr within p is
// written. For one in the short form it is where its item starts, and for a
// proposal of a Package the zero Position.
func (p *Policy) Position(ptr string) yamlval.Position {
	if p.Package != "" {
		return yamlval.Position{}
	}
	return p.at(ptr)
}

// Selects returns the names of the Policies whose match selects an object
// of the kind k named name with the labels: match.kinds, match.names and
// match.labels, whatever the Run. It tells which Policies stop applying to
// an object when its labels change.
func (set *Set) Selects(k *catalog.Kind, name string, labels map[string]string) []string {
	var out []string
	for _, p := range set.Policies {
		if len(p.kinds) > 0 && !slices.ContainsFunc(p.kinds, func(pk *catalog.Kind) bool { return kindMatches(pk, k) }) {
			continue
		}
		if len(p.names) > 0 && !slices.ContainsFunc(p.names, func(t target) bool { return t.kind == k && t.name == name }) {
			continue
		}
		matched := true
		for key, v := range p.Spec.Match.Labels {
			if got, ok := labels[key]; !ok || got != v {
				matched = false
				break
			}
		}
		if matched {
			out = append(out, p.Name)
		}
	}
	return out
}

// when evaluates the when of p. A value it cannot reach is an error, and so
// is a decision that depends on a value not known yet.
func (set *Set) when(p *Policy, s Subject, req Request, allow bool) (bool, error) {
	obj := s.Object
	obj.Metadata.Labels = s.Object.Metadata.Labels
	obj.Metadata.Annotations = s.Object.Metadata.Annotations
	if allow {
		obj.Metadata.Labels, obj.Metadata.Annotations = s.RootLabels, s.RootAnnotations
	}
	ov := ObjectValue(obj)
	jt := judged(p, s, req)
	t := jt.Complete()
	vars := map[string]any{
		"object":    ov,
		"oldObject": ov,
		"run": map[string]any{
			"inputs": orEmpty(req.Inputs), "dryRun": req.DryRun, "depth": json.Number(strconv.Itoa(req.Depth)),
			"onBehalfOf": nullable(req.OnBehalfOf), "createdBy": req.CreatedBy,
		},
		"action": map[string]any{
			"name": s.Action, "orchestrates": s.Orchestrates, "agentic": s.Agentic,
			"traits": map[string]any{
				"effect": string(t.Effect), "reversibility": string(t.Reversibility), "privilege": string(t.Privilege),
				"idempotent": *t.Idempotent, "dryRun": *t.DryRun, "runsPrograms": *t.RunsPrograms,
			},
			"implements": implementsValue(s.Implements),
		},
		"principal": cel(principal.ForCEL(req.Principal, req.Surface, req.Owner, set.Project.Groups)),
		"project":   map[string]any{"name": set.Project.Name, "timezone": set.Project.Timezone, "profile": string(set.Project.Profile)},
	}
	v, err := p.when.Eval(vars, s.Unknown...)
	if err != nil {
		return false, &Error{Policy: p.Name, Err: err}
	}
	if _, unknown := expr.Unknown(v); unknown {
		return false, &Error{Policy: p.Name, Reason: ReasonPolicyNeedsRuntimeValue, Err: errors.New("when depends on a value that is not known before the Run starts")}
	}
	b, ok := v.(bool)
	if !ok {
		return false, &Error{Policy: p.Name, Err: fmt.Errorf("when gave %T, not a bool", v)}
	}
	return b, nil
}

// kindMatches reports whether the kind written in match.kinds, which may be
// an Interface, matches the kind of a target.
func kindMatches(matched, target *catalog.Kind) bool {
	if matched == target {
		return true
	}
	if !matched.Abstract() {
		return false
	}
	return slices.ContainsFunc(target.Implementations(), func(im *catalog.Implementation) bool { return im.Interface == matched })
}

// traitsMatch reports whether t has one of the values of each field of m.
func traitsMatch(m *kinds.TraitsMatch, t kinds.Traits) bool {
	t = (&t).Complete()
	return (len(m.Effect) == 0 || slices.Contains(m.Effect, t.Effect)) &&
		(len(m.Reversibility) == 0 || slices.Contains(m.Reversibility, t.Reversibility)) &&
		(len(m.Privilege) == 0 || slices.Contains(m.Privilege, t.Privilege)) &&
		(m.RunsPrograms == nil || *m.RunsPrograms == *t.RunsPrograms)
}

// isPrincipal reports whether pr, from match.principals, names the origin
// principal of req: itself, or a group it belongs to.
func (set *Set) isPrincipal(pr string, req Request) bool {
	if pr == req.Principal.String() {
		return true
	}
	group, ok := strings.CutPrefix(pr, "group:")
	if !ok {
		return false
	}
	return slices.Contains(principal.ForCEL(req.Principal, req.Surface, req.Owner, set.Project.Groups).Groups, group)
}

// obligations returns what a Run has to have answered: what the require Policies ps
// ask, and the default obligations. Those with the same from merge: the largest
// quorum, selfApprove only when all allow it, and the shortest expiry. A local
// kernel has one user, who meets every from, so there they all merge into one.
func (set *Set) obligations(ps []*Policy, defaults []Obligation) []Obligation {
	var all []Obligation
	for _, p := range ps {
		in := p.Spec.Require.Input
		all = append(all, Obligation{
			Policies: []string{p.Name}, From: slices.Sorted(slices.Values(in.From)), Quorum: max(in.Quorum, 1),
			SelfApprove: set.SelfApprove(in.SelfApprove), ExpiresIn: p.expiresIn, Prompt: p.Spec.Message,
		})
	}
	var out []Obligation
	for i, next := range append(all, defaults...) {
		at := slices.IndexFunc(out, func(o Obligation) bool { return !set.server || slices.Equal(o.From, next.From) })
		if at < 0 {
			out = append(out, next)
			continue
		}
		o := &out[at]
		for _, f := range next.From {
			if !slices.Contains(o.From, f) {
				o.From = append(o.From, f)
			}
		}
		slices.Sort(o.From)
		o.Policies = append(o.Policies, next.Policies...)
		o.Quorum = max(o.Quorum, next.Quorum)
		o.SelfApprove = o.SelfApprove && next.SelfApprove
		o.ExpiresIn = min(o.ExpiresIn, next.ExpiresIn)
		// What a Policy says comes before the message ID of a default.
		if next.Prompt != "" && (i < len(all) || o.Prompt == "") {
			o.Prompt = strings.TrimPrefix(o.Prompt+"\n"+next.Prompt, "\n")
		}
	}
	return out
}

// SelfApprove returns the selfApprove of an Input: as written, or what the
// profile gives.
func (set *Set) SelfApprove(written *bool) bool {
	if written != nil {
		return *written
	}
	return set.Project.Profile != kinds.ProfileServe
}

// defaults returns the default obligation of the Run, or why the profile
// denies it. allows are the allow Policies that matched.
func (set *Set) defaults(s Subject, req Request, allows []*Policy) (*Obligation, string) {
	jt := judged(nil, s, req)
	t := jt.Complete()
	names := func(p *Policy) bool {
		return slices.ContainsFunc(p.Spec.Match.Actions, func(a string) bool {
			return a == s.Action || (s.Implements != nil && a == s.Implements.Action)
		})
	}
	agentNamed := func(p *Policy) bool { return slices.Contains(p.Spec.Match.Principals, req.Principal.String()) }
	freed := func(f func(*Policy) bool) bool { return slices.ContainsFunc(allows, f) }

	irreversible := t.Reversibility == kinds.Irreversible
	root := t.Privilege == kinds.PrivilegeRoot
	agent := req.Principal.IsAgent()
	serve := set.Project.Profile == kinds.ProfileServe

	// What a person types on their own machine is their decision already, unless
	// someone said that it cannot be undone, or an agent may have written it: through
	// the API, or in the files as the last one to apply a change of it. A person who
	// applies sees what changes; of what an agent applied, the approval tells first.
	typed := t.Assumed && req.ByHand && !serve && !s.APIContribution && len(s.Agents) == 0

	var prompts []string
	if irreversible && !typed && !freed(func(p *Policy) bool { return names(p) || slices.Contains(p.traits().Reversibility, kinds.Irreversible) }) {
		prompts = append(prompts, PromptIrreversible)
	}
	if root && !freed(func(p *Policy) bool { return names(p) || p.namesRoot() }) {
		prompts = append(prompts, PromptRoot)
	}
	// A program does all that the user can, such as answer an approval, so one that comes
	// from an agent is shown to a person first, whoever runs it. An allow says that it
	// trusts every agent that the program comes from. One that matched says true of the
	// trait, if anything.
	if from := slices.Concat(s.Agents, req.Agents); *t.RunsPrograms && len(from) > 0 &&
		!freed(func(p *Policy) bool { return p.trusts(from) && (names(p) || p.traits().RunsPrograms != nil) }) {
		prompts = append(prompts, PromptProgram)
	}
	if agent {
		agentRoot := root && !freed(func(p *Policy) bool { return agentNamed(p) && p.namesRoot() })
		agentIrreversible := irreversible && !typed && !freed(agentNamed)
		agentWrite := t.Effect == kinds.EffectWrite && !freed(agentNamed)
		switch {
		case serve && s.owns(agentRoot, agentIrreversible):
			return nil, "the serve profile denies an agent an irreversible or root action unless an allow Policy names the agent"
		case serve && agentWrite:
			prompts = append(prompts, PromptAgent)
		case !serve && (agentRoot || agentIrreversible):
			prompts = append(prompts, PromptAgent)
		default:
		}
	}
	if len(prompts) == 0 {
		return nil, ""
	}
	o := &Obligation{
		From: []string{"group:owner"}, Quorum: 1, SelfApprove: !serve,
		ExpiresIn: DefaultExpiresIn, Prompt: prompts[0],
	}
	if serve && (o.Prompt == PromptAgent || o.Prompt == PromptProgram) {
		// A person has to see what the agent writes, not a second person: anyone
		// who may approve on the target answers, the user of the agent too.
		o.From, o.SelfApprove = nil, true
	}
	return o, ""
}

// trusts reports whether p names each of agents.
func (p *Policy) trusts(agents []string) bool {
	return !slices.ContainsFunc(agents, func(a string) bool { return !slices.Contains(p.Spec.Match.Principals, a) })
}

// traits returns match.traits of p, empty when it has none.
func (p *Policy) traits() kinds.TraitsMatch {
	if p.Spec.Match.Traits == nil {
		return kinds.TraitsMatch{}
	}
	return *p.Spec.Match.Traits
}

// namesRoot reports whether p names the actions that run as root by that trait.
func (p *Policy) namesRoot() bool {
	return slices.Contains(p.traits().Privilege, kinds.PrivilegeRoot)
}

// owns reports whether a Run of s is root or irreversible, as root and
// irreversible say of its traits, by what does not come from an orchestrator
// alone.
func (s Subject) owns(root, irreversible bool) bool {
	return root && (s.own == nil || s.own.Privilege == kinds.PrivilegeRoot) ||
		irreversible && (s.own == nil || s.own.Reversibility == kinds.Irreversible)
}

// ObjectValue returns obj as the variable object of an expression, whose spec
// and labels are the effective ones.
func ObjectValue(obj object.Object) map[string]any {
	meta := map[string]any{
		"name": obj.Metadata.Name, "uid": obj.Metadata.UID,
		"labels": stringsValue(obj.Metadata.Labels), "annotations": stringsValue(obj.Metadata.Annotations),
	}
	out := map[string]any{
		"apiVersion": obj.APIVersion, "kind": obj.Kind, "metadata": meta,
		"spec": orEmpty(obj.Spec), "status": orEmpty(obj.Status),
	}
	return out
}

func stringsValue(m map[string]string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func orEmpty(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return maps.Clone(m)
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func implementsValue(im *kinds.RunImplements) map[string]any {
	if im == nil {
		return map[string]any{"interface": "", "action": ""}
	}
	return map[string]any{"interface": im.Interface, "action": im.Action}
}

func cel(c principal.CEL) map[string]any {
	groups := make([]any, len(c.Groups))
	for i, g := range c.Groups {
		groups[i] = g
	}
	return map[string]any{"name": c.Name, "type": c.Type, "groups": groups, "surface": c.Surface}
}
