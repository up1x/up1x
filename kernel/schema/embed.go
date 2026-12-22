package schema

import (
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// Embed returns the schema as part of another document, at the JSON Pointer
// at, for a validator that knows JSON Schema 2020-12 but not the rules of
// up1x: the fields that no schema describes are forbidden in writing, the
// references lead to where the schemas are in that document, and what only
// up1x reads, the x-up1x-* keywords and the formats up1x-*, is left out.
//
// The result describes a value as a file writes it, before it is rendered. A
// field whose default Normalize fills in is not required. When template is not
// empty, it is the pointer in that document of the schema of a ${...} template,
// which each value inside then matches too, but for those marked
// x-up1x-template: false. As a template may match several branches of a oneOf,
// such a oneOf becomes an anyOf.
//
// shortcut: a $dynamicRef becomes a $ref to where it leads from its own
// schema; keep it once a kind extends a schema through a $dynamicAnchor.
func (s *Schema) Embed(at, template string) any {
	e := &embedding{
		d: s.doc, template: template, moved: map[string]string{},
		declares: s.doc.declaresProperties(), filled: s.filled(), rendered: map[string]bool{},
	}
	if template != "" {
		s.markRendered("", e.rendered)
	}
	out := e.schema(s.doc.inject(s.doc.schemas[""]), "", false)
	// A template moves the schema it is an alternative to, so the
	// references are written once it is known which schemas moved.
	for _, r := range e.refs {
		r.schema["$ref"] = "#" + (&url.URL{Fragment: at + e.place(r.target)}).EscapedFragment()
	}
	return out
}

// embedding is what Embed knows while it walks a document.
type embedding struct {
	d        *document
	template string
	declares map[string]bool
	// filled holds, by the pointer of a schema, the names it requires that
	// have a default.
	filled map[string]map[string]bool
	// rendered holds the schemas whose values a template may stand for.
	rendered map[string]bool
	// moved maps the pointer of a schema or of a oneOf that moved to what
	// takes the place of its last token.
	moved map[string]string
	refs  []embeddedRef
}

// embeddedRef is a schema whose $ref leads to the schema at target.
type embeddedRef struct {
	schema map[string]any
	target string
}

// schema returns the schema v, which has what inject adds, as Embed gives it.
// field reports whether it describes a value inside the one the document
// describes.
func (e *embedding) schema(v any, ptr string, field bool) any {
	obj, ok := v.(map[string]any)
	if !ok {
		return v
	}
	out := make(map[string]any, len(obj))
	for k, val := range obj {
		format, _ := val.(string)
		switch {
		case k == "$schema" || k == "$id" || k == "$anchor" || k == "$dynamicAnchor" || k == "$vocabulary",
			k == "$ref" || k == "$dynamicRef",
			strings.HasPrefix(k, extensionPrefix),
			k == "format" && strings.HasPrefix(format, "up1x-"):
			continue
		}
		out[k] = val
		if sh, ok := applicators[k]; ok {
			out[k] = mapSchemas(val, ptr+"/"+escape(k), sh, func(v any, at string) any {
				return e.schema(v, at, injectedUnder[k])
			})
		}
	}
	for i, target := range e.d.targets[ptr] {
		holder := out
		if i > 0 {
			holder = map[string]any{}
			all, _ := out["allOf"].([]any)
			out["allOf"] = append(all, holder)
		}
		holder["$ref"] = target
		e.refs = append(e.refs, embeddedRef{schema: holder, target: target})
	}
	e.closed(out, ptr)
	if required, ok := out["required"].([]any); ok {
		out["required"] = slices.DeleteFunc(slices.Clone(required), func(name any) bool {
			s, _ := name.(string)
			return e.filled[ptr][s]
		})
	}
	if !e.rendered[ptr] {
		return out
	}
	e.anyBranch(out, ptr)
	if !field || anyString(out) {
		return out
	}
	e.moved[ptr] = ptr[strings.LastIndex(ptr, "/"):] + "/anyOf/0"
	either := map[string]any{"anyOf": []any{out, map[string]any{"$ref": "#" + (&url.URL{Fragment: e.template}).EscapedFragment()}}}
	if d, ok := out["description"]; ok {
		either["description"] = d
	}
	return either
}

// closed writes the unevaluatedProperties that inject added as
// additionalProperties where the two mean the same, as more editors know it.
func (e *embedding) closed(out map[string]any, ptr string) {
	written, _ := e.d.schemas[ptr].(map[string]any)
	if out["unevaluatedProperties"] != false || hasKey(written, "unevaluatedProperties") ||
		slices.ContainsFunc(e.d.inPlace[ptr], func(p string) bool { return e.declares[p] }) {
		return
	}
	delete(out, "unevaluatedProperties")
	out["additionalProperties"] = false
}

// anyBranch turns the oneOf of out, the schema at ptr, into an anyOf.
func (e *embedding) anyBranch(out map[string]any, ptr string) {
	branches, ok := out["oneOf"]
	if !ok {
		return
	}
	delete(out, "oneOf")
	if !hasKey(out, "anyOf") {
		out["anyOf"] = branches
		e.moved[ptr+"/oneOf"] = "/anyOf"
		return
	}
	all, _ := out["allOf"].([]any)
	out["allOf"] = append(all, map[string]any{"anyOf": branches})
	e.moved[ptr+"/oneOf"] = "/allOf/" + strconv.Itoa(len(all)) + "/anyOf"
}

// filled returns, by the pointer of each schema that always applies, the
// names it requires that Normalize fills in when they are missing.
func (s *Schema) filled() map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for ptr := range s.placement().placed {
		n := s.At(ptr)
		for at, obj := range n.objects {
			required, _ := obj["required"].([]any)
			for _, r := range required {
				name, _ := r.(string)
				if _, ok := n.Property(name).Default(); ok {
					if out[at] == nil {
						out[at] = map[string]bool{}
					}
					out[at][name] = true
				}
			}
		}
	}
	return out
}

