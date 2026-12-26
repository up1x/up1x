package expr

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"

	"github.com/up1x/up1x/kernel/schema"
)

// provider knows the object types of one environment: the shapes of its
// variables and the types that JSON Schemas describe. Their values are
// maps at run time, so selecting a field that a value does not have is an
// error, as it is for any key a map does not have.
type provider struct {
	*types.Registry
	objects map[string]map[string]*types.Type
}

func newProvider() (*provider, error) {
	reg, err := types.NewRegistry()
	if err != nil {
		return nil, err
	}
	return &provider{Registry: reg, objects: map[string]map[string]*types.Type{}}, nil
}

// declare adds the object type name with fields, unless it exists, and
// returns it.
func (p *provider) declare(name string, fields map[string]*types.Type) *types.Type {
	if _, ok := p.objects[name]; !ok {
		p.objects[name] = fields
	}
	return types.NewObjectType(name)
}

// FindStructType implements types.Provider.
func (p *provider) FindStructType(name string) (*types.Type, bool) {
	if _, ok := p.objects[name]; ok {
		return types.NewTypeTypeWithParam(types.NewObjectType(name)), true
	}
	return p.Registry.FindStructType(name)
}

// FindStructFieldNames implements types.Provider.
func (p *provider) FindStructFieldNames(name string) ([]string, bool) {
	if fields, ok := p.objects[name]; ok {
		return slices.Sorted(maps.Keys(fields)), true
	}
	return p.Registry.FindStructFieldNames(name)
}

// FindStructFieldType implements types.Provider. The field has no getter,
// so a value of the type is read as the map it is.
func (p *provider) FindStructFieldType(name, field string) (*types.FieldType, bool) {
	if fields, ok := p.objects[name]; ok {
		t, ok := fields[field]
		if !ok {
			return nil, false
		}
		return &types.FieldType{Type: t}, true
	}
	return p.Registry.FindStructFieldType(name, field)
}

// NewValue implements types.Provider. An expression cannot create values
// of the object types of an environment.
func (p *provider) NewValue(name string, fields map[string]ref.Val) ref.Val {
	if _, ok := p.objects[name]; ok {
		return types.NewErr("values of type %s cannot be created", name)
	}
	return p.Registry.NewValue(name, fields)
}

// fields returns the fields of the object type t, or nil when t is not one
// of the provider.
func (p *provider) fields(t *types.Type) map[string]*types.Type {
	if t == nil || t.Kind() != types.StructKind {
		return nil
	}
	return p.objects[t.TypeName()]
}

// typeOf returns the type of the values that n describes. Object types are
// named after prefix and the JSON Pointer of their schema, so that two
// schemas never share a name:
//
//   - string, integer, number and boolean are string, int, double and bool,
//     and with null besides, the nullable form of these;
//   - an array is a list of the type of its items, or of dyn when the items
//     are described one by one or not at all;
//   - an object whose schema names its members and allows no others is an
//     object type with one field for each member;
//   - another object is a map from string to the type of additionalProperties,
//     or to dyn;
//   - an enum of strings only is a string, and so on for integers and bools.
//
// Anything else, a value that no schema describes, and a value whose shape
// depends on the branches of anyOf, oneOf, not, if, then, else or
// dependentSchemas, is dyn.
func (p *provider) typeOf(prefix string, n schema.Node) *types.Type {
	if !n.Known() || n.Branches() {
		return types.DynType
	}
	ts, typed := n.Types()
	if !typed {
		switch {
		case len(n.Properties()) > 0 || n.Closed():
			ts = []string{"object"}
		default:
			if values, ok := n.Enum(); ok {
				return enumType(values)
			}
			return types.DynType
		}
	}
	nullable := false
	if len(ts) == 2 && slices.Contains(ts, "null") {
		nullable = true
		ts = slices.DeleteFunc(slices.Clone(ts), func(t string) bool { return t == "null" })
	}
	if len(ts) != 1 {
		return types.DynType
	}
	var t *types.Type
	switch ts[0] {
	case "string":
		t = types.StringType
	case "integer":
		t = types.IntType
	case "number":
		t = types.DoubleType
	case "boolean":
		t = types.BoolType
	case "null":
		return types.NullType
	case "array":
		if nullable {
			return types.DynType
		}
		if items, ok := n.Items(); ok {
			return types.NewListType(p.typeOf(prefix, items))
		}
		return types.NewListType(types.DynType)
	case "object":
		if nullable {
			return types.DynType
		}
		return p.objectOf(prefix, n)
	default:
		return types.DynType
	}
	if nullable {
		return types.NewNullableType(t)
	}
	return t
}

func (p *provider) objectOf(prefix string, n schema.Node) *types.Type {
	if n.Closed() {
		name := prefix + n.Pointer()
		if _, ok := p.objects[name]; ok {
			return types.NewObjectType(name)
		}
		fields := map[string]*types.Type{}
		// Declare the type before its fields, which may refer back to it.
		p.objects[name] = fields
		for _, k := range n.Properties() {
			fields[k] = p.typeOf(prefix, n.Property(k))
		}
		return types.NewObjectType(name)
	}
	if ap, ok := n.AdditionalProperties(); ok {
		return types.NewMapType(types.StringType, p.typeOf(prefix, ap))
	}
	return types.NewMapType(types.StringType, types.DynType)
}

