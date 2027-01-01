package kinds

import (
	"bytes"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/semver"
	"github.com/up1x/up1x/kernel/value"
	"github.com/up1x/up1x/spec"
)

// schemas are the compiled schemas of the specs of the declared kinds.
var schemas = sync.OnceValues(func() (map[string]*schema.Schema, error) {
	m := map[string]*schema.Schema{}
	for _, kind := range declared {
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
		m[kind] = s
	}
	return m, nil
})

// Validate checks a manifest of a kernel kind as it is declared, in a file
// or through the API, before the kernel stores it: its apiVersion and kind,
// the metadata a manifest may write, and its spec, first against the schema
// of the kind and then by decoding it into the spec type.
//
// A manifest that breaks a rule gives a *schema.ValidationError whose
// pointers are within obj. A part that is valid in shape but not supported
// yet, such as a second version of a Definition, is reported as such.
func Validate(obj object.Object) error {
	var ps problems
	if checkKind(obj, &ps) {
		checkMeta(obj.Kind, obj.Metadata, &ps)
		if obj.Status != nil {
			ps.add("/status", "status is written by the owner of the kind, never in a manifest")
		}
		if err := checkSpec(obj.Kind, obj.Spec, &ps); err != nil {
			return err
		}
	}
	return schema.NewValidationError(ps)
}

// problems collects problems with pointers within a manifest.
type problems []schema.Problem

func (ps *problems) add(ptr, msg string) {
	*ps = append(*ps, schema.Problem{Pointer: ptr, Message: msg})
}

// checkKind reports whether obj is of a declared kernel kind, and adds a
// problem when it is not.
func checkKind(obj object.Object, ps *problems) bool {
	ok := true
	if obj.APIVersion != APIVersion {
		ps.add("/apiVersion", fmt.Sprintf("the apiVersion of the kernel kinds is %q", APIVersion))
		ok = false
	}
	switch {
	case slices.Contains(declared, obj.Kind):
	case obj.Kind == Run || obj.Kind == Input || obj.Kind == Plugin:
		ps.add("/kind", fmt.Sprintf("%s objects are written by the kernel and cannot be declared", obj.Kind))
		ok = false
	default:
		ps.add("/kind", fmt.Sprintf("%q is not a kernel kind", obj.Kind))
		ok = false
	}
	return ok
}

// ValidateMeta checks the metadata m of a declared object of kind, of a
// kernel kind or a kind from a Package: its name and namespace, and that it
// writes none of the fields that only the kernel writes. Problems are
// returned together as a *schema.ValidationError.
func ValidateMeta(kind string, m object.Meta) error {
	var ps problems
	checkMeta(kind, m, &ps)
	return schema.NewValidationError(ps)
}

// checkMeta adds a problem for each field of m that a manifest of kind may
// not write as it is.
func checkMeta(kind string, m object.Meta, ps *problems) {
	switch {
	case m.Name == "":
		ps.add("/metadata", `missing required field "name"`)
	case kind == Definition:
		if err := object.CheckSubdomain(m.Name); err != nil {
			ps.add("/metadata/name", err.Error())
		}
	default:
		if err := object.CheckName(m.Name); err != nil {
			ps.add("/metadata/name", err.Error())
		}
	}
	if err := object.CheckNamespace(m.Namespace); err != nil {
		ps.add("/metadata/namespace", err.Error())
	}
	for _, f := range []struct {
		name    string
		written bool
	}{
		{"uid", m.UID != ""},
		{"generation", m.Generation != 0},
		{"resourceVersion", m.ResourceVersion != ""},
		{"ownerReferences", m.OwnerReferences != nil},
		{"finalizers", m.Finalizers != nil},
		{"deletionTimestamp", m.DeletionTimestamp != nil},
	} {
		if f.written {
			ps.add("/metadata/"+f.name, f.name+" is written by the kernel, never in a manifest")
		}
	}
	if v, ok := m.Annotations[object.AnnotationOwnership]; ok && v != string(object.Managed) && v != string(object.Observed) {
		ps.add("/metadata/annotations/"+escapeToken(object.AnnotationOwnership), fmt.Sprintf("%s must be %q or %q", object.AnnotationOwnership, object.Managed, object.Observed))
	}
}

