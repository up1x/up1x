package schema

import (
	"bytes"
	"maps"
	"regexp"
	"slices"
	"strconv"

	"github.com/up1x/up1x/kernel/jcs"
)

// Node is the part of a schema that describes one value: the schema at one
// place of the document together with the schemas that always apply to the
// same value, through $ref, $dynamicRef and allOf, to any depth. The
// branches of anyOf, oneOf, if, then, else and dependentSchemas apply only
// to some values, so they are not part of a Node. A Node without schemas,
// such as the zero Node, describes a value that the schema does not
// describe at all.
type Node struct {
	s    *Schema
	ptrs []string
}

// Root returns the Node of the value the schema validates.
func (s *Schema) Root() Node {
	return s.node([]string{""})
}

// At returns the Node of the schema at the JSON Pointer ptr within the
// document, such as the pointer of a Use without its last token. It has no
// schemas when ptr points to none.
func (s *Schema) At(ptr string) Node {
	return s.node([]string{ptr})
}

// node returns the Node of the schemas at ptrs and of those that always
// apply with them.
func (s *Schema) node(ptrs []string) Node {
	var out []string
	seen := map[string]bool{}
	var visit func(ptr string)
	visit = func(ptr string) {
		if seen[ptr] {
			return
		}
		if _, ok := s.doc.schemas[ptr]; !ok {
			return
		}
		seen[ptr] = true
		out = append(out, ptr)
		for _, t := range s.doc.targets[ptr] {
			visit(t)
		}
		if obj, ok := s.doc.schemas[ptr].(map[string]any); ok {
			branches, _ := obj["allOf"].([]any)
			for i := range branches {
				visit(ptr + "/allOf/" + strconv.Itoa(i))
			}
		}
	}
	for _, p := range ptrs {
		visit(p)
	}
	return Node{s: s, ptrs: out}
}

// Known reports whether the Node has a schema, so that the value it
// describes is part of what the schema describes.
func (n Node) Known() bool {
	return len(n.ptrs) > 0
}

// Pointers returns the JSON Pointers of the schemas of the Node within the
// document.
func (n Node) Pointers() []string {
	return slices.Clone(n.ptrs)
}

// Pointer returns the JSON Pointer of the first schema of the Node within
// the document, or "" for the root or a Node without schemas.
func (n Node) Pointer() string {
	if len(n.ptrs) == 0 {
		return ""
	}
	return n.ptrs[0]
}

// objects returns the schemas of the Node that are objects, with their
// pointers. A boolean schema has no keywords.
func (n Node) objects(yield func(ptr string, obj map[string]any) bool) {
	for _, p := range n.ptrs {
		if obj, ok := n.s.doc.schemas[p].(map[string]any); ok {
			if !yield(p, obj) {
				return
			}
		}
	}
}

// Keyword returns the value of the keyword k in each schema of the Node
// that has it, in the order of the schemas.
func (n Node) Keyword(k string) []any {
	var out []any
	for _, obj := range n.objects {
		if v, ok := obj[k]; ok {
			out = append(out, v)
		}
	}
	return out
}

// annotations are the keywords that say nothing of which values are valid.
var annotations = []string{"title", "description", "default", "examples", "$comment"}

// Keywords returns the schemas of the Node as one schema, with what its $ref
// and allOf reach in their place. Of an annotation that several have, the
// first counts; a schema that shares another keyword with those before it
// stays whole, under allOf. Deeper in it, schemas are as written.
func (n Node) Keywords() map[string]any {
	out := map[string]any{}
	var rest []any
	for _, obj := range n.objects {
		own := maps.Clone(obj)
		delete(own, "$ref")
		delete(own, "allOf")
		shared := false
		for k := range own {
			if !hasKey(out, k) {
				continue
			}
			if slices.Contains(annotations, k) {
				delete(own, k)
			} else {
				shared = true
			}
		}
		if shared {
			rest = append(rest, own)
			continue
		}
		maps.Copy(out, own)
	}
	if rest != nil {
		out["allOf"] = rest
	}
	return out
}

