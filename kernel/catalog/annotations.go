package catalog

import (
	"encoding/json/jsontext"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/yamlval"
)

// schemaRole says what a schema of a Definition describes.
type schemaRole int

// The roles of the schemas of a Definition.
const (
	roleSpec schemaRole = iota
	roleStatus
	roleInputs
	roleOutputs
	roleEvent
)

// written is a compiled schema of a Definition and where it is written.
type written struct {
	ptr    string
	schema *schema.Schema
	role   schemaRole
}

// The keywords that up1x adds to JSON Schema.
const (
	// KeywordRef marks a field that refers to an object: {kind: <group>/<Kind>}
	// for an object of a kind, or {interface: <group>/v<N>, many: <bool>}
	// for a slot, an object of any kind that implements the Interface.
	KeywordRef = "x-up1x-ref"
	// KeywordSensitive marks a field whose value is a reference to a Secret
	// in a spec, and is kept as a Secret in outputs and inputs.
	KeywordSensitive = "x-up1x-sensitive"
	// KeywordArgs marks the input of an action that takes the arguments
	// after -- on the command line.
	KeywordArgs = "x-up1x-args"
	// KeywordPrivilegeScope marks the reference to the object where an
	// action of the kind raises its privileges.
	KeywordPrivilegeScope = "x-up1x-privilege-scope"
	// KeywordPrivilegeSecret marks the reference to the Secret that holds
	// the password to raise privileges with.
	KeywordPrivilegeSecret = "x-up1x-privilege-secret"
	// KeywordPrivilegeNopasswd marks a boolean field whose value true, in
	// the object where an action raises its privileges, says that raising
	// them there takes no password.
	KeywordPrivilegeNopasswd = "x-up1x-privilege-nopasswd"
	// KeywordCallerDir names the value of a field of the spec with which an object
	// has the Runs of its actions carry the folder that they are asked for from.
	KeywordCallerDir = "x-up1x-caller-dir"
	// KeywordTypeFrom names, for an output of an action, the input in which the
	// caller writes the type of that output: the name of a JSON type, or a JSON Schema.
	// Without the input, the action does not give the output.
	KeywordTypeFrom = "x-up1x-type-from"
	// KeywordTemplate set to false marks a field of the spec whose strings
	// the kernel keeps as they are written: their ${...} are for the plugin
	// that owns the kind, which checks and evaluates them.
	KeywordTemplate = "x-up1x-template"
)

// unplaced is the problem of a keyword of up1x, named by its %s, that is
// written where it would not apply to every value of a field, so that the
// kernel would not see it.
const unplaced = "%s applies to every value of a field, so it is written in the schema of the field or in one that the field reaches through $ref or allOf; never under anyOf, oneOf, not, if, then, else, dependentSchemas, contains, propertyNames, unevaluatedItems or unevaluatedProperties, or in a $defs entry that only those reach"

// refShape is how x-up1x-ref is written.
const refShape = "x-up1x-ref is {kind: <group>/<Kind>} or {interface: <group>/v<N>, many: true|false}"

// annotations checks the keywords that up1x adds in the schemas of the
// kind k: x-up1x-ref names an installed kind or Interface; the other ones
// are true or false; x-up1x-privilege-scope marks a reference and
// x-up1x-privilege-secret a reference to a Secret; x-up1x-privilege-nopasswd
// marks a boolean field; x-up1x-caller-dir names a value of its field; x-up1x-type-from marks an output of
// an action and names an input of it; and x-up1x-args marks at
// most one input of an action, which is an array of strings.
func (in *installer) annotations(k *Kind) {
	for _, w := range k.schemas {
		at := func(ptr string) yamlval.Position { return k.Definition.Position(w.ptr + ptr) }
		for _, u := range w.schema.Uses(KeywordRef) {
			if !w.schema.Placed(parent(u.Pointer)) {
				in.errs.Add(at(u.Pointer), fmt.Sprintf(unplaced, KeywordRef))
				continue
			}
			if msg := in.refProblem(u.Value); msg != "" {
				in.errs.Add(at(u.Pointer), msg)
			}
		}
		for _, u := range w.schema.Uses("default") {
			if len(expr.ReservedKeys(u.Value, "")) > 0 {
				in.errs.Add(at(u.Pointer), fmt.Sprintf("a default never has a member named %s, which the kernel keeps for values not known yet", expr.UnknownKey))
			}
		}
		for _, kw := range []string{KeywordSensitive, KeywordArgs, KeywordPrivilegeScope, KeywordPrivilegeSecret, KeywordPrivilegeNopasswd} {
			in.flags(w, kw, at)
		}
		if w.role == roleInputs {
			in.args(w, at)
		}
		in.templates(w, at)
		in.callerDirs(w, at)
		in.typesFrom(k, w, at)
	}
}

