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