// checkSpec adds the problems of the spec m of a manifest of kind. Problems
// of the schema inside a part that is not supported yet are left out: the
// part is reported instead. It returns an error only when the schema of the
// kind cannot be used.
func checkSpec(kind string, m map[string]any, ps *problems) error {
	if m == nil {
		m = map[string]any{}
	}
	all, err := schemas()
	if err != nil {
		return err
	}
	deferred := unsupported(kind, m)
	*ps = append(*ps, deferred...)
	err = all[kind].Validate(m)
	var ve *schema.ValidationError
	switch {
	case errors.As(err, &ve):
		for _, p := range ve.Problems {
			if !within(deferred, p.Pointer) {
				ps.add("/spec"+p.Pointer, p.Message)
			}
		}
		return nil
	case err != nil:
		return fmt.Errorf("validate %s spec: %w", kind, err)
	case len(deferred) > 0:
		return nil
	}
	typed := NewSpec(kind)
	if err := value.UnmarshalValue(m, typed); err != nil {
		ptr := "/spec"
		if se, ok := errors.AsType[*jsonv2.SemanticError](err); ok {
			ptr += string(se.JSONPointer)
		}
		ps.add(ptr, err.Error())
		return nil
	}
	checkDurations(typed, ps)
	checkVersion(typed, ps)
	if kind == Overlay {
		checkOverlay(m, ps)
	}
	return nil
}

// unsupported returns a problem for each part of the spec m of kind that has
// a valid shape but is not supported yet.
func unsupported(kind string, m map[string]any) problems {
	var ps problems
	switch kind {
	case Definition:
		if versions, ok := m["versions"].([]any); ok && len(versions) > 1 {
			ps.add("/spec/versions/1", "a second version is not supported yet; a Definition has exactly one version")
		}
		actions, _ := m["actions"].([]any)
		for i, a := range actions {
			if action, ok := a.(map[string]any); ok && action["interactive"] == true {
				ps.add(fmt.Sprintf("/spec/actions/%d/interactive", i), "interactive actions are not supported yet")
			}
		}
	case Package:
		if _, ok := m["values"]; ok {
			ps.add("/spec/values", "Package values are not supported yet")
		}
		plugin, _ := m["plugin"].(map[string]any)
		if t, ok := plugin["type"].(string); ok && t != PluginExec {
			ps.add("/spec/plugin/type", fmt.Sprintf("plugin type %q is not supported yet; only %q is", t, PluginExec))
		}
	}
	return ps
}

// within reports whether the pointer ptr, within a spec, is at or under the
// pointer of one of the problems ps, which are within the manifest.
func within(ps problems, ptr string) bool {
	ptr = "/spec" + ptr
	for _, p := range ps {
		if ptr == p.Pointer || strings.HasPrefix(ptr, p.Pointer+"/") {
			return true
		}
	}
	return false
}

// checkDurations adds a problem for each duration of the spec s that has the
// right shape but that a time.Duration cannot hold.
func checkDurations(s any, ps *problems) {
	check := func(ptr, d string) {
		if d == "" {
			return
		}
		if _, err := ParseDuration(d); err != nil {
			ps.add(ptr, err.Error())
		}
	}
	switch s := s.(type) {
	case *DefinitionSpec:
		for i, a := range s.Actions {
			at := fmt.Sprintf("/spec/actions/%d", i)
			check(at+"/timeout", a.Timeout)
			if a.TimeoutFrom != nil {
				check(at+"/timeoutFrom/max", a.TimeoutFrom.Max)
			}
			check(at+"/maxTimeout", a.MaxTimeout)
			longest, err := a.LongestTimeout()
			if own, ownErr := a.TimeoutOrDefault(); a.MaxTimeout != "" && err == nil && ownErr == nil && longest < own {
				ps.add(at+"/maxTimeout", fmt.Sprintf("maxTimeout %s is shorter than the timeout of action %s, %s", a.MaxTimeout, a.Name, DurationText(own)))
			}
			CheckSteps(a.Steps, at+"/steps", ps.add)
			CheckSteps(a.Finally, at+"/finally", ps.add)
			for _, step := range PlaceSteps(a.Steps, a.Finally) {
				list := "/steps"
				if step.Finally {
					list = "/finally"
				}
				if step.Ask != nil {
					ps.add(at+list+step.Pointer+"/ask", "ask is not supported yet in the steps of a kind; a Workflow asks")
				}
			}
		}
	case *PolicySpec:
		if s.Require != nil {
			check("/spec/require/input/expiresIn", s.Require.Input.ExpiresIn)
		}
	}
}