// schemaType returns the type of the values that s describes, or a map from
// string to dyn when there is no schema.
func (p *provider) schemaType(prefix string, s *schema.Schema) *types.Type {
	if s == nil {
		return types.NewMapType(types.StringType, types.DynType)
	}
	return p.typeOf(prefix, s.Root())
}

// enumType returns the type of an enum's values when they all have one.
func enumType(values []any) *types.Type {
	var t *types.Type
	for _, v := range values {
		var vt *types.Type
		switch x := v.(type) {
		case string:
			vt = types.StringType
		case bool:
			vt = types.BoolType
		case json.Number:
			if !isIntegerText(string(x)) {
				return types.DynType
			}
			vt = types.IntType
		default:
			return types.DynType
		}
		if t != nil && t != vt {
			return types.DynType
		}
		t = vt
	}
	if t == nil {
		return types.DynType
	}
	return t
}

// isIntegerText reports whether the text of a number has neither a
// fraction nor an exponent.
func isIntegerText(s string) bool {
	return !strings.ContainsAny(s, ".eE")
}

// The names of the object types of the shapes in the table of variables.
const (
	conditionTypeName   = "up1x.Condition"
	metadataTypeName    = "up1x.Metadata"
	refMetadataTypeName = "up1x.RefMetadata"
	principalTypeName   = "up1x.Principal"
	traitsTypeName      = "up1x.Traits"
	implementsTypeName  = "up1x.Implements"
	actionTypeName      = "up1x.Action"
	runTypeName         = "up1x.Run"
	projectTypeName     = "up1x.Project"
)

var (
	stringMap = types.NewMapType(types.StringType, types.StringType)
	dynMap    = types.NewMapType(types.StringType, types.DynType)
)

func (p *provider) condition() *types.Type {
	return p.declare(conditionTypeName, map[string]*types.Type{
		"type": types.StringType, "status": types.StringType, "reason": types.StringType,
		"message": types.StringType, "lastTransitionTime": types.StringType,
	})
}

func (p *provider) metadata() *types.Type {
	return p.declare(metadataTypeName, map[string]*types.Type{
		"name": types.StringType, "uid": types.StringType, "labels": stringMap, "annotations": stringMap,
	})
}

func (p *provider) refMetadata() *types.Type {
	return p.declare(refMetadataTypeName, map[string]*types.Type{
		"name": types.StringType, "uid": types.StringType,
	})
}

func (p *provider) principal() *types.Type {
	return p.declare(principalTypeName, map[string]*types.Type{
		"name": types.StringType, "type": types.StringType, "surface": types.StringType,
		"groups": types.NewListType(types.StringType),
	})
}

func (p *provider) action() *types.Type {
	traits := p.declare(traitsTypeName, map[string]*types.Type{
		"effect": types.StringType, "reversibility": types.StringType, "privilege": types.StringType,
		"idempotent": types.BoolType, "dryRun": types.BoolType, "runsPrograms": types.BoolType,
	})
	implements := p.declare(implementsTypeName, map[string]*types.Type{
		"interface": types.StringType, "action": types.StringType,
	})
	return p.declare(actionTypeName, map[string]*types.Type{
		"name": types.StringType, "traits": traits, "orchestrates": types.BoolType,
		"agentic": types.BoolType, "implements": implements,
	})
}

func (p *provider) run() *types.Type {
	return p.declare(runTypeName, map[string]*types.Type{
		"inputs": dynMap, "dryRun": types.BoolType, "depth": types.IntType,
		"onBehalfOf": types.NewNullableType(types.StringType), "createdBy": types.StringType,
	})
}

func (p *provider) project() *types.Type {
	return p.declare(projectTypeName, map[string]*types.Type{
		"name": types.StringType, "timezone": types.StringType, "profile": types.StringType,
	})
}

// object returns the type of an object whose spec spec and status.outputs
// outputs describe, named after prefix. Without status it is the type of an
// object with its effective spec only. Without labels its metadata has its
// name and UID only, and not its labels and annotations.
func (p *provider) object(prefix string, spec, outputs *schema.Schema, status, labels bool) *types.Type {
	meta := p.refMetadata()
	if labels {
		meta = p.metadata()
	}
	fields := map[string]*types.Type{
		"apiVersion": types.StringType,
		"kind":       types.StringType,
		"metadata":   meta,
		"spec":       p.schemaType(prefix+".spec", spec),
	}
	if status {
		fields["status"] = p.declare(prefix+".status", map[string]*types.Type{
			"observedGeneration":  types.IntType,
			"conditions":          types.NewListType(p.condition()),
			"outputs":             p.schemaType(prefix+".outputs", outputs),
			"results":             dynMap,
			"convergedGeneration": types.IntType,
			"ownership":           types.StringType,
			"deletionRequested":   types.NewNullableType(types.StringType),
		})
	}
	return p.declare(prefix, fields)
}

// ref returns the type of an object that another one refers to, whose
// status.outputs outputs describes, named after prefix. With conditions,
// its status has its conditions besides.
func (p *provider) ref(prefix string, outputs *schema.Schema, conditions bool) *types.Type {
	status := map[string]*types.Type{"outputs": p.schemaType(prefix+".outputs", outputs)}
	if conditions {
		status["conditions"] = types.NewListType(p.condition())
	}
	return p.declare(prefix, map[string]*types.Type{
		"apiVersion": types.StringType,
		"kind":       types.StringType,
		"metadata":   p.refMetadata(),
		"status":     p.declare(prefix+".status", status),
	})
}
