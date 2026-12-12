package packages

import (
	"encoding/json/jsontext"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/manifest"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/yamlval"
)

// packageFields are the fields of a Package that the short form writes under
// package, besides its name.
var packageFields = []string{"version", "description", "license", "repository"}

// shortForm reads the short form in d as the Package manifest it stands
// for: package.name becomes metadata.name, and the other fields of package
// and the root keys become the spec, where the schema of the Package checks
// them.
func shortForm(d *yamlval.Document) (manifest.Manifest, yamlval.Errors) {
	var errs yamlval.Errors
	spec := map[string]any{}
	name := packageName(d, spec, &errs)
	for _, k := range slices.Sorted(maps.Keys(d.Value)) {
		at := d.Position(string(jsontext.Pointer("").AppendToken(k)))
		switch {
		case k == "package":
		case k == "name" || slices.Contains(packageFields, k):
			errs.Add(at, fmt.Sprintf("%q is a field of package; write it under package", k))
		case k == "apiVersion" || k == "kind":
			errs.Add(at, "a manifest needs both apiVersion and kind; a document without them is the short form")
		default:
			spec[k] = d.Value[k]
		}
	}
	if len(errs) > 0 {
		return manifest.Manifest{}, errs
	}
	return manifest.New(object.Object{
		APIVersion: kinds.APIVersion,
		Kind:       kinds.Package,
		Metadata:   object.Meta{Name: name},
		Spec:       spec,
	}, manifest.NewSource(d, shortFormPointer)), nil
}

// packageName reads package in the short form d: it returns package.name
// and copies the other fields of package to spec.
func packageName(d *yamlval.Document, spec map[string]any, errs *yamlval.Errors) string {
	v, ok := d.Value["package"]
	if !ok {
		errs.Add(d.Position(""), "the short form of a Package must have package.name and package.version")
		return ""
	}
	pkg, ok := v.(map[string]any)
	if !ok {
		errs.Add(d.Position("/package"), "package must be a mapping with the name and version of the Package")
		return ""
	}
	name := ""
	for _, k := range slices.Sorted(maps.Keys(pkg)) {
		at := d.Position(string(jsontext.Pointer("/package").AppendToken(k)))
		switch {
		case k == "name":
			s, isString := pkg[k].(string)
			if !isString {
				errs.Add(at, "package.name must be a string")
				continue
			}
			name = s
		case slices.Contains(packageFields, k):
			spec[k] = pkg[k]
		default:
			errs.Add(at, fmt.Sprintf("unknown field %q of package; package has name, %s", k, strings.Join(packageFields, ", ")))
		}
	}
	if _, ok := pkg["name"]; !ok {
		errs.Add(d.Position("/package"), `missing required field "name" of package`)
	}
	return name
}

// shortFormPointer maps a JSON Pointer within the Package manifest that the
// short form stands for to the pointer of the same value in the short form.
func shortFormPointer(ptr string) string {
	switch {
	case ptr == "/metadata/name":
		return "/package/name"
	case ptr == "/metadata" || strings.HasPrefix(ptr, "/metadata/"), ptr == "/spec":
		return "/package"
	case strings.HasPrefix(ptr, "/spec/"):
		rest := strings.TrimPrefix(ptr, "/spec")
		key, _, _ := strings.Cut(rest[1:], "/")
		if slices.Contains(packageFields, key) {
			return "/package" + rest
		}
		return rest
	}
	return ""
}
