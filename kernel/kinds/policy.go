package kinds

// Decision is what a Policy decides for the Runs it matches.
type Decision string

// Decisions.
const (
	DecisionAllow   Decision = "allow"
	DecisionDeny    Decision = "deny"
	DecisionRequire Decision = "require"
)

// Surface is the way a Run entered the kernel.
type Surface string

// Surfaces. The list is closed.
const (
	SurfaceCLI          Surface = "cli"
	SurfaceTUI          Surface = "tui"
	SurfaceWeb          Surface = "web"
	SurfaceMCP          Surface = "mcp"
	SurfaceChat         Surface = "chat"
	SurfaceEvent        Surface = "event"
	SurfaceOrchestrator Surface = "orchestrator"
	SurfaceController   Surface = "controller"
)

// InputApproval is the type of an Input that asks for approval.
const InputApproval = "approval"

// InputChoice is the type of an Input whose answer is one of the values of
// its schema's enum.
const InputChoice = "choice"

// InputText is the type of an Input whose answer is a text.
const InputText = "text"

// InputSecret is the type of an Input whose answer is a secret, which the
// kernel keeps in a temporary Secret of the Run that asked for it.
const InputSecret = "secret"

// PurposePrivilege is the purpose of a secret Input that asks for the
// password of a privilege before an action that needs root. Its answer is
// kept only in the memory of the kernel, never in a Secret.
const PurposePrivilege = "privilege"

// PolicySpec decides whether a Run may go ahead. Match and When select the
// Runs; Decision says what happens to them.
type PolicySpec struct {
	Match Match `json:"match,omitzero"`
	// When is a CEL expression; the Policy matches only when it is true.
	When     string   `json:"when,omitzero"`
	Decision Decision `json:"decision"`
	Require  *Require `json:"require,omitzero"`
	Message  string   `json:"message,omitzero"`
}

// Match selects Runs. Every field that is set must match.
type Match struct {
	// Kinds are written group/Kind and may name an Interface.
	Kinds []string `json:"kinds,omitzero"`
	// Names are written <kind>/<name>.
	Names      []string          `json:"names,omitzero"`
	Actions    []string          `json:"actions,omitzero"`
	Traits     *TraitsMatch      `json:"traits,omitzero"`
	Labels     map[string]string `json:"labels,omitzero"`
	Principals []string          `json:"principals,omitzero"`
	Surfaces   []Surface         `json:"surfaces,omitzero"`
	DryRun     *bool             `json:"dryRun,omitzero"`
}

// TraitsMatch matches the effective traits of a Run's Action.
type TraitsMatch struct {
	Effect        []Effect        `json:"effect,omitzero"`
	Reversibility []Reversibility `json:"reversibility,omitzero"`
	Privilege     []Privilege     `json:"privilege,omitzero"`
	RunsPrograms  *bool           `json:"runsPrograms,omitzero"`
}

// Require is the obligation a require Policy adds to a Run.
type Require struct {
	Input RequireInput `json:"input"`
}

// RequireInput is the Input a Run must have satisfied before it runs.
type RequireInput struct {
	Type   string   `json:"type"`
	From   []string `json:"from,omitzero"`
	Quorum int      `json:"quorum,omitzero"`
	// SelfApprove is nil when the profile decides.
	SelfApprove *bool  `json:"selfApprove,omitzero"`
	ExpiresIn   string `json:"expiresIn,omitzero"`
}
