package kinds

// PluginExec is the plugin type that runs a local program.
const PluginExec = "exec"

// PackageSpec is the spec of a Package: the kinds, plugin, policy
// proposals and built-in objects it brings. The Package's name is its
// metadata.name.
type PackageSpec struct {
	// Version is a SemVer version.
	Version     string         `json:"version,omitzero"`
	Description string         `json:"description,omitzero"`
	License     string         `json:"license,omitzero"`
	Repository  string         `json:"repository,omitzero"`
	Plugin      *PackagePlugin `json:"plugin,omitzero"`
	// Dependencies are other Packages, each written name@requirement.
	Dependencies []string `json:"dependencies,omitzero"`
	// Tools are programs that must be on PATH, each optionally written
	// name@requirement. They are checked, never installed.
	Tools []string `json:"tools,omitzero"`
	// Definitions, Policies and Assets are globs of files in the Package.
	Definitions []string        `json:"definitions,omitzero"`
	Policies    []string        `json:"policies,omitzero"`
	Assets      []string        `json:"assets,omitzero"`
	Objects     []PackageObject `json:"objects,omitzero"`
}

// PackagePlugin is the plugin of a Package.
type PackagePlugin struct {
	Type        string   `json:"type,omitzero"`
	Entry       string   `json:"entry,omitzero"`
	Protocol    string   `json:"protocol,omitzero"`
	Roles       Roles    `json:"roles,omitzero"`
	Permissions []string `json:"permissions,omitzero"`
}

// Roles are what a plugin takes part in: the kinds it owns, whether it runs
// Actions, the kinds it reconciles, and the event sources it provides.
type Roles struct {
	Kinds       []string `json:"kinds,omitzero"`
	Actions     bool     `json:"actions,omitzero"`
	Controllers []string `json:"controllers,omitzero"`
	Sources     []string `json:"sources,omitzero"`
}

// PackageObject is a built-in object the kernel creates when the Package is
// installed, in the listed profiles or, without any, in every profile.
type PackageObject struct {
	Path     string    `json:"path"`
	Profiles []Profile `json:"profiles,omitzero"`
}