// CheckSteps adds what is wrong with which fields the steps of list, written at ptr, have
// together, and with their durations. It needs no kind, so it holds wherever steps are written.
func CheckSteps(list []StepItem, ptr string, add func(ptr, msg string)) {
	duration := func(at, d string) {
		if d == "" {
			return
		}
		if _, err := ParseDuration(d); err != nil {
			add(at, err.Error())
		}
	}
	one := func(s *Step, at string) {
		duration(at+"/timeout", s.Timeout)
		if s.Retry != nil {
			duration(at+"/retry/backoff", s.Retry.Backoff)
		}
		if s.Ask != nil {
			checkAsk(s, at, add)
			return
		}
		for _, f := range []struct{ name, value string }{{"target", s.Target}, {"action", s.Action}} {
			if f.value == "" {
				add(at, fmt.Sprintf("missing required field %q: a step runs an action of a target", f.name))
			}
		}
	}
	for i := range list {
		s, at := &list[i], fmt.Sprintf("%s/%d", ptr, i)
		if s.Parallel == nil {
			one(&s.Step, at)
			continue
		}
		for _, f := range []struct {
			name string
			set  bool
		}{
			{"name", s.Name != ""},
			{"target", s.Target != ""},
			{"action", s.Action != ""},
			{"with", s.With != nil},
			{"when", s.When != nil},
			{"timeout", s.Timeout != ""},
			{"needs", s.Needs != nil},
			{"retry", s.Retry != nil},
			{"continueOnError", s.ContinueOnError},
			{"ask", s.Ask != nil},
		} {
			if f.set {
				add(at+"/"+f.name, fmt.Sprintf("an item with parallel has no %s of its own; write it in the steps that run side by side", f.name))
			}
		}
		for j := range s.Parallel {
			one(&s.Parallel[j], fmt.Sprintf("%s/parallel/%d", at, j))
		}
	}
}

// checkAsk adds what is wrong with the step s, written at at, that asks.
func checkAsk(s *Step, at string, add func(ptr, msg string)) {
	for _, f := range []struct {
		name string
		set  bool
	}{
		{"target", s.Target != ""},
		{"action", s.Action != ""},
		{"with", s.With != nil},
		{"timeout", s.Timeout != ""},
		{"retry", s.Retry != nil},
	} {
		if f.set {
			add(at+"/"+f.name, fmt.Sprintf("a step asks or runs an action, not both, so one with ask has no %s", f.name))
		}
	}
	a := s.Ask
	switch {
	case a.Type == InputApproval:
		add(at+"/ask/type", "an approval is never asked with ask: write a Policy that requires it of the step, with via: orchestrator")
	case a.Type != InputText && a.Type != InputChoice:
		add(at+"/ask/type", fmt.Sprintf("ask is of type %s or %s, not %q", InputText, InputChoice, a.Type))
	case a.Type == InputChoice && len(a.Options) == 0:
		add(at+"/ask/options", "a choice lists its options")
	case a.Type == InputText && len(a.Options) > 0:
		add(at+"/ask/options", "only a choice has options")
	}
	if strings.TrimSpace(a.Prompt) == "" {
		add(at+"/ask/prompt", "the question is empty")
	}
}

// StepDefPrefix begins the name of each of StepDefs, and of no definition that a kind writes.
const StepDefPrefix = "up1x."

// StepItemRef refers to the schema of an item of a list of steps, one of StepDefs.
const StepItemRef = "#/$defs/" + StepDefPrefix + "stepItem"