// typesFrom checks each use of x-up1x-type-from in the schema w of the kind k: it marks
// an output, at the top of the outputs of an action, and names an input of that action.
func (in *installer) typesFrom(k *Kind, w written, at func(string) yamlval.Position) {
	uses := w.schema.Uses(KeywordTypeFrom)
	if len(uses) == 0 {
		return
	}
	action := ""
	for i, a := range k.Spec.Actions {
		if w.ptr == fmt.Sprintf("/spec/actions/%d/outputs", i) {
			action = a.Name
		}
	}
	outputs := map[string]bool{}
	for _, name := range w.schema.Root().Properties() {
		for _, p := range w.schema.Root().Property(name).Pointers() {
			outputs[p] = true
		}
	}
	for _, u := range uses {
		input, _ := u.Value.(string)
		s := k.Inputs(action)
		switch {
		case action == "":
			in.errs.Add(at(u.Pointer), KeywordTypeFrom+" marks an output of an action, in the schema of its outputs")
		case !outputs[parent(u.Pointer)]:
			in.errs.Add(at(u.Pointer), KeywordTypeFrom+" marks an output at the top of the outputs of the action, not a field inside one")
		case s == nil || !slices.Contains(s.Root().Properties(), input):
			in.errs.Add(at(u.Pointer), fmt.Sprintf("%s names the input of action %s in which the caller writes the type of the output; it has no input %v", KeywordTypeFrom, action, u.Value))
		}
	}
}

// callerDirs checks each use of x-up1x-caller-dir in the schema w: it is a text that a
// field of the spec may hold, written where it applies to every value of the field.
func (in *installer) callerDirs(w written, at func(string) yamlval.Position) {
	for _, u := range w.schema.Uses(KeywordCallerDir) {
		value, _ := u.Value.(string)
		n := w.schema.At(parent(u.Pointer))
		values, limited := n.Enum()
		types, typed := n.Types()
		switch {
		case value == "":
			in.errs.Add(at(u.Pointer), KeywordCallerDir+" is the text that asks for the folder, such as caller")
		case w.role != roleSpec:
			in.errs.Add(at(u.Pointer), KeywordCallerDir+" marks a field of the spec, in the schema of the spec")
		case !w.schema.Placed(parent(u.Pointer)):
			in.errs.Add(at(u.Pointer), fmt.Sprintf(unplaced, KeywordCallerDir))
		case limited && !slices.Contains(values, any(value)), typed && !slices.Contains(types, "string"):
			in.errs.Add(at(u.Pointer), fmt.Sprintf("%s is %s, which the field never holds", KeywordCallerDir, value))
		}
	}
}

// templates checks each use of x-up1x-template in the schema w: it is true
// or false, and false is written in the spec schema where it applies to
// every value of a field.
func (in *installer) templates(w written, at func(string) yamlval.Position) {
	for _, u := range w.schema.Uses(KeywordTemplate) {
		on, ok := u.Value.(bool)
		switch {
		case !ok:
			in.errs.Add(at(u.Pointer), KeywordTemplate+" is true or false")
		case on:
		case w.role != roleSpec:
			in.errs.Add(at(u.Pointer), KeywordTemplate+" marks a field of the spec, in the schema of the spec")
		case !w.schema.Placed(parent(u.Pointer)):
			in.errs.Add(at(u.Pointer), fmt.Sprintf(unplaced, KeywordTemplate))
		}
	}
}

// PlainFields returns the JSON Pointers within v, a value that n
// describes, of the fields that n marks x-up1x-template: false, whose
// strings are text to the kernel.
func PlainFields(n schema.Node, v any) []string {
	var out []string
	walk(n, v, "", func(n schema.Node, _ any, ptr string) bool {
		plain := slices.Contains(n.Keyword(KeywordTemplate), any(false))
		if plain {
			out = append(out, ptr)
		}
		return !plain
	})
	return out
}

// walk calls visit for v, a value at the JSON Pointer ptr that n describes, and while
// visit returns true, for each value in it.
func walk(n schema.Node, v any, ptr string, visit func(n schema.Node, v any, ptr string) bool) {
	if !visit(n, v, ptr) {
		return
	}
	switch x := v.(type) {
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(x)) {
			walk(n.Property(k), x[k], string(jsontext.Pointer(ptr).AppendToken(k)), visit)
		}
	case []any:
		for i, e := range x {
			walk(n.Item(i), e, ptr+"/"+strconv.Itoa(i), visit)
		}
	}
}

// flags checks each use of the flag kw in the schema w: it is true or
// false, and where it is true it is placed where the kernel sees it and
// marks what it is meant for.
func (in *installer) flags(w written, kw string, at func(string) yamlval.Position) {
	for _, u := range w.schema.Uses(kw) {
		on, ok := u.Value.(bool)
		switch {
		case !ok:
			in.errs.Add(at(u.Pointer), kw+" is true or false")
		case !on:
		case kw != KeywordArgs && !w.schema.Placed(parent(u.Pointer)):
			in.errs.Add(at(u.Pointer), fmt.Sprintf(unplaced, kw))
		default:
			if msg := flagProblem(w, kw, parent(u.Pointer)); msg != "" {
				in.errs.Add(at(u.Pointer), msg)
			}
		}
	}
}

