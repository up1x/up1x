package catalog

import (
	"cmp"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/manifest"
	"github.com/up1x/up1x/kernel/packages"
	"github.com/up1x/up1x/kernel/schema"
)

// PackageSchema returns one JSON Schema for each document of the Package file and of the
// files of its definitions: the short form, a manifest of a Package, or a Definition. It is
// for editors, as FilesSchema is: a step offers the actions of its target and checks what it
// gives them, for the kinds of the catalog. builtIn are the objects that the Packages bring,
// which a target offers by name. A kind that is not installed yet is not checked.
func (c *Catalog) PackageSchema(builtIn []manifest.Manifest) (map[string]any, error) {
	project, err := kernelSpec(kinds.Project)
	if err != nil {
		return nil, err
	}
	pkg, err := kernelSpec(kinds.Package)
	if err != nil {
		return nil, err
	}
	def, err := kernelSpec(kinds.Definition)
	if err != nil {
		return nil, err
	}
	meta := member(project, "additionalProperties", "additionalProperties", "properties", "metadata")
	defs := map[string]any{
		kinds.Package:    pkg,
		kinds.Definition: def,
		"metadata":       manifestMeta(meta, nameSchema("The name of the Package.")),
		"definitionMetadata": manifestMeta(meta, map[string]any{
			"type": "string", "maxLength": 253, "pattern": `^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)+$`,
			"description": "The plural name of the kind, a dot and its group, such as lamps.lamp.example.com.",
		}),
		"template": templateSchema("A ${...} template over inputs, steps, self and project, whose value the input gets."),
	}

	// What the short form of a Definition leaves out follows from the rest.
	def["required"] = []any{"names"}
	fields := member(def, "properties")
	fields["schema"] = map[string]any{
		"type": "object", "description": "The JSON Schema of the spec, in place of versions: the kind then has the one version v1.",
	}
	def["not"] = map[string]any{"required": []any{"schema", "versions"}}
	for _, d := range []string{"action", "traits"} {
		// Not every editor knows the unevaluatedProperties where these are referred to.
		member(def, "$defs", d)["additionalProperties"] = false
	}
	step := member(def, "$defs", "step")
	step["required"] = []any{"target", "action"}
	delete(member(step, "properties"), "ask") // the steps of a kind do not ask yet
	completeSteps(step, member(def, "$defs", "stepItem"), c.stepRules(defs), slices.Concat(c.targets(builtIn), []any{"compose/", "${self.spec."}))

	manifestOf := manifestSchema(kinds.APIVersion, kinds.Definition, kinds.Definition)
	manifestOf["required"] = []any{"kind", "metadata", "spec"}
	member(manifestOf, "properties")["metadata"] = map[string]any{"$ref": "#/$defs/definitionMetadata"}
	return map[string]any{
		"$schema":     "https://json-schema.org/draft/2020-12/schema",
		"title":       "up1x Package file",
		"description": "A document of the file of a Package: the short form or a manifest of the Package, or a Definition.",
		"oneOf":       []any{shortPackageSchema(pkg), manifestSchema(kinds.APIVersion, kinds.Package, kinds.Package), manifestOf},
		"$defs":       defs,
	}, nil
}

// completeSteps makes step and item, the schemas of a step and of an item of a list of them,
// offer targets and hold each step against rules, those of stepRules.
func completeSteps(step, item map[string]any, rules, targets []any) {
	written, _ := step["allOf"].([]any)
	step["allOf"] = slices.Concat(written, rules)
	// Not every editor knows the unevaluatedProperties where it is referred to.
	step["additionalProperties"] = false
	member(step, "properties", "target")["examples"] = targets
	item["if"], item["then"], item["else"] = map[string]any{"required": []any{"parallel"}}, map[string]any{"maxProperties": 1}, item["allOf"].([]any)[0]
	delete(item, "allOf")
	// An editor offers in a new item only what is here, not what else leads to.
	maps.Copy(member(item, "properties"), member(step, "properties"))
}

// shortPackageSchema returns the schema of the short form of a Package whose spec pkg
// describes.
func shortPackageSchema(pkg map[string]any) map[string]any {
	head := map[string]any{"name": nameSchema("The name of the Package.")}
	root := map[string]any{"package": map[string]any{
		"type": "object", "description": "The Package: its name, its version and what it is.",
		"required": []any{"name", "version"}, "properties": head, "additionalProperties": false,
	}}
	for k, v := range member(pkg, "properties") {
		if slices.Contains(packages.HeadFields, k) {
			head[k] = v
		} else {
			root[k] = v
		}
	}
	return map[string]any{
		"title": "Short form", "type": "object",
		"required": []any{"package"}, "properties": root, "additionalProperties": false,
	}
}

