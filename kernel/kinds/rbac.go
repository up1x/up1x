package kinds

// Verb is a right a Role grants.
type Verb string

// Verbs.
const (
	VerbGet     Verb = "get"
	VerbList    Verb = "list"
	VerbWatch   Verb = "watch"
	VerbApply   Verb = "apply"
	VerbDelete  Verb = "delete"
	VerbRun     Verb = "run"
	VerbApprove Verb = "approve"
	VerbCancel  Verb = "cancel"
	VerbUpdate  Verb = "update"
	VerbAdopt   Verb = "adopt"
	VerbUse     Verb = "use"
)

// RoleSpec grants rights on kinds. Roles are evaluated only by a server.
type RoleSpec struct {
	Rules []Rule `json:"rules"`
}

// Rule grants verbs on kinds.
type Rule struct {
	// Kinds are written group/Kind.
	Kinds []string `json:"kinds"`
	Verbs []Verb   `json:"verbs"`
	// Actions limit the run verb to these Actions.
	Actions []string `json:"actions,omitzero"`
	// When is a CEL expression; the rule applies only when it is true.
	When string `json:"when,omitzero"`
}

// RoleBindingSpec gives a Role to subjects, each written user:<name>,
// group:<name> or agent:<name>.
type RoleBindingSpec struct {
	Role     string   `json:"role"`
	Subjects []string `json:"subjects"`
}