// Never reports whether a schema of the Node is false, so that no value is
// valid there, such as a member that additionalProperties forbids.
func (n Node) Never() bool {
	return slices.ContainsFunc(n.ptrs, func(p string) bool { return n.s.doc.schemas[p] == false })
}

// Variants returns the Nodes that describe the value in only some cases, the
// branches of anyOf, oneOf, then and else, and those of the elements of an
// array, each to any depth, after the Node itself.
func (n Node) Variants() []Node {
	out := []Node{n}
	seen := map[string]bool{n.Pointer(): true}
	add := func(ptr string) {
		if v := n.s.node([]string{ptr}); v.Known() && !seen[ptr] {
			seen[ptr] = true
			out = append(out, v)
		}
	}
	for i := 0; i < len(out); i++ {
		for ptr, obj := range out[i].objects {
			for _, k := range []string{"anyOf", "oneOf", "prefixItems"} {
				list, _ := obj[k].([]any)
				for j := range list {
					add(ptr + "/" + k + "/" + strconv.Itoa(j))
				}
			}
			for _, k := range []string{"then", "else", "items"} {
				if hasKey(obj, k) {
					add(ptr + "/" + k)
				}
			}
		}
	}
	return out
}

// WithBranches returns the Node with the schemas that describe the value in
// only some cases as well, to any depth: those under anyOf, oneOf, if, then,
// else and dependentSchemas. It tells what a schema may say of a value, not
// what holds for it.
func (n Node) WithBranches() Node {
	var out []string
	seen := map[string]bool{}
	var visit func(ptr string)
	visit = func(ptr string) {
		if seen[ptr] {
			return
		}
		seen[ptr] = true
		out = append(out, ptr)
		for _, next := range n.s.doc.inPlace[ptr] {
			visit(next)
		}
	}
	for _, p := range n.ptrs {
		visit(p)
	}
	return Node{s: n.s, ptrs: out}
}

