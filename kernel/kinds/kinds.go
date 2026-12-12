package kinds

import "slices"

// Group is the API group of the kernel kinds.
const Group = "up1x.dev"

// KernelVersion is the version of every kernel kind.
const KernelVersion = "v1alpha1"

// APIVersion is the apiVersion of every kernel kind.
const APIVersion = Group + "/" + KernelVersion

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

// kernelNames are the names of the kernel kinds, in the order of the
// constants above. The CLI and lookups accept the lowercase singular and
// plural as well as the kind.
var kernelNames = []Names{
	{Kind: Project, Plural: "projects", Singular: "project"},
	{Kind: Package, Plural: "packages", Singular: "package"},
	{Kind: Definition, Plural: "definitions", Singular: "definition"},
	{Kind: Run, Plural: "runs", Singular: "run"},
	{Kind: Input, Plural: "inputs", Singular: "input"},
	{Kind: Policy, Plural: "policies", Singular: "policy"},
	{Kind: Role, Plural: "roles", Singular: "role"},
	{Kind: RoleBinding, Plural: "rolebindings", Singular: "rolebinding"},
	{Kind: Secret, Plural: "secrets", Singular: "secret"},
	{Kind: Overlay, Plural: "overlays", Singular: "overlay"},
	{Kind: Plugin, Plural: "plugins", Singular: "plugin"},
}

// KernelNames returns the names of the eleven kernel kinds.
func KernelNames() []Names {
	return slices.Clone(kernelNames)
}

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