// stepRules returns what the target and the action of a step say of the rest of it: a
// schema for each kind and action of the catalog. The schemas of the inputs go to defs.
func (c *Catalog) stepRules(defs map[string]any) []any {
	var rules []any
	var targets []string
	given := map[string][]string{}
	for _, k := range c.Kinds() {
		names := c.targetNames(k)
		if len(names) == 0 {
			continue
		}
		for i, n := range names {
			names[i] = regexp.QuoteMeta(n)
		}
		targets = append(targets, names...)
		var actions, inputs []any
		for i := range k.Spec.Actions {
			a := &k.Spec.Actions[i]
			text := k.actionText(a)
			actions = append(actions, map[string]any{"const": a.Name, "description": text})
			given[a.Name] = append(given[a.Name], k.Names.Kind+": "+text)
			rule := map[string]any{"properties": map[string]any{"with": map[string]any{"$ref": "#/$defs/" + k.withSchema(a, defs)}}}
			if required, _ := member(defs, k.withName(a))["required"].([]any); len(required) > 0 {
				rule["required"] = []any{"with"}
			}
			inputs = append(inputs, when("action", map[string]any{"const": a.Name}, rule))
		}
		rules = append(rules, when("target", map[string]any{"pattern": "^(" + strings.Join(names, "|") + ")/"}, map[string]any{
			"properties": map[string]any{"action": map[string]any{"anyOf": actions}}, "allOf": inputs,
		}))
	}
	// Only up1x knows the kind of a child, of the object that a field names and of a kind that
	// is not installed yet, so each action is offered there, and any other is taken.
	anyOf := []any{}
	for _, name := range sortedKeys(given) {
		anyOf = append(anyOf, map[string]any{"const": name, "description": strings.Join(given[name], "\n\n")})
	}
	other := map[string]any{"not": map[string]any{"pattern": "^(" + strings.Join(targets, "|") + ")/"}}
	return append(rules, when("target", other, map[string]any{
		"properties": map[string]any{"action": map[string]any{"anyOf": append(anyOf, map[string]any{"type": "string"})}},
	}))
}

// when returns the schema of an object for which then holds when is takes its field name.
func when(name string, is, then map[string]any) map[string]any {
	return map[string]any{"if": map[string]any{"required": []any{name}, "properties": map[string]any{name: is}}, "then": then}
}

// targetNames returns how the target of a step may write k before the name of an object, the
// shortest first: none for a kind that has no objects with actions.
func (c *Catalog) targetNames(k *Kind) []string {
	if k.Origin != kinds.OriginPackage || k.Abstract() || len(k.Spec.Actions) == 0 {
		return nil
	}
	names := []string{k.Singular() + "." + k.Group}
	// compose/ is for the children of the kind that has the step.
	if only, err := c.Referred(k.Singular()); err == nil && only == k && k.Singular() != "compose" {
		names = slices.Insert(names, 0, k.Singular())
	}
	return names
}

// targets returns what an editor offers as the target of a step: the objects builtIn, then
// how each of the other forms begins.
func (c *Catalog) targets(builtIn []manifest.Manifest) []any {
	var named, begun []any
	for _, m := range builtIn {
		if k, err := c.ForObject(m.Object.APIVersion, m.Object.Kind); err == nil {
			if names := c.targetNames(k); len(names) > 0 {
				named = append(named, names[0]+"/"+m.Object.Metadata.Name)
			}
		}
	}
	for _, k := range c.Kinds() {
		if names := c.targetNames(k); len(names) > 0 {
			begun = append(begun, names[0]+"/")
		}
	}
	return slices.Concat(named, begun)
}

// withName returns the name of the definition of the schema of the inputs of a.
func (k *Kind) withName(a *kinds.Action) string {
	return k.Group + "." + k.Names.Kind + "." + a.Name
}

// withSchema adds to defs the schema of what a step gives the action a of k, and returns its
// name.
func (k *Kind) withSchema(a *kinds.Action, defs map[string]any) string {
	name := k.withName(a)
	out := map[string]any{"type": "object"}
	if a.Inputs != nil {
		// A step gives a sensitive input as a reference to a Secret, whatever its schema says. A
		// schema that does not compile without the sensitive ones leaves the inputs unchecked.
		open, _ := withoutSensitive(a.Inputs).(map[string]any)
		if s, err := schema.Compile(open); err == nil {
			out, _ = s.Embed("/$defs/"+name, "/$defs/template").(map[string]any)
		}
	} else if a.InputsFrom == nil {
		out["additionalProperties"] = false
	}
	out["title"] = k.Names.Kind + " " + a.Name
	out["description"] = "The inputs of " + a.Name + " of " + k.Names.Kind + ". Values may hold ${...} expressions over inputs, steps, self and project."
	defs[name] = out
	return name
}

// withoutSensitive returns the schema v with only the description of each schema in it that
// is marked KeywordSensitive.
func withoutSensitive(v any) any {
	switch x := v.(type) {
	case map[string]any:
		if x[KeywordSensitive] == true {
			out := map[string]any{}
			if d, ok := x["description"]; ok {
				out["description"] = d
			}
			return out
		}
		out := make(map[string]any, len(x))
		for name, item := range x {
			out[name] = withoutSensitive(item)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = withoutSensitive(item)
		}
		return out
	}
	return v
}

// actionText says what the action a of k does and what a later step reads of it.
func (k *Kind) actionText(a *kinds.Action) string {
	typed := k.TypedOutputs(a.Name)
	var given []string
	outputs := root(k.Outputs(a.Name))
	for _, name := range outputs.Properties() {
		text := name
		if input, ok := typed[name]; ok {
			text += " (of the type in " + input + ")"
		} else if ts, ok := outputs.Property(name).Types(); ok {
			text += " (" + strings.Join(ts, " or ") + ")"
		}
		given = append(given, text)
	}
	text := cmp.Or(a.Description, fmt.Sprintf("The action %s of %s.", a.Name, k.Names.Kind))
	if len(given) > 0 {
		text += " Gives " + strings.Join(given, ", ") + "."
	}
	return text
}
