package kinds

// Effect says what an Action does to the world.
type Effect string

// Effects, from lightest to heaviest.
const (
	EffectNone  Effect = "none"
	EffectRead  Effect = "read"
	EffectWrite Effect = "write"
)

// Reversibility says whether an Action's effect can be undone.
type Reversibility string

// Reversibilities, from lightest to heaviest.
const (
	Reversible   Reversibility = "reversible"
	Compensable  Reversibility = "compensable"
	Irreversible Reversibility = "irreversible"
)

// Privilege says whether an Action needs root.
type Privilege string

// Privileges, from lightest to heaviest.
const (
	PrivilegeUser Privilege = "user"
	PrivilegeRoot Privilege = "root"
)

// Traits are the risk claims of an Action. In a Definition they are the
// Action's base traits; in traitsWhen and in the traits of a root file they
// are a partial set that only makes the base heavier. A field that is not
// written is left zero or nil.
type Traits struct {
	Effect        Effect        `json:"effect,omitzero"`
	Reversibility Reversibility `json:"reversibility,omitzero"`
	Idempotent    *bool         `json:"idempotent,omitzero"`
	DryRun        *bool         `json:"dryRun,omitzero"`
	Privilege     Privilege     `json:"privilege,omitzero"`
	// RunsPrograms says whether the action runs, on the machine that the plugin works
	// on, a program that the spec or the inputs choose. Nobody is asked about it unless
	// the program comes from an agent.
	RunsPrograms *bool `json:"runsPrograms,omitzero"`
	// Assumed reports, of complete traits, that they are irreversible only as
	// nobody wrote whether the action can be undone. It is no claim, so that it is
	// left out wherever traits are written.
	Assumed bool `json:"-"`
	// IdempotentAssumed is the same for traits that are not idempotent.
	IdempotentAssumed bool `json:"-"`
}

// Complete returns base traits with every unwritten field set to its most
// dangerous value: write, irreversible, not idempotent, no dry run, root, and
// running programs. A nil receiver stands for traits that are not written at all.
// Complete traits are complete again unchanged.
func (t *Traits) Complete() Traits {
	out := Traits{
		Effect:        EffectWrite,
		Reversibility: Irreversible,
		Idempotent:    new(false),
		DryRun:        new(false),
		Privilege:     PrivilegeRoot,
		RunsPrograms:  new(true),
		Assumed:       true,

		IdempotentAssumed: true,
	}
	if t == nil {
		return out
	}
	if t.Effect != "" {
		out.Effect = t.Effect
	}
	if t.Reversibility != "" {
		out.Reversibility, out.Assumed = t.Reversibility, t.Assumed
	}
	if t.Idempotent != nil {
		out.Idempotent, out.IdempotentAssumed = new(*t.Idempotent), t.IdempotentAssumed
	}
	if t.DryRun != nil {
		out.DryRun = new(*t.DryRun)
	}
	if t.Privilege != "" {
		out.Privilege = t.Privilege
	}
	if t.RunsPrograms != nil {
		out.RunsPrograms = new(*t.RunsPrograms)
	}
	return out
}

// Lighter returns the JSON names of the fields that the partial traits t
// writes with a value lighter than the complete traits base, in field
// order. Heavier means write over read over none, irreversible over
// compensable over reversible, root over user, false over true for idempotent and
// dryRun, and true over false for runsPrograms. Fields that t does not write are
// never lighter.
func (t *Traits) Lighter(base Traits) []string {
	var out []string
	if t.Effect != "" && effectRank[t.Effect] < effectRank[base.Effect] {
		out = append(out, "effect")
	}
	if t.Reversibility != "" && reversibilityRank[t.Reversibility] < reversibilityRank[base.Reversibility] {
		out = append(out, "reversibility")
	}
	if t.Idempotent != nil && *t.Idempotent && !boolOr(base.Idempotent) {
		out = append(out, "idempotent")
	}
	if t.DryRun != nil && *t.DryRun && !boolOr(base.DryRun) {
		out = append(out, "dryRun")
	}
	if t.Privilege != "" && privilegeRank[t.Privilege] < privilegeRank[base.Privilege] {
		out = append(out, "privilege")
	}
	if t.RunsPrograms != nil && !*t.RunsPrograms && (base.RunsPrograms == nil || *base.RunsPrograms) {
		out = append(out, "runsPrograms")
	}
	return out
}

