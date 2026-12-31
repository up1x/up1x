// Package manifest holds objects as they are declared in YAML files,
// together with where each of their values is written, so that a problem
// found at any later step is reported at the line and column of the value it
// is about.
package manifest

import (
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"reflect"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/value"
	"github.com/up1x/up1x/kernel/yamlval"
)

// Manifest is an object declared in a file.
type Manifest struct {
	Object object.Object
	src    Source
}

// New returns the manifest of obj, declared where src says.
func New(obj object.Object, src Source) Manifest {
	return Manifest{Object: obj, src: src}
}

// Position returns where the value at the JSON Pointer ptr within the object
// is written. For a value that is not written, such as a missing field, it
// returns the position of the nearest value around it.
func (m *Manifest) Position(ptr string) yamlval.Position {
	return m.src.Position(ptr)
}

// Source returns where the object is declared.
func (m *Manifest) Source() Source {
	return m.src
}

// Source maps JSON Pointers within an object to positions in the document
// that declares it.
type Source struct {
	doc *yamlval.Document
	// pointer maps a pointer within the object to a pointer within doc.
	pointer func(string) string
}

// NewSource returns the source of an object declared in the document d,
// whose pointers pointer maps to pointers within d. A nil pointer means the
// object is the document itself.
func NewSource(d *yamlval.Document, pointer func(string) string) Source {
	if pointer == nil {
		pointer = func(ptr string) string { return ptr }
	}
	return Source{doc: d, pointer: pointer}
}

// Position returns where the value at the JSON Pointer ptr within the object
// is written. The zero Source, of an object that no file declares, gives
// the zero Position.
func (s Source) Position(ptr string) yamlval.Position {
	if s.doc == nil {
		return yamlval.Position{}
	}
	return s.doc.Position(s.pointer(ptr))
}

// Within returns the source of a value inside the object, whose pointers f
// maps to pointers within the object.
func (s Source) Within(f func(string) string) Source {
	return Source{doc: s.doc, pointer: func(ptr string) string { return s.pointer(f(ptr)) }}
}

// Is reports whether the document v is a manifest, which has both
// apiVersion and kind, rather than a short form, which has neither. A
// Definition may leave out its apiVersion.
func Is(v map[string]any) bool {
	_, api := v["apiVersion"]
	_, kind := v["kind"]
	return kind && (api || v["kind"] == kinds.Definition)
}

// Decode decodes the document d as a manifest. A member of the wrong type or
// an unknown field is a problem at its position; Decode returns the
// problems, or nil.
func Decode(d *yamlval.Document) (Manifest, yamlval.Errors) {
	var obj object.Object
	if err := value.UnmarshalValue(d.Value, &obj); err != nil {
		ptr, msg := decodeProblem(err)
		return Manifest{}, yamlval.Errors{d.ErrorAt(ptr, msg)}
	}
	if _, ok := d.Value["apiVersion"]; !ok && obj.Kind == kinds.Definition {
		obj.APIVersion = kinds.APIVersion
	}
	return New(obj, NewSource(d, nil)), nil
}

// Validate validates m, a manifest of a kernel kind, and returns its
// problems at their positions, or nil when it is valid.
func (m *Manifest) Validate() yamlval.Errors {
	err := kinds.Validate(m.Object)
	if err == nil {
		return nil
	}
	var errs yamlval.Errors
	if ve, ok := errors.AsType[*schema.ValidationError](err); ok {
		for _, p := range ve.Problems {
			errs.Add(m.Position(p.Pointer), p.Message)
		}
	} else {
		errs.Add(m.Position(""), err.Error())
	}
	return errs
}

// CheckIdentity checks what makes the identity of m, a manifest of a plugin
// kind: its apiVersion, kind, namespace and name. The rest is checked
// against the Definition of the kind. It returns the problems at their
// positions, or nil.
func (m *Manifest) CheckIdentity() yamlval.Errors {
	var errs yamlval.Errors
	check := func(ptr string, err error) {
		if err != nil {
			errs.Add(m.Position(ptr), err.Error())
		}
	}
	obj := m.Object
	_, _, err := object.ParseAPIVersion(obj.APIVersion)
	check("/apiVersion", err)
	check("/kind", object.CheckKind(obj.Kind))
	if obj.Metadata.Name == "" {
		check("/metadata", errors.New(`missing required field "name"`))
	} else {
		check("/metadata/name", object.CheckName(obj.Metadata.Name))
	}
	check("/metadata/namespace", object.CheckNamespace(obj.Metadata.Namespace))
	return errs
}

// decodeProblem returns the pointer and the message of an error from
// decoding a manifest into an object.
func decodeProblem(err error) (ptr, msg string) {
	se, ok := errors.AsType[*jsonv2.SemanticError](err)
	if !ok {
		return "", err.Error()
	}
	ptr = string(se.JSONPointer)
	if errors.Is(err, jsonv2.ErrUnknownName) {
		return ptr, fmt.Sprintf("unknown field %q", se.JSONPointer.LastToken())
	}
	if se.GoType != nil && se.JSONKind != 0 {
		return ptr, fmt.Sprintf("got %s, want %s", jsonKindName(se.JSONKind.String()), goKindName(se.GoType.Kind()))
	}
	return ptr, se.Error()
}

func jsonKindName(k string) string {
	switch k {
	case "{":
		return "object"
	case "[":
		return "array"
	case "true", "false":
		return "boolean"
	}
	return k
}

func goKindName(k reflect.Kind) string {
	switch k {
	case reflect.Map, reflect.Struct:
		return "object"
	case reflect.Slice, reflect.Array:
		return "array"
	case reflect.Bool:
		return "boolean"
	case reflect.String:
		return "string"
	default:
		return "number"
	}
}
