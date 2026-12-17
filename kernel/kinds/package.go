package kinds

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"strings"
)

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
	// Tools are programs that must be on PATH, each optionally with a
	// version requirement. They are checked, never installed.
	Tools []Tool `json:"tools,omitzero"`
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

// DefaultVersionArgs are the arguments a tool is run with to print its
// version when it names none.
var DefaultVersionArgs = []string{"--version"}

// Tool is a program that a Package needs on PATH, written name,
// name@requirement, or {name, version, versionArgs}.
type Tool struct {
	Name string `json:"name"`
	// Version is a version requirement in Cargo syntax. Empty means any
	// version: the program only has to be there.
	Version string `json:"version,omitzero"`
	// VersionArgs are the arguments the program prints its version with;
	// empty means DefaultVersionArgs.
	VersionArgs []string `json:"versionArgs,omitzero"`
}

// tool is the object form of a Tool.
type tool Tool

// UnmarshalJSONFrom decodes name, name@requirement or the object form.
func (t *Tool) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	switch k := dec.PeekKind(); k {
	case jsontext.KindString:
		tok, err := dec.ReadToken()
		if err != nil {
			return err
		}
		name, version, at := strings.Cut(tok.String(), "@")
		if at && version == "" {
			return fmt.Errorf("tool %q: no requirement after @", tok.String())
		}
		*t = Tool{Name: name, Version: version}
		return nil
	case jsontext.KindBeginObject:
		return jsonv2.UnmarshalDecode(dec, (*tool)(t))
	default:
		return fmt.Errorf("tool: JSON %v: want name, name@requirement or an object with name", k)
	}
}

// MarshalJSONTo encodes a tool without versionArgs in its short form and
// any other in its object form.
func (t Tool) MarshalJSONTo(enc *jsontext.Encoder) error {
	if len(t.VersionArgs) == 0 {
		return enc.WriteToken(jsontext.String(t.String()))
	}
	return jsonv2.MarshalEncode(enc, tool(t))
}

// Args returns the arguments the program prints its version with.
func (t Tool) Args() []string {
	if len(t.VersionArgs) == 0 {
		return DefaultVersionArgs
	}
	return t.VersionArgs
}

// String returns the tool as name or name@requirement.
func (t Tool) String() string {
	if t.Version == "" {
		return t.Name
	}
	return t.Name + "@" + t.Version
}