// StepDefs are the schemas of a step that the spec of an object holds, by their names under
// $defs: those of an action of a Definition. The caller changes none of them.
var StepDefs = sync.OnceValues(func() (map[string]any, error) {
	b, err := spec.KindSchema(Definition)
	if err != nil {
		return nil, err
	}
	const defs = `"#/$defs/`
	doc, err := value.Decode(bytes.ReplaceAll(b, []byte(defs), []byte(defs+StepDefPrefix)))
	if err != nil {
		return nil, fmt.Errorf("schema of steps: %w", err)
	}
	m, _ := doc.(map[string]any)
	all, _ := m["$defs"].(map[string]any)
	out := map[string]any{}
	for _, name := range []string{"duration", "step", "stepItem"} {
		out[StepDefPrefix+name] = all[name]
	}
	step, _ := all["step"].(map[string]any)
	step["description"] = "A step, which has a target and an action, or asks."
	fields, _ := step["properties"].(map[string]any)
	for name, text := range map[string]string{
		"target": "The object to run the action on, written literally as <kind>/<name>, such as command/build.",
		"with":   "The inputs of the action. Values may hold ${...} expressions over inputs, steps and project.",
		"ask":    "Asks a person, in place of an action: the answer is steps.<name>.outputs.value. An approval is a Policy, never an ask.",
	} {
		fields[name].(map[string]any)["description"] = text
	}
	return out, nil
})

// stepsSchema is the schema of a list of steps.
var stepsSchema = sync.OnceValues(func() (*schema.Schema, error) {
	defs, err := StepDefs()
	if err != nil {
		return nil, err
	}
	return schema.Compile(map[string]any{"type": "array", "items": map[string]any{"$ref": StepItemRef}, "$defs": defs})
})

// ReadSteps reads v, a list of steps that the spec of an object holds at ptr, and adds what
// is wrong with their form.
func ReadSteps(v any, ptr string, add func(ptr, msg string)) ([]StepItem, error) {
	s, err := stepsSchema()
	if err != nil {
		return nil, err
	}
	if err := s.Validate(v); err != nil {
		ve, ok := errors.AsType[*schema.ValidationError](err)
		if !ok {
			return nil, err
		}
		for _, p := range ve.Problems {
			add(ptr+p.Pointer, p.Message)
		}
		return nil, nil
	}
	var list []StepItem
	if err := value.UnmarshalValue(v, &list); err != nil {
		if se, ok := errors.AsType[*jsonv2.SemanticError](err); ok {
			ptr += string(se.JSONPointer)
		}
		add(ptr, err.Error())
		return nil, nil
	}
	CheckSteps(list, ptr, add)
	return list, nil
}

// checkVersion adds a problem when the version of a Package is not a
// semantic version, since dependencies and the lock file match versions
// against requirements.
func checkVersion(s any, ps *problems) {
	p, ok := s.(*PackageSpec)
	if !ok {
		return
	}
	if _, err := semver.Parse(p.Version); err != nil {
		ps.add("/spec/version", err.Error())
	}
}

// reservedPrefix starts the label and annotation keys that only the kernel
// writes, but for object.AnnotationOwnership, which an object says of itself.
const reservedPrefix = Group + "/"

// checkOverlay adds the problems of the spec m of an Overlay that its
// schema cannot express: the target names objects by exactly one of name
// and labelSelector, the patch never removes a label, and it writes no key
// under up1x.dev/.
func checkOverlay(m map[string]any, ps *problems) {
	target, _ := m["target"].(map[string]any)
	_, byName := target["name"]
	_, bySelector := target["labelSelector"]
	if byName == bySelector {
		ps.add("/spec/target", "an Overlay target names its objects by exactly one of name and labelSelector")
	}
	patch, _ := m["patch"].(map[string]any)
	meta, _ := patch["metadata"].(map[string]any)
	for _, field := range []string{"labels", "annotations"} {
		values, _ := meta[field].(map[string]any)
		for _, k := range slices.Sorted(maps.Keys(values)) {
			ptr := "/spec/patch/metadata/" + field + "/" + escapeToken(k)
			if strings.HasPrefix(k, reservedPrefix) {
				ps.add(ptr, fmt.Sprintf("%s %q starts with %s, which no Overlay writes", strings.TrimSuffix(field, "s"), k, reservedPrefix))
			}
			if field == "labels" && values[k] == nil {
				ps.add(ptr, fmt.Sprintf("an Overlay only adds labels; null would remove label %q", k))
			}
		}
	}
}

// escapeToken escapes a reference token of a JSON Pointer.
func escapeToken(tok string) string {
	return strings.ReplaceAll(strings.ReplaceAll(tok, "~", "~0"), "/", "~1")
}
