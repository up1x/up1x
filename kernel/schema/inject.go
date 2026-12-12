package schema

import "strconv"

// inject returns a copy of the schema doc that forbids unevaluated
// properties at the root and at every schema directly under properties,
// patternProperties, additionalProperties, items or prefixItems, when that
// schema or a schema that applies in place with it declares properties or
// patternProperties, and the schema itself sets neither
// additionalProperties nor unevaluatedProperties.
//
// The roots of in-place subschemas and of $defs entries are left alone: a
// base schema extended through $ref or allOf cannot see the properties its
// extensions add, so forbidding unevaluated properties there would reject
// valid values. The known cost is that two in-place subschemas describing
// the same member object differently reject each other's properties.
//
// doc itself is not changed.
func (d *document) inject(doc any) any {
	return d.injected(doc, "", true, d.declaresProperties())
}

// injected returns a copy of the schema v at ptr. point reports whether ptr
// is a place where unevaluated properties may be forbidden.
func (d *document) injected(v any, ptr string, point bool, declares map[string]bool) any {
	obj, ok := v.(map[string]any)
	if !ok {
		return v
	}
	out := make(map[string]any, len(obj)+1)
	for k, val := range obj {
		sh, ok := applicators[k]
		if !ok {
			out[k] = val
			continue
		}
		out[k] = d.injectedApplicator(val, ptr+"/"+escape(k), sh, injectedUnder[k], declares)
	}
	_, additional := obj["additionalProperties"]
	_, unevaluated := obj["unevaluatedProperties"]
	if point && declares[ptr] && !additional && !unevaluated {
		out["unevaluatedProperties"] = false
	}
	return out
}

// injectedApplicator returns a copy of the value v of an applicator of
// shape sh at ptr.
func (d *document) injectedApplicator(v any, ptr string, sh shape, point bool, declares map[string]bool) any {
	switch val := v.(type) {
	case map[string]any:
		switch sh {
		case one:
			return d.injected(val, ptr, point, declares)
		case named:
			out := make(map[string]any, len(val))
			for name, item := range val {
				out[name] = d.injected(item, ptr+"/"+escape(name), point, declares)
			}
			return out
		case list:
		}
	case []any:
		if sh == list {
			out := make([]any, len(val))
			for i, item := range val {
				out[i] = d.injected(item, ptr+"/"+strconv.Itoa(i), point, declares)
			}
			return out
		}
	}
	return v
}

// declaresProperties returns the pointers of the schemas that declare
// properties or patternProperties themselves or through a schema that
// applies in place with them, followed through references and in-place
// applicators to any depth.
func (d *document) declaresProperties() map[string]bool {
	from := map[string][]string{}
	for ptr, targets := range d.inPlace {
		for _, t := range targets {
			from[t] = append(from[t], ptr)
		}
	}
	declares := map[string]bool{}
	var todo []string
	for ptr, v := range d.schemas {
		obj, ok := v.(map[string]any)
		if !ok {
			continue
		}
		_, props := obj["properties"]
		_, patterns := obj["patternProperties"]
		if props || patterns {
			declares[ptr] = true
			todo = append(todo, ptr)
		}
	}
	for len(todo) > 0 {
		ptr := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		for _, p := range from[ptr] {
			if !declares[p] {
				declares[p] = true
				todo = append(todo, p)
			}
		}
	}
	return declares
}
