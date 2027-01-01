package catalog

import (
	"fmt"
	"maps"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/manifest"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/value"
	"github.com/up1x/up1x/kernel/workspace"
	"github.com/up1x/up1x/spec"
)

// fileKinds are the kernel kinds that the files of a workspace declare,
// besides the Project.
var fileKinds = []string{kinds.Secret, kinds.Overlay, kinds.Policy, kinds.Role, kinds.RoleBinding}

// labelPattern is the pattern of the name of an object.
const labelPattern = "^[a-z0-9]([-a-z0-9]*[a-z0-9])?$"

// FilesSchema returns one JSON Schema for each document of the files of a
// workspace: the short form, or a manifest of a kind that a file may declare.
// It is for editors: it accepts what the kernel accepts and rejects unknown
// fields, but the kernel checks more. Where the spec of an object holds steps, they are as
// in PackageSchema, which says what builtIn are.
func (c *Catalog) FilesSchema(builtIn []manifest.Manifest) (map[string]any, error) {
	project, err := kernelSpec(kinds.Project)
	if err != nil {
		return nil, err
	}
	// The generic objects under a shorthand key give way to those of the
	// installed kinds.
	generic := member(project, "additionalProperties")
	itemMeta := member(generic, "additionalProperties", "properties", "metadata")
	defs := map[string]any{
		"metadata": manifestMeta(itemMeta, nameSchema("The name of the object.")),
		"template": templateSchema("A ${...} template, whose value the object gets."),
	}
	project["additionalProperties"] = false
	fields := maps.Clone(member(project, "properties"))
	project["properties"] = fields
	defs[kinds.Project] = project
	documents := []any{nil, manifestSchema(kinds.APIVersion, kinds.Project, kinds.Project)}
	for _, kind := range fileKinds {
		if defs[kind], err = kernelSpec(kind); err != nil {
			return nil, err
		}
		documents = append(documents, manifestSchema(kinds.APIVersion, kind, kind))
	}
	var rules []any
	for _, k := range c.Kinds() {
		if k.Schema == nil || k.Abstract() {
			continue
		}
		// A group has no character that a JSON Pointer or a URI escapes.
		def := k.Group + "." + k.Names.Kind
		s := k.Schema.Embed("/$defs/"+def, "/$defs/template")
		defs[def] = s
		if step, item := stepsIn(s); step != nil {
			if rules == nil {
				rules = c.stepRules(defs)
			}
			step["anyOf"] = []any{map[string]any{"required": []any{"ask"}}, map[string]any{"required": []any{"target", "action"}}}
			completeSteps(step, item, rules, c.targets(builtIn))
		}
		documents = append(documents, manifestSchema(k.APIVersion(), k.Names.Kind, def))
		if k.Shorthand == "" {
			continue
		}
		objs := maps.Clone(generic)
		objs["description"] = "Objects of the kind " + k.Name() + ", by name."
		objs["additionalProperties"] = itemSchema(s, itemMeta)
		fields[k.Shorthand] = objs
	}
	documents[0] = shortFormSchema(fields)
	return map[string]any{
		"$schema":     "https://json-schema.org/draft/2020-12/schema",
		"title":       "up1x workspace file",
		"description": "A document of a file of a workspace: the short form, or a manifest of an installed kind.",
		"oneOf":       documents,
		"$defs":       defs,
	}, nil
}

// stepsIn returns the schemas of a step and of an item of a list of them in s, the schema of the
// spec of a kind whose objects hold steps, as Embed gives it, or nil.
func stepsIn(s any) (step, item map[string]any) {
	doc, _ := s.(map[string]any)
	defs := member(doc, "$defs")
	return member(defs, kinds.StepDefPrefix+"step"), member(defs, kinds.StepDefPrefix+"stepItem")
}

// manifestMeta returns the schema of the metadata of a manifest: itemMeta, that of an object
// of the short form, with its name and its namespace.
func manifestMeta(itemMeta, name map[string]any) map[string]any {
	return merged(itemMeta, map[string]any{
		"required": []any{"name"},
		"properties": merged(member(itemMeta, "properties"), map[string]any{
			"name":      name,
			"namespace": map[string]any{"const": object.DefaultNamespace, "description": "The namespace of the object."},
		}),
	})
}

func templateSchema(description string) map[string]any {
	return map[string]any{"type": "string", "pattern": `\$\{`, "description": description}
}

// kernelSpec returns the schema of the spec of a kernel kind for the
// definition named kind.
func kernelSpec(kind string) (map[string]any, error) {
	b, err := spec.KindSchema(kind)
	if err != nil {
		return nil, err
	}
	doc, err := value.Decode(b)
	if err != nil {
		return nil, fmt.Errorf("schema of kind %s: %w", kind, err)
	}
	s, err := schema.Compile(doc)
	if err != nil {
		return nil, fmt.Errorf("schema of kind %s: %w", kind, err)
	}
	m, _ := s.Embed("/$defs/"+kind, "").(map[string]any)
	return m, nil
}

// itemSchema returns the schema of an object written under a shorthand key:
// spec, with its metadata among its fields.
func itemSchema(spec any, meta map[string]any) any {
	s, ok := spec.(map[string]any)
	if !ok {
		return spec
	}
	return merged(s, map[string]any{
		"properties": merged(member(s, "properties"), map[string]any{"metadata": meta}),
	})
}

// manifestSchema returns the schema of a manifest of kind, whose spec the
// definition named def describes.
func manifestSchema(apiVersion, kind, def string) map[string]any {
	return map[string]any{
		"title":    kind,
		"type":     "object",
		"required": []any{"apiVersion", "kind", "metadata"},
		"properties": map[string]any{
			"apiVersion": map[string]any{"const": apiVersion},
			"kind":       map[string]any{"const": kind},
			"metadata":   map[string]any{"$ref": "#/$defs/metadata"},
			"spec":       map[string]any{"$ref": "#/$defs/" + def},
		},
		"additionalProperties": false,
	}
}

// shortFormSchema returns the schema of the short form of a Project whose
// spec has fields.
func shortFormSchema(fields map[string]any) map[string]any {
	project := map[string]any{"name": nameSchema("The name of the Project.")}
	root := map[string]any{
		"up1x": map[string]any{"const": 1, "description": "The version of the format of this file."},
		"project": map[string]any{
			"type": "object", "description": "The Project of the workspace.",
			"required": []any{"name"}, "properties": project, "additionalProperties": false,
		},
	}
	for k, v := range fields {
		if workspace.IsProjectField(k) {
			project[k] = v
		} else {
			root[k] = v
		}
	}
	return map[string]any{
		"title":      "Short form",
		"type":       "object",
		"required":   []any{"up1x", "project"},
		"properties": root, "additionalProperties": false,
	}
}

func nameSchema(description string) map[string]any {
	return map[string]any{"type": "string", "maxLength": 63, "pattern": labelPattern, "description": description}
}

// member returns the object at path within m, or nil.
func member(m map[string]any, path ...string) map[string]any {
	for _, k := range path {
		m, _ = m[k].(map[string]any)
	}
	return m
}

// merged returns a copy of m with more added.
func merged(m, more map[string]any) map[string]any {
	out := make(map[string]any, len(m)+len(more))
	maps.Copy(out, m)
	maps.Copy(out, more)
	return out
}
