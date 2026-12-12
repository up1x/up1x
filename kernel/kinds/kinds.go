package kinds

// Group is the API group of the kernel kinds.
const Group = "up1x.dev"

// APIVersion is the apiVersion of every kernel kind.
const APIVersion = Group + "/v1alpha1"

// The kernel kinds.
const (
	Project     = "Project"
	Package     = "Package"
	Definition  = "Definition"
	Run         = "Run"
	Input       = "Input"
	Policy      = "Policy"
	Role        = "Role"
	RoleBinding = "RoleBinding"
	Secret      = "Secret"
	Overlay     = "Overlay"
	Plugin      = "Plugin"
)

// declared are the kernel kinds that manifests declare. The kernel writes
// the others, Run, Input and Plugin, itself.
var declared = []string{Project, Package, Definition, Policy, Role, RoleBinding, Secret, Overlay}

// NewSpec returns a pointer to a new spec of kind, or nil when kind is not a
// kernel kind that manifests declare.
func NewSpec(kind string) any {
	switch kind {
	case Project:
		return new(ProjectSpec)
	case Package:
		return new(PackageSpec)
	case Definition:
		return new(DefinitionSpec)
	case Policy:
		return new(PolicySpec)
	case Role:
		return new(RoleSpec)
	case RoleBinding:
		return new(RoleBindingSpec)
	case Secret:
		return new(SecretSpec)
	case Overlay:
		return new(OverlaySpec)
	}
	return nil
}
