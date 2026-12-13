package schema

import (
	"maps"
	"slices"
	"strconv"
)

// navigation are the applicators through which Nodes reach the values
// inside the value they describe, with allOf, whose schemas always apply
// to the same value.
var navigation = []string{"properties", "patternProperties", "additionalProperties", "prefixItems", "items", "allOf"}

// branchApplicators are the applicators whose schemas apply to only some
// values, which Nodes leave out.
var branchApplicators = []string{"anyOf", "oneOf", "not", "if", "then", "else", "dependentSchemas"}

// placement says which schemas of a document the Nodes see.
type placement struct {
	// placed holds the schemas that Nodes reach from the root.
	placed map[string]bool
	// branched holds the schemas that a branch leads to: those under
	// anyOf, oneOf, not, if, then, else or dependentSchemas, and those that
	// they refer to, to any depth.
	branched map[string]bool
}

// Placed reports whether the schema at the JSON Pointer ptr within the
// document is part of the Nodes of the schema, so that what it says about
// a value is seen wherever a Node is: Nodes reach it from the root through
// properties, patternProperties, additionalProperties, prefixItems, items,
// allOf, $ref and $dynamicRef, and no anyOf, oneOf, not, if, then, else or
// dependentSchemas leads to it. A schema under contains, propertyNames,
// unevaluatedItems, unevaluatedProperties or contentSchema, and a $defs
// entry that no reference reaches, are not placed either.
func (s *Schema) Placed(ptr string) bool {
	pl := s.placement()
	return pl.placed[ptr] && !pl.branched[ptr]
}

func (s *Schema) placement() *placement {
	s.placeOnce.Do(func() { s.place = s.doc.placement() })
	return s.place
}

// placement finds the schemas that Nodes reach and those that branches
// lead to.
func (d *document) placement() *placement {
	pl := &placement{placed: map[string]bool{}, branched: map[string]bool{}}
	reach := func(set map[string]bool, through []string) func(string) {
		var visit func(string)
		visit = func(ptr string) {
			if _, ok := d.schemas[ptr]; !ok || set[ptr] {
				return
			}
			set[ptr] = true
			for _, t := range d.targets[ptr] {
				visit(t)
			}
			for _, c := range d.children(ptr, through) {
				visit(c)
			}
		}
		return visit
	}
	reach(pl.placed, navigation)("")
	all := slices.Sorted(maps.Keys(applicators))
	branch := reach(pl.branched, all)
	for _, ptr := range slices.Sorted(maps.Keys(d.schemas)) {
		for _, c := range d.children(ptr, branchApplicators) {
			branch(c)
		}
	}
	return pl
}

// children returns the pointers of the schemas that the applicators ks of
// the schema at ptr hold.
func (d *document) children(ptr string, ks []string) []string {
	obj, ok := d.schemas[ptr].(map[string]any)
	if !ok {
		return nil
	}
	var out []string
	for _, k := range ks {
		v, ok := obj[k]
		if !ok {
			continue
		}
		at := ptr + "/" + escape(k)
		switch sh := applicators[k]; val := v.(type) {
		case map[string]any:
			if sh == named {
				for _, name := range slices.Sorted(maps.Keys(val)) {
					out = append(out, at+"/"+escape(name))
				}
			} else {
				out = append(out, at)
			}
		case []any:
			for i := range val {
				out = append(out, at+"/"+strconv.Itoa(i))
			}
		default:
			out = append(out, at)
		}
	}
	return out
}
