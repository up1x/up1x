package kinds

import (
	"cmp"
	"strings"
)

// DefinitionSpec declares a kind: its names, owner, schema, Actions and,
// for a Composition, its children. An Interface is a Definition with
// Abstract set.
type DefinitionSpec struct {
	Group string `json:"group"`
	Names Names  `json:"names"`
	// Shorthand is the root key that holds objects of this kind in the short
	// form of a workspace file.
	Shorthand     string       `json:"shorthand,omitzero"`
	Owner         Owner        `json:"owner,omitzero"`
	Abstract      bool         `json:"abstract,omitzero"`
	Implements    []Implements `json:"implements,omitzero"`
	DefaultAction string       `json:"defaultAction,omitzero"`
	Lifecycle     Lifecycle    `json:"lifecycle,omitzero"`
	Versions      []Version    `json:"versions"`
	Actions       []Action     `json:"actions,omitzero"`
	Events        []Event      `json:"events,omitzero"`
	// Compose lists the children of a Composition.
	Compose       []Child        `json:"compose,omitzero"`
	ComposeStatus *ComposeStatus `json:"composeStatus,omitzero"`
}

// Names are the names of a kind.
type Names struct {
	Kind       string   `json:"kind"`
	Plural     string   `json:"plural"`
	Singular   string   `json:"singular,omitzero"`
	ShortNames []string `json:"shortNames,omitzero"`
	Categories []string `json:"categories,omitzero"`
}

// AsSingular returns the singular name of the kind, as a reference <kind>/<name> and a key
// of refs write it, such as host in host/local: the one written, or the Kind in lowercase.
func (n Names) AsSingular() string {
	return cmp.Or(n.Singular, strings.ToLower(n.Kind))
}

// Owner says who writes the status of a kind and runs its Actions: a
// plugin, the Composition engine, or, for a data kind, the kernel. Exactly
// one is set.
type Owner struct {
	Plugin  string `json:"plugin,omitzero"`
	Compose bool   `json:"compose,omitzero"`
	Data    bool   `json:"data,omitzero"`
}

// Implements declares that a kind implements an Interface.
type Implements struct {
	// Interface is <group>/v<major> of the Interface.
	Interface string `json:"interface"`
	// Map sets Interface fields from CEL expressions over the implementor.
	Map map[string]string `json:"map,omitzero"`
	// Actions maps Interface Action names to the implementor's Actions.
	Actions map[string]string `json:"actions,omitzero"`
}

// Lifecycle names the Actions the kernel runs to converge, delete and adopt
// an object.
type Lifecycle struct {
	Converge string `json:"converge,omitzero"`
	Delete   string `json:"delete,omitzero"`
	Adopt    string `json:"adopt,omitzero"`
}

// Version is a version of a kind and its schema.
type Version struct {
	Name       string   `json:"name"`
	Served     bool     `json:"served,omitzero"`
	Storage    bool     `json:"storage,omitzero"`
	Deprecated bool     `json:"deprecated,omitzero"`
	Schema     Schema   `json:"schema,omitzero"`
	Columns    []Column `json:"columns,omitzero"`
}

// Schema holds the JSON Schemas of the spec and the status of a kind.
type Schema struct {
	Spec   map[string]any `json:"spec,omitzero"`
	Status map[string]any `json:"status,omitzero"`
}

// Column is a column of the table that lists objects of a kind.
type Column struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// Event declares an event type that objects of a kind emit.
type Event struct {
	Type   string         `json:"type"`
	Schema map[string]any `json:"schema,omitzero"`
}

// Child is a child of a Composition.
type Child struct {
	ID       string   `json:"id"`
	Template Template `json:"template"`
}

// Template is the object a Composition renders for a child. APIVersion and
// Kind are literal.
type Template struct {
	APIVersion string        `json:"apiVersion"`
	Kind       string        `json:"kind"`
	Metadata   *TemplateMeta `json:"metadata,omitzero"`
	// Spec may hold ${...} expressions.
	Spec map[string]any `json:"spec,omitzero"`
}

// TemplateMeta is the metadata a template may set. Without a name the
// child is named <parent>-<id>.
type TemplateMeta struct {
	Name   string            `json:"name,omitzero"`
	Labels map[string]string `json:"labels,omitzero"`
}

// ComposeStatus derives the status of a Composition from its children.
type ComposeStatus struct {
	// Ready is a CEL expression; without it the parent is ready when every
	// child is.
	Ready string `json:"ready,omitzero"`
	// Outputs maps output names to ${...} expressions over the children.
	Outputs map[string]any `json:"outputs,omitzero"`
}

// Origin says where a Definition comes from.
type Origin string

// Origins.
const (
	OriginKernel  Origin = "Kernel"
	OriginPackage Origin = "Package"
)

// DefinitionStatus is written by the kernel.
type DefinitionStatus struct {
	Origin Origin `json:"origin,omitzero"`
}
