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
}

// Complete returns base traits with every unwritten field set to its most
// dangerous value: write, irreversible, not idempotent, no dry run, and
// root. A nil receiver stands for traits that are not written at all.
func (t *Traits) Complete() Traits {
	out := Traits{
		Effect:        EffectWrite,
		Reversibility: Irreversible,
		Idempotent:    new(false),
		DryRun:        new(false),
		Privilege:     PrivilegeRoot,
	}
	if t == nil {
		return out
	}
	if t.Effect != "" {
		out.Effect = t.Effect
	}
	if t.Reversibility != "" {
		out.Reversibility = t.Reversibility
	}
	if t.Idempotent != nil {
		out.Idempotent = new(*t.Idempotent)
	}
	if t.DryRun != nil {
		out.DryRun = new(*t.DryRun)
	}
	if t.Privilege != "" {
		out.Privilege = t.Privilege
	}
	return out
}

// Lighter returns the JSON names of the fields that the partial traits t
// writes with a value lighter than the complete traits base, in field
// order. Heavier means write over read over none, irreversible over
// compensable over reversible, root over user, and false over true for
// idempotent and dryRun. Fields that t does not write are never lighter.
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
