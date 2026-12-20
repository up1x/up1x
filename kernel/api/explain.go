package api

import (
	"context"
	"strings"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/value"
	"github.com/up1x/up1x/spec"
)

// ExplainParams are the params of api/explain.
type ExplainParams struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	// Field, when set, is the path of one field to explain, such as
	// spec.host. The elements of an array are passed through.
	Field string `json:"field,omitzero"`
}

// Explanation is the result of api/explain: the kind with its schemas, as
// api/schema gives them, its actions, lifecycle, Interfaces and events, or
// only the kind and the schema of the one field that was asked for.
type Explanation struct {
	APIVersion string      `json:"apiVersion"`
	Names      kinds.Names `json:"names"`
	Origin     string      `json:"origin"`
	// Package is the name of the Package that brings the kind.
	Package       string `json:"package,omitzero"`
	Abstract      bool   `json:"abstract,omitzero"`
	Shorthand     string `json:"shorthand,omitzero"`
	DefaultAction string `json:"defaultAction,omitzero"`

	Schema *Schema `json:"schema,omitzero"`
	// Field and FieldSchema are the field asked for and its schema, with
	// what $ref and allOf add to it, or the anyOf of its schemas when the
	// branches of a schema above it describe it in more than one way.
	Field       string         `json:"field,omitzero"`
	FieldSchema map[string]any `json:"fieldSchema,omitzero"`

	Actions   []ActionInfo    `json:"actions,omitzero"`
	Lifecycle kinds.Lifecycle `json:"lifecycle,omitzero"`
	// Implements are the Interfaces the kind implements, as <group>/v<N>.
	Implements []string      `json:"implements,omitzero"`
	Events     []kinds.Event `json:"events,omitzero"`
}

// ActionInfo describes an action of a kind.
type ActionInfo struct {
	Name        string `json:"name"`
	Description string `json:"description,omitzero"`
	// Traits are the heaviest traits the action may have for an object of
	// the kind, as in the install table.
	Traits kinds.Traits `json:"traits"`
	// Inputs is the JSON Schema of the inputs. InputsFrom is, instead, the
	// field of the spec of each object that holds it.
	Inputs       map[string]any `json:"inputs,omitzero"`
	InputsFrom   string         `json:"inputsFrom,omitzero"`
	Outputs      map[string]any `json:"outputs,omitzero"`
	Orchestrates bool           `json:"orchestrates,omitzero"`
	Agentic      bool           `json:"agentic,omitzero"`
}

func (s *Server) explain(ctx context.Context, p ExplainParams) (Explanation, error) {
	in, err := s.installed()
	if err != nil {
		return Explanation{}, err
	}
	k, err := in.Catalog.ForObject(p.APIVersion, p.Kind)
	if err != nil {
		return Explanation{}, jsonrpc.NewError(jsonrpc.CodeNotFound, "NotFound", err.Error())
	}
	info := kindInfo(k)
	out := Explanation{APIVersion: info.APIVersion, Names: info.Names, Origin: info.Origin}
	if p.Field != "" {
		out.Field = p.Field
		out.FieldSchema, err = fieldSchema(k, p.Field)
		return out, err
	}
	doc, err := s.schema(ctx, SchemaParams{APIVersion: p.APIVersion, Kind: p.Kind})
	if err != nil {
		return Explanation{}, err
	}
	out.Abstract, out.Shorthand, out.DefaultAction = info.Abstract, info.Shorthand, info.DefaultAction
	out.Schema = &doc
	if k.Package != nil {
		out.Package = k.Package.Name()
	}
	if k.Spec == nil {
		return out, nil
	}
	out.Lifecycle, out.Events = k.Lifecycle(), k.Spec.Events
	for _, i := range k.Spec.Implements {
		out.Implements = append(out.Implements, i.Interface)
	}
	for _, a := range k.Spec.Actions {
		var base kinds.Traits
		if a.Traits != nil {
			base = *a.Traits
		}
		ai := ActionInfo{
			Name: a.Name, Description: a.Description, Traits: k.MostTraits(a.Name, base),
			Inputs: a.Inputs, Outputs: a.Outputs, Orchestrates: a.Orchestrates, Agentic: k.Agentic(a.Name),
		}
		if a.InputsFrom != nil {
			ai.InputsFrom = a.InputsFrom.Path
		}
		out.Actions = append(out.Actions, ai)
	}
	return out, nil
}

// fieldSchema returns the schema of the field of the objects of k at path.
func fieldSchema(k *catalog.Kind, path string) (map[string]any, error) {
	parts := strings.Split(path, ".")
	unknown := func(n int) error {
		return jsonrpc.NewError(jsonrpc.CodeNotFound, "NotFound", k.Name()+" has no field "+strings.Join(parts[:n], "."))
	}
	doc, whole, err := partSchema(k, parts[0])
	if err != nil {
		return nil, err
	}
	if doc == nil {
		return nil, unknown(1)
	}
	compiled, err := schema.Compile(doc)
	if err != nil {
		return nil, err
	}
	nodes := []schema.Node{compiled.Root()}
	for i, name := range parts {
		if i == 0 && !whole {
			continue
		}
		if nodes = members(nodes, name); len(nodes) == 0 {
			return nil, unknown(i + 1)
		}
	}
	if len(nodes) == 1 {
		return nodes[0].Keywords(), nil
	}
	cases := make([]any, len(nodes))
	for i, n := range nodes {
		cases[i] = n.Keywords()
	}
	return map[string]any{"anyOf": cases}, nil
}

// members returns the Nodes of the member name of the values that nodes
// describe. Where no schema that always applies has it, it is looked for in
// the branches of the schemas and in the elements of arrays.
func members(nodes []schema.Node, name string) []schema.Node {
	var out []schema.Node
	seen := map[string]bool{}
	add := func(n schema.Node) bool {
		m := n.Property(name)
		if !m.Known() || m.Never() {
			return false
		}
		if !seen[m.Pointer()] {
			seen[m.Pointer()] = true
			out = append(out, m)
		}
		return true
	}
	for _, n := range nodes {
		if add(n) {
			continue
		}
		for _, v := range n.Variants()[1:] {
			add(v)
		}
	}
	return out
}

// partSchema returns the schema that describes part, spec or status, of the
// objects of k, or nil when none does. whole reports the schema of the whole
// object instead, which the kernel has for the kinds it alone writes.
func partSchema(k *catalog.Kind, part string) (doc any, whole bool, err error) {
	if part != "spec" && part != SubStatus {
		return nil, false, nil
	}
	if k.Spec == nil {
		b, err := spec.KindSchema(k.Names.Kind)
		if err != nil {
			return nil, false, err
		}
		switch k.Names.Kind {
		case kinds.Run, kinds.Input, kinds.Plugin:
			whole = true
		default:
			if part == SubStatus {
				return nil, false, nil
			}
		}
		doc, err = value.Decode(b)
		return doc, whole, err
	}
	for _, v := range k.Spec.Versions {
		if v.Name != k.Version {
			continue
		}
		if part == "spec" && v.Schema.Spec != nil {
			return v.Schema.Spec, false, nil
		}
		if part == SubStatus && v.Schema.Status != nil {
			return v.Schema.Status, false, nil
		}
	}
	return nil, false, nil
}
