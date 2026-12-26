package workspace

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/manifest"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/similar"
	"github.com/up1x/up1x/kernel/yamlval"
)

// formatVersion is the only version of the short form, written up1x: 1.
const formatVersion = 1

// projectFields are the fields of a Project that the short form writes under
// project, besides its name.
var projectFields = []string{"description", "repository", "homepage", "license", "authors", "timezone", "profile", "privilege"}

// IsProjectField reports whether the short form writes the field k of the
// spec of a Project under project, rather than at its root.
func IsProjectField(k string) bool {
	return slices.Contains(projectFields, k)
}

// rootFields are the fields of a Project that the short form writes at its
// root.
var rootFields = []string{"groups", "packages", "include", "policies", "traits"}

// RootKeys returns the keys that the short form has at its root besides the
// shorthand keys of the kinds.
func RootKeys() []string { return slices.Concat([]string{"up1x", "project"}, rootFields) }

// shortForm reads the short form in d, the first document of the entry
// file, as the Project manifest it stands for: project.name becomes
// metadata.name, and the other fields of project, the root fields and the
// shorthand keys become the spec.
func (l *loader) shortForm(d *yamlval.Document) {
	m := d.Value
	ok := l.checkFormatVersion(d)
	name, nameOK := l.projectName(d)
	spec := map[string]any{}
	if project, isMap := m["project"].(map[string]any); isMap {
		for _, k := range slices.Sorted(maps.Keys(project)) {
			switch {
			case k == "name":
			case slices.Contains(projectFields, k):
				spec[k] = project[k]
			default:
				l.add(d.Position("/project/"+escape(k)), fmt.Sprintf("unknown field %q of project; project has name, %s", k, strings.Join(projectFields, ", "))+similar.Suggest(k, append([]string{"name"}, projectFields...)))
				ok = false
			}
		}
	}
	for _, k := range slices.Sorted(maps.Keys(m)) {
		at := d.Position("/" + escape(k))
		switch {
		case k == "up1x" || k == "project":
		case slices.Contains(rootFields, k):
			spec[k] = m[k]
		case k == "name" || slices.Contains(projectFields, k):
			l.add(at, fmt.Sprintf("%q is a field of project; write it under project", k))
			ok = false
		case k == "apiVersion" || k == "kind":
			l.add(at, "a manifest needs both apiVersion and kind; a document without them is the short form")
			ok = false
		case kinds.IsReservedKey(k):
			l.add(at, fmt.Sprintf("%q is a reserved key and cannot be a shorthand key", k))
			ok = false
		default:
			spec[k] = m[k]
		}
	}
	if !ok || !nameOK {
		return
	}
	l.setProject(manifest.New(object.Object{
		APIVersion: kinds.APIVersion,
		Kind:       kinds.Project,
		Metadata:   object.Meta{Name: name},
		Spec:       spec,
	}, manifest.NewSource(d, shortFormPointer)))
}

// checkFormatVersion reports whether the short form in d is written up1x: 1.
func (l *loader) checkFormatVersion(d *yamlval.Document) bool {
	v, ok := d.Value["up1x"]
	if !ok {
		l.add(d.Position(""), fmt.Sprintf("the short form must have up1x: %d, the version of its format", formatVersion))
		return false
	}
	n, isNumber := v.(json.Number)
	if !isNumber {
		l.add(d.Position("/up1x"), fmt.Sprintf("up1x is the version of the format and must be the number %d", formatVersion))
		return false
	}
	if f, err := n.Float64(); err != nil || f != formatVersion {
		l.add(d.Position("/up1x"), fmt.Sprintf("version %s of the short form is not supported; this version of up1x reads version %d", n, formatVersion))
		return false
	}
	return true
}

// projectName returns project.name of the short form in d.
func (l *loader) projectName(d *yamlval.Document) (string, bool) {
	project, ok := d.Value["project"]
	if !ok {
		l.add(d.Position(""), `the short form must have project.name, the name of the Project`)
		return "", false
	}
	pm, ok := project.(map[string]any)
	if !ok {
		l.add(d.Position("/project"), "project must be a mapping with the name of the Project")
		return "", false
	}
	v, ok := pm["name"]
	if !ok {
		l.add(d.Position("/project"), `missing required field "name" of project`)
		return "", false
	}
	name, ok := v.(string)
	if !ok {
		l.add(d.Position("/project/name"), "project.name must be a string")
		return "", false
	}
	return name, true
}

// shortFormPointer maps a JSON Pointer within the Project manifest that the
// short form stands for to the pointer of the same value in the short form.
func shortFormPointer(ptr string) string {
	switch {
	case ptr == "/metadata/name":
		return "/project/name"
	case ptr == "/metadata" || strings.HasPrefix(ptr, "/metadata/"):
		return "/project"
	case strings.HasPrefix(ptr, "/spec/"):
		rest := strings.TrimPrefix(ptr, "/spec")
		key, _, _ := strings.Cut(rest[1:], "/")
		if slices.Contains(projectFields, unescape(key)) {
			return "/project" + rest
		}
		return rest
	}
	return ""
}
