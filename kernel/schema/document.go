package schema

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/up1x/up1x/kernel/jcs"
)

// draft2020 is the only value $schema may have.
const draft2020 = "https://json-schema.org/draft/2020-12/schema"

// baseURI names a schema document that has no $id of its own. It is never
// loaded: no reference may leave the document.
const baseURI = "up1x:///schema.json"

// document is a schema document with an index of its schemas and of the
// references between them, built before the schema is compiled.
type document struct {
	// schemas holds every value at a schema position by its JSON Pointer.
	schemas map[string]any
	// resources maps the URI of each schema resource to the pointer of its
	// root.
	resources map[string]string
	// anchors maps a resource URI and an anchor name to the pointer of the
	// schema that declares it.
	anchors map[string]map[string]string
	// inPlace maps the pointer of a schema to the pointers of the schemas
	// that apply to the same value: its in-place applicators and the
	// targets of its references.
	inPlace map[string][]string
	// targets maps the pointer of a schema to the pointers of the schemas its
	// references name.
	targets map[string][]string
	refs    []reference
	errs    problems
}

// reference is a $ref or $dynamicRef, resolved once every resource and
// anchor of the document is known.
type reference struct {
	// at is the pointer of the schema that holds the reference.
	at      string
	keyword string
	value   string
	base    string
}

// analyze indexes doc and collects what is wrong with it before it is
// compiled: keywords, $schema, format names, numbers and references.
func analyze(doc any) *document {
	d := &document{
		schemas:   map[string]any{},
		resources: map[string]string{},
		anchors:   map[string]map[string]string{},
		inPlace:   map[string][]string{},
		targets:   map[string][]string{},
	}
	checkNumbers(doc, "", d.errs.add)
	d.walk(doc, "", baseURI)
	d.resolveRefs()
	return d
}

// walk indexes the schema v at ptr, whose base URI is base, and every
// schema inside it.
func (d *document) walk(v any, ptr, base string) {
	d.schemas[ptr] = v
	obj, ok := v.(map[string]any)
	if !ok {
		if ptr == "" {
			d.resources[base] = ptr
		}
		return
	}
	base = d.resource(obj, ptr, base)
	for _, k := range slices.Sorted(maps.Keys(obj)) {
		at := ptr + "/" + escape(k)
		if msg := keywordProblem(k); msg != "" {
			d.errs.add(at, msg)
			continue
		}
		d.keyword(obj, k, ptr, base)
		sh, ok := applicators[k]
		if !ok {
			continue
		}
		d.walkApplicator(obj[k], at, base, sh)
	}
	for _, k := range inPlaceApplicators {
		d.addInPlace(ptr, obj[k], ptr+"/"+k, applicators[k])
	}
}

// walkApplicator walks the schemas that the value v of an applicator of
// shape sh holds at ptr. A value of the wrong shape holds none; checking
// the schema against the metaschema reports it.
func (d *document) walkApplicator(v any, ptr, base string, sh shape) {
	switch val := v.(type) {
	case map[string]any:
		switch sh {
		case one:
			d.walk(val, ptr, base)
		case named:
			for _, name := range slices.Sorted(maps.Keys(val)) {
				d.walk(val[name], ptr+"/"+escape(name), base)
			}
		case list:
		}
	case []any:
		if sh == list {
			for i, item := range val {
				d.walk(item, ptr+"/"+strconv.Itoa(i), base)
			}
		}
	case bool:
		if sh == one {
			d.walk(val, ptr, base)
		}
	}
}

// addInPlace records the schemas of the in-place applicator value v at ptr
// as applying to the same value as the schema at from.
func (d *document) addInPlace(from string, v any, ptr string, sh shape) {
	switch val := v.(type) {
	case map[string]any:
		if sh == one {
			d.inPlace[from] = append(d.inPlace[from], ptr)
			return
		}
		for name := range val {
			d.inPlace[from] = append(d.inPlace[from], ptr+"/"+escape(name))
		}
	case []any:
		for i := range val {
			d.inPlace[from] = append(d.inPlace[from], ptr+"/"+strconv.Itoa(i))
		}
	}
}

// resource registers the schema obj at ptr as a schema resource when it has
// an $id or is the root, and returns its base URI.
func (d *document) resource(obj map[string]any, ptr, base string) string {
	id, ok := obj["$id"].(string)
	if ok {
		u, frag, err := join(base, id)
		switch {
		case err != nil:
			d.errs.add(ptr+"/$id", fmt.Sprintf("$id %s is not a URI reference: %v", quote(id), err))
			ok = false
		case frag != "":
			d.errs.add(ptr+"/$id", fmt.Sprintf("$id %s must not have a fragment", quote(id)))
			ok = false
		default:
			if first, dup := d.resources[u]; dup {
				d.errs.add(ptr+"/$id", fmt.Sprintf("$id %s is already the $id of %s", quote(id), where(first)))
				ok = false
			} else {
				base = u
			}
		}
	}
	if ok || ptr == "" {
		d.resources[base] = ptr
	}
	return base
}