// templateFlag is the keyword whose value false keeps the strings of a field
// as they are written.
const templateFlag = extensionPrefix + "template"

// markRendered adds to out the schema at ptr and those it leads to whose
// values a template may stand for. The schemas under if and not choose what
// applies, so a template never satisfies them by itself.
func (s *Schema) markRendered(ptr string, out map[string]bool) {
	if _, ok := s.doc.schemas[ptr]; !ok || out[ptr] || slices.Contains(s.At(ptr).Keyword(templateFlag), any(false)) {
		return
	}
	out[ptr] = true
	for _, t := range s.doc.targets[ptr] {
		s.markRendered(t, out)
	}
	for _, c := range s.doc.children(ptr, []string{
		"properties", "patternProperties", "additionalProperties", "prefixItems", "items",
		"allOf", "anyOf", "oneOf", "then", "else", "dependentSchemas",
	}) {
		s.markRendered(c, out)
	}
}

// anyString reports whether the schema obj accepts every string, and so
// every template.
func anyString(obj map[string]any) bool {
	for _, k := range []string{
		"$ref", "allOf", "anyOf", "oneOf", "not", "if", "enum", "const", "pattern", "format", "minLength", "maxLength",
	} {
		if hasKey(obj, k) {
			return false
		}
	}
	switch t := obj["type"].(type) {
	case string:
		return t == "string"
	case []any:
		return slices.Contains(t, any("string"))
	}
	return true
}

// place returns where the schema at the pointer ptr of the document is after
// the walk.
func (e *embedding) place(ptr string) string {
	var in, out string
	for tok := range strings.SplitSeq(strings.TrimPrefix(ptr, "/"), "/") {
		if ptr == "" {
			break
		}
		in += "/" + tok
		if to, ok := e.moved[in]; ok {
			out += to
		} else {
			out += "/" + tok
		}
	}
	return out
}
