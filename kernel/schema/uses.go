package schema

import (
	"maps"
	"slices"
)

// Use is a keyword written in a schema of a document.
type Use struct {
	// Pointer is the JSON Pointer of the keyword within the document.
	Pointer string
	// Value is the value of the keyword as written.
	Value any
}

// Uses returns each use of the keyword k in the schemas of the document as
// written, sorted by pointer. Only schemas count, so a property named k is
// not a use of the keyword k. Schemas under $defs count whether or not
// anything refers to them.
func (s *Schema) Uses(k string) []Use {
	var out []Use
	for _, ptr := range slices.SortedFunc(maps.Keys(s.doc.schemas), comparePointers) {
		if obj, ok := s.doc.schemas[ptr].(map[string]any); ok {
			if v, ok := obj[k]; ok {
				out = append(out, Use{Pointer: ptr + "/" + escape(k), Value: v})
			}
		}
	}
	return out
}

// RootProperties returns the names that the schema declares under
// properties for the value it validates, each with the pointer of its
// declaration within the document. The root schema counts, and so does
// every schema that applies to the same value through $ref, $dynamicRef,
// allOf, anyOf, oneOf, if, then, else or dependentSchemas, to any depth.
// For a name declared more than once, the first pointer in pointer order is
// returned.
func (s *Schema) RootProperties() map[string]string {
	out := map[string]string{}
	seen := map[string]bool{}
	var visit func(ptr string)
	visit = func(ptr string) {
		if seen[ptr] {
			return
		}
		seen[ptr] = true
		if obj, ok := s.doc.schemas[ptr].(map[string]any); ok {
			props, _ := obj["properties"].(map[string]any)
			for name := range props {
				at := ptr + "/properties/" + escape(name)
				if first, dup := out[name]; !dup || comparePointers(at, first) < 0 {
					out[name] = at
				}
			}
		}
		for _, next := range s.doc.inPlace[ptr] {
			visit(next)
		}
	}
	visit("")
	return out
}