// keyword checks the value of the keyword k of the schema obj at ptr, and
// records the anchors and references it declares.
func (d *document) keyword(obj map[string]any, k, ptr, base string) {
	at := ptr + "/" + escape(k)
	switch k {
	case "$schema":
		if obj[k] != draft2020 {
			d.errs.add(at, "$schema must be "+quote(draft2020)+" or left out")
		}
	case "format":
		if name, ok := obj[k].(string); ok {
			if msg := formatProblem(name); msg != "" {
				d.errs.add(at, msg)
			}
		}
	case "$anchor", "$dynamicAnchor":
		name, ok := obj[k].(string)
		if !ok {
			return
		}
		if d.anchors[base] == nil {
			d.anchors[base] = map[string]string{}
		}
		if first, dup := d.anchors[base][name]; dup && first != ptr {
			d.errs.add(at, fmt.Sprintf("anchor %s is already declared in %s", quote(name), where(first)))
			return
		}
		d.anchors[base][name] = ptr
	case "$ref", "$dynamicRef":
		if ref, ok := obj[k].(string); ok {
			d.refs = append(d.refs, reference{at: ptr, keyword: k, value: ref, base: base})
		}
	}
}

// resolveRefs checks that every reference names a schema of the document
// and records its target as applying in place.
func (d *document) resolveRefs() {
	for _, r := range d.refs {
		target, msg := d.target(r)
		if msg != "" {
			d.errs.add(r.at+"/"+escape(r.keyword), r.keyword+" "+quote(r.value)+" "+msg)
			continue
		}
		d.inPlace[r.at] = append(d.inPlace[r.at], target)
		d.targets[r.at] = append(d.targets[r.at], target)
	}
}

// target returns the pointer of the schema the reference r names, or why it
// names none.
func (d *document) target(r reference) (ptr, problem string) {
	u, frag, err := join(r.base, r.value)
	if err != nil {
		return "", fmt.Sprintf("is not a URI reference: %v", err)
	}
	root, ok := d.resources[u]
	if !ok {
		return "", "points outside this schema; references to other documents are not supported"
	}
	if frag != "" && !strings.HasPrefix(frag, "/") {
		if ptr, ok := d.anchors[u][frag]; ok {
			return ptr, ""
		}
		return "", "names no anchor of this schema"
	}
	ptr = root + frag
	if _, ok := d.schemas[ptr]; !ok {
		return "", "does not point to a schema in this document"
	}
	return ptr, ""
}

// join resolves the URI reference ref against base the way the validator
// does, and returns the URI without its fragment and the fragment, decoded.
func join(base, ref string) (uri, fragment string, err error) {
	b, err := url.Parse(base)
	if err != nil {
		return "", "", err
	}
	ref, fragment, _ = strings.Cut(ref, "#")
	if fragment, err = url.PathUnescape(fragment); err != nil {
		return "", "", err
	}
	r, err := url.Parse(ref)
	if err != nil {
		return "", "", err
	}
	resolved := b.ResolveReference(r)
	// ResolveReference drops the opaque part of a base such as urn:a:b.
	if !r.IsAbs() && b.Opaque != "" {
		resolved.Opaque = b.Opaque
	}
	return resolved.String(), fragment, nil
}

// checkNumbers calls add for every number in v, at ptr, whose value a
// 64-bit float does not hold exactly.
func checkNumbers(v any, ptr string, add func(ptr, msg string)) {
	switch val := v.(type) {
	case json.Number:
		if err := jcs.CheckNumber(string(val)); err != nil {
			add(ptr, err.Error())
		}
	case map[string]any:
		for k, item := range val {
			checkNumbers(item, ptr+"/"+escape(k), add)
		}
	case []any:
		for i, item := range val {
			checkNumbers(item, ptr+"/"+strconv.Itoa(i), add)
		}
	}
}

// escape escapes a reference token of a JSON Pointer.
func escape(tok string) string {
	return strings.ReplaceAll(strings.ReplaceAll(tok, "~", "~0"), "/", "~1")
}

// where names the schema at ptr in an error message.
func where(ptr string) string {
	if ptr == "" {
		return "the root schema"
	}
	return "the schema at " + ptr
}

// quote quotes s for an error message.
func quote(s string) string {
	return strconv.Quote(s)
}