// Members returns the Nodes of the member name of the values that nodes
// describe. Where no schema that always applies has it, it is looked for in
// the branches of the schemas and in the elements of arrays.
func Members(nodes []Node, name string) []Node {
	var out []Node
	seen := map[string]bool{}
	add := func(n Node) bool {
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

// Flag reports whether a schema of the Node sets the keyword k to true, as
// the x-up1x-* flags are set.
func (n Node) Flag(k string) bool {
	for _, v := range n.Keyword(k) {
		if b, ok := v.(bool); ok && b {
			return true
		}
	}
	return false
}

// Property returns the Node of the member name of an object the Node
// describes. In each schema of the Node the member is described by its
// entry in properties and by each pattern of patternProperties that
// matches it, or by additionalProperties when neither does.
func (n Node) Property(name string) Node {
	if n.s == nil {
		return Node{}
	}
	var ptrs []string
	for ptr, obj := range n.objects {
		matched := false
		if props, ok := obj["properties"].(map[string]any); ok {
			if _, ok := props[name]; ok {
				ptrs = append(ptrs, ptr+"/properties/"+escape(name))
				matched = true
			}
		}
		if patterns, ok := obj["patternProperties"].(map[string]any); ok {
			for _, p := range slices.Sorted(maps.Keys(patterns)) {
				if re, err := regexp.Compile(p); err == nil && re.MatchString(name) {
					ptrs = append(ptrs, ptr+"/patternProperties/"+escape(p))
					matched = true
				}
			}
		}
		if _, ok := obj["additionalProperties"]; ok && !matched {
			ptrs = append(ptrs, ptr+"/additionalProperties")
		}
	}
	return n.s.node(ptrs)
}

// Item returns the Node of the element at index i of an array the Node
// describes: prefixItems for the first elements, items for the rest.
func (n Node) Item(i int) Node {
	if n.s == nil {
		return Node{}
	}
	var ptrs []string
	for ptr, obj := range n.objects {
		if prefix, ok := obj["prefixItems"].([]any); ok && i < len(prefix) {
			ptrs = append(ptrs, ptr+"/prefixItems/"+strconv.Itoa(i))
			continue
		}
		if _, ok := obj["items"]; ok {
			ptrs = append(ptrs, ptr+"/items")
		}
	}
	return n.s.node(ptrs)
}

// Items returns the Node that describes every element of an array the Node
// describes, and false when the elements are described one by one through
// prefixItems or not at all.
func (n Node) Items() (Node, bool) {
	if n.s == nil {
		return Node{}, false
	}
	var ptrs []string
	for ptr, obj := range n.objects {
		if _, ok := obj["prefixItems"]; ok {
			return Node{}, false
		}
		if _, ok := obj["items"]; ok {
			ptrs = append(ptrs, ptr+"/items")
		}
	}
	if len(ptrs) == 0 {
		return Node{}, false
	}
	return n.s.node(ptrs), true
}

// Properties returns the names the Node declares under properties, sorted.
func (n Node) Properties() []string {
	seen := map[string]bool{}
	for _, obj := range n.objects {
		if props, ok := obj["properties"].(map[string]any); ok {
			for name := range props {
				seen[name] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

// Closed reports whether an object the Node describes may have only the
// members its properties name: a schema of the Node has properties, and
// none has patternProperties, or an additionalProperties or
// unevaluatedProperties other than false.
func (n Node) Closed() bool {
	declares := false
	for _, obj := range n.objects {
		if _, ok := obj["properties"]; ok {
			declares = true
		}
		if _, ok := obj["patternProperties"]; ok {
			return false
		}
		for _, k := range []string{"additionalProperties", "unevaluatedProperties"} {
			if v, ok := obj[k]; ok {
				if b, isBool := v.(bool); !isBool || b {
					return false
				}
			}
		}
	}
	return declares
}

// AdditionalProperties returns the Node that describes every member of an
// object the Node describes, when only additionalProperties describes
// them: the Node has no properties and no patternProperties.
func (n Node) AdditionalProperties() (Node, bool) {
	if n.s == nil {
		return Node{}, false
	}
	var ptrs []string
	for ptr, obj := range n.objects {
		if _, ok := obj["properties"]; ok {
			return Node{}, false
		}
		if _, ok := obj["patternProperties"]; ok {
			return Node{}, false
		}
		if _, ok := obj["additionalProperties"]; ok {
			ptrs = append(ptrs, ptr+"/additionalProperties")
		}
	}
	if len(ptrs) == 0 {
		return Node{}, false
	}
	return n.s.node(ptrs), true
}

// Required returns the names that a schema of the Node requires, sorted.
func (n Node) Required() []string {
	seen := map[string]bool{}
	for _, v := range n.Keyword("required") {
		names, _ := v.([]any)
		for _, name := range names {
			if s, ok := name.(string); ok {
				seen[s] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

// Types returns the JSON types a value the Node describes may have, as the
// type keywords of its schemas allow, sorted, and false when no schema of
// the Node has a type keyword. "integer" counts as allowed where "number"
// is.
func (n Node) Types() ([]string, bool) {
	var allowed map[string]bool
	for _, v := range n.Keyword("type") {
		this := map[string]bool{}
		switch t := v.(type) {
		case string:
			this[t] = true
		case []any:
			for _, item := range t {
				if s, ok := item.(string); ok {
					this[s] = true
				}
			}
		}
		if this["number"] {
			this["integer"] = true
		}
		if allowed == nil {
			allowed = this
			continue
		}
		for t := range allowed {
			if !this[t] {
				delete(allowed, t)
			}
		}
	}
	if allowed == nil {
		return nil, false
	}
	if allowed["number"] && allowed["integer"] {
		delete(allowed, "integer")
	}
	return slices.Sorted(maps.Keys(allowed)), true
}

// Enum returns the values a value the Node describes is limited to by the
// enum and const keywords of its schemas, and false when no schema limits
// them. Several limits leave the values that every one of them allows, in
// the order of the first.
func (n Node) Enum() ([]any, bool) {
	var out []any
	limited := false
	for _, obj := range n.objects {
		var this []any
		switch {
		case hasKey(obj, "const"):
			this = []any{obj["const"]}
		case hasKey(obj, "enum"):
			this, _ = obj["enum"].([]any)
		default:
			continue
		}
		if !limited {
			out, limited = slices.Clone(this), true
			continue
		}
		out = slices.DeleteFunc(out, func(v any) bool {
			return !slices.ContainsFunc(this, func(w any) bool { return sameJSON(v, w) })
		})
	}
	return out, limited
}

// Branches reports whether a schema of the Node has applicators whose
// schemas apply to only some values: anyOf, oneOf, not, if, then, else or
// dependentSchemas. The shape of a value such a Node describes depends on
// the value.
func (n Node) Branches() bool {
	for _, obj := range n.objects {
		for _, k := range []string{"anyOf", "oneOf", "not", "if", "then", "else", "dependentSchemas"} {
			if _, ok := obj[k]; ok {
				return true
			}
		}
	}
	return false
}

// NullAllowed reports whether a member whose value is null may be valid
// where the Node describes it. A Node without schemas allows it, so that
// validation reports the member itself.
func (n Node) NullAllowed() bool { return n.allows("null") }

// OnlyStrings reports whether a string may be valid where the Node describes it, and
// no other value than null.
func (n Node) OnlyStrings() bool {
	return n.allows("string") && !slices.ContainsFunc([]string{"boolean", "number", "array", "object"}, n.allows)
}

// allows reports whether a value of the JSON type typ, where number stands for integer
// too, may be valid where the Node describes it.
func (n Node) allows(typ string) bool {
	return all(n.ptrs, func(p string) bool { return n.s.allows(p, typ, map[string]bool{}) })
}

// allows reports whether the schema at ptr alone may accept a value of the
// JSON type typ, by its type, const and enum and by the branches of its anyOf
// and oneOf. It errs towards true; validation decides in the end.
func (s *Schema) allows(ptr, typ string, seen map[string]bool) bool {
	if seen[ptr] {
		return true
	}
	seen[ptr] = true
	switch v := s.doc.schemas[ptr].(type) {
	case bool:
		return v
	case map[string]any:
		if t, ok := v["type"]; ok && !typeAllows(t, typ) {
			return false
		}
		if hasKey(v, "const") && typeOf(v["const"]) != typ {
			return false
		}
		if e, ok := v["enum"].([]any); ok && !slices.ContainsFunc(e, func(v any) bool { return typeOf(v) == typ }) {
			return false
		}
		for _, k := range []string{"anyOf", "oneOf"} {
			branches, ok := v[k].([]any)
			if !ok {
				continue
			}
			some := false
			for i := range branches {
				b := s.node([]string{ptr + "/" + k + "/" + strconv.Itoa(i)})
				if all(b.ptrs, func(p string) bool { return s.allows(p, typ, seen) }) {
					some = true
					break
				}
			}
			if !some {
				return false
			}
		}
	}
	return true
}

// typeAllows reports whether t, the value of the keyword type, names typ.
func typeAllows(t any, typ string) bool {
	names, ok := t.([]any)
	if !ok {
		names = []any{t}
	}
	return slices.Contains(names, any(typ)) || typ == "number" && slices.Contains(names, any("integer"))
}

// typeOf returns the JSON type of v, a value in the value model.
func typeOf(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	}
	return "number"
}

func all(ptrs []string, f func(string) bool) bool {
	for _, p := range ptrs {
		if !f(p) {
			return false
		}
	}
	return true
}

func hasKey(m map[string]any, k string) bool {
	_, ok := m[k]
	return ok
}

// sameJSON reports whether a and b are the same JSON value. Numbers are the
// same when their canonical forms are.
func sameJSON(a, b any) bool {
	ja, errA := jcs.Marshal(a)
	jb, errB := jcs.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(ja, jb)
}