// flagProblem returns what is wrong with the flag kw set on the schema at
// ptr of w, or "".
func flagProblem(w written, kw, ptr string) string {
	refs := w.schema.At(ptr).Keyword(KeywordRef)
	switch kw {
	case KeywordSensitive:
		if w.role == roleSpec && !slices.ContainsFunc(refs, isSecretRef) {
			return kw + " marks a field of the spec whose value refers to the key of a Secret, so the field has x-up1x-ref: {kind: " + kinds.Group + "/" + kinds.Secret + "} as well"
		}
	case KeywordPrivilegeScope:
		if len(refs) == 0 {
			return kw + " marks a field that refers to an object, which has x-up1x-ref"
		}
	case KeywordPrivilegeSecret:
		if !slices.ContainsFunc(refs, isSecretRef) {
			return kw + " marks a reference to a Secret, a field with x-up1x-ref: {kind: " + kinds.Group + "/" + kinds.Secret + "}"
		}
	case KeywordPrivilegeNopasswd:
		ts, typed := w.schema.At(ptr).Types()
		if w.role != roleSpec || !typed || !slices.Equal(ts, []string{"boolean"}) {
			return kw + " marks a field of the spec of type boolean, and only that type"
		}
	case KeywordArgs:
		if w.role != roleInputs {
			return kw + " marks an input of an action, in the schema of its inputs"
		}
	}
	return ""
}

// isSecretRef reports whether the value of x-up1x-ref refers to a Secret.
func isSecretRef(ref any) bool {
	m, _ := ref.(map[string]any)
	return m["kind"] == kinds.Group+"/"+kinds.Secret
}

// parent returns the JSON Pointer ptr without its last token.
func parent(ptr string) string {
	return ptr[:strings.LastIndex(ptr, "/")]
}

// args checks x-up1x-args in the schema w of the inputs of an action: it
// marks at most one input, at the top of the inputs, and that input is an
// array of strings.
func (in *installer) args(w written, at func(string) yamlval.Position) {
	root := w.schema.Root()
	var marked []string
	inputs := map[string]bool{}
	for _, name := range root.Properties() {
		n := root.Property(name)
		if !n.Flag(KeywordArgs) {
			continue
		}
		marked = append(marked, name)
		for _, p := range n.Pointers() {
			inputs[p] = true
		}
		if !stringArray(n) {
			in.errs.Add(at(n.Pointer()), fmt.Sprintf("input %s takes the arguments after --, so it is an array of strings: type array with items of type string", name))
		}
	}
	if len(marked) > 1 {
		in.errs.Add(at(""), fmt.Sprintf("x-up1x-args marks at most one input of an action; here it marks %s", strings.Join(marked, ", ")))
	}
	for _, u := range w.schema.Uses(KeywordArgs) {
		if on, _ := u.Value.(bool); on && !inputs[parent(u.Pointer)] {
			in.errs.Add(at(u.Pointer), "x-up1x-args marks an input at the top of the inputs of the action, not a field inside one")
		}
	}
}

// stringArray reports whether n describes an array of strings.
func stringArray(n schema.Node) bool {
	ts, typed := n.Types()
	if !typed || !slices.Equal(ts, []string{"array"}) {
		return false
	}
	items, ok := n.Items()
	if !ok {
		return false
	}
	its, typed := items.Types()
	return typed && slices.Equal(its, []string{"string"})
}

// refProblem returns what is wrong with v, the value of x-up1x-ref, or "".
func (in *installer) refProblem(v any) string {
	m, ok := v.(map[string]any)
	if !ok {
		return refShape
	}
	for _, key := range sortedKeys(m) {
		if key != "kind" && key != "interface" && key != "many" {
			return fmt.Sprintf("%s; %q is not one of its members", refShape, key)
		}
	}
	kind, hasKind := m["kind"]
	iface, hasInterface := m["interface"]
	if hasKind == hasInterface {
		return refShape + "; write exactly one of kind and interface"
	}
	if hasKind {
		if _, ok := m["many"]; ok {
			return "many goes with interface only; a field that refers to several objects of a kind is an array whose items have x-up1x-ref"
		}
		name, ok := kind.(string)
		if !ok || !strings.Contains(name, "/") {
			return refShape
		}
		k, err := in.c.Kind(name)
		if in.elsewhere(err) {
			return ""
		}
		if err != nil {
			return "x-up1x-ref: " + err.Error()
		}
		if k.Abstract() {
			return fmt.Sprintf("x-up1x-ref: %s is an Interface; refer to it as interface: %s", name, k.APIVersion())
		}
		return ""
	}
	if many, ok := m["many"]; ok {
		if _, isBool := many.(bool); !isBool {
			return "many is true or false"
		}
	}
	name, ok := iface.(string)
	if !ok {
		return refShape
	}
	if _, err := in.c.Interface(name); err != nil && !in.elsewhere(err) {
		return "x-up1x-ref: " + err.Error()
	}
	return ""
}