// Heavier returns the complete traits t made heavier by the partial traits
// set: each field that set writes with a heavier value than t takes it. A
// lighter value in set never makes t lighter. What is irreversible in either as
// written is so in the result.
func (t Traits) Heavier(set Traits) Traits {
	out := t.Complete()
	if set.Effect != "" && effectRank[set.Effect] > effectRank[out.Effect] {
		out.Effect = set.Effect
	}
	switch by := reversibilityRank[set.Reversibility] - reversibilityRank[out.Reversibility]; {
	case set.Reversibility == "" || by < 0:
	case by > 0:
		out.Reversibility, out.Assumed = set.Reversibility, set.Assumed
	default:
		out.Assumed = out.Assumed && set.Assumed
	}
	if set.Idempotent != nil && !*set.Idempotent {
		out.IdempotentAssumed = set.IdempotentAssumed && (out.IdempotentAssumed || *out.Idempotent)
		out.Idempotent = new(false)
	}
	if set.DryRun != nil && !*set.DryRun {
		out.DryRun = new(false)
	}
	if set.Privilege != "" && privilegeRank[set.Privilege] > privilegeRank[out.Privilege] {
		out.Privilege = set.Privilege
	}
	if set.RunsPrograms != nil && *set.RunsPrograms {
		out.RunsPrograms = new(true)
	}
	return out
}

// Filled returns the complete traits t of an action that a step runs, with what nobody wrote
// of them, whether it can be undone and whether it is idempotent, as claim has it, the traits
// of the action with that step: who wrote that one knows what the step does. What nobody
// wrote in claim either stays as it is, and so does all that is written in t.
func (t Traits) Filled(claim Traits) Traits {
	out, claim := t.Complete(), claim.Complete()
	if out.Assumed && !claim.Assumed {
		out.Reversibility, out.Assumed = claim.Reversibility, false
	}
	if out.IdempotentAssumed && !claim.IdempotentAssumed {
		out.Idempotent, out.IdempotentAssumed = claim.Idempotent, false
	}
	return out
}

// Written returns t as though somebody wrote all of it, so that Filled leaves it alone.
func (t Traits) Written() Traits {
	t.Assumed, t.IdempotentAssumed = false, false
	return t
}

// Worst returns the complete traits that are the heaviest of each of
// traits, field by field: the heaviest effect, reversibility and privilege,
// idempotent and dryRun only when every one of them is, and runsPrograms when any
// one does. Without traits it returns the heaviest traits of all, as for traits not
// written.
func Worst(traits ...Traits) Traits {
	if len(traits) == 0 {
		// What is not known at all is taken as written.
		return (*Traits)(nil).Complete().Written()
	}
	out := traits[0].Complete()
	for _, t := range traits[1:] {
		out = out.Heavier(t.Complete())
	}
	return out
}

// The ranks of trait values, lightest first. A value outside the closed
// enum, which the schema rejects, ranks with the lightest.
var (
	effectRank        = map[Effect]int{EffectNone: 0, EffectRead: 1, EffectWrite: 2}
	reversibilityRank = map[Reversibility]int{Reversible: 0, Compensable: 1, Irreversible: 2}
	privilegeRank     = map[Privilege]int{PrivilegeUser: 0, PrivilegeRoot: 1}
)

// boolOr returns *b, or false for nil, the heavier value.
func boolOr(b *bool) bool {
	return b != nil && *b
}
