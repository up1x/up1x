package packages

import (
	"fmt"
	"maps"
	"strings"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/manifest"
	"github.com/up1x/up1x/kernel/yamlval"
)

// decodeInFull decodes the document d as a manifest, as manifest.Decode does. What
// a Definition leaves out, as it follows from the rest of it, is filled in first.
func decodeInFull(d *yamlval.Document) (manifest.Manifest, yamlval.Errors) {
	var errs yamlval.Errors
	pointer := func(ptr string) string { return ptr }
	spec, _ := d.Value["spec"].(map[string]any)
	api, written := d.Value["apiVersion"]
	if spec != nil && d.Value["kind"] == kinds.Definition && (!written || api == kinds.APIVersion) {
		pointer = fillDefinition(d, spec, &errs)
	}
	if len(errs) > 0 {
		return manifest.Manifest{}, errs
	}
	m, errs := manifest.Decode(d)
	return manifest.New(m.Object, manifest.NewSource(d, pointer)), errs
}

// fillDefinition writes into spec, that of the Definition in d, the fields that it
// leaves out: group is the end of its name, versions the one version v1 with schema as
// the schema of the spec, owner compose when it has children or steps, and
// defaultAction its only action. It returns what maps a JSON Pointer within the
// Definition to that of the same value in d.
func fillDefinition(d *yamlval.Document, spec map[string]any, errs *yamlval.Errors) func(string) string {
	_, hasGroup := spec["group"]
	if !hasGroup {
		meta, _ := d.Value["metadata"].(map[string]any)
		if name, ok := meta["name"].(string); ok {
			_, group, dot := strings.Cut(name, ".")
			if !dot {
				errs.Add(d.Position("/metadata/name"), fmt.Sprintf("the name of a Definition is <plural>.<group>, such as lamps.lamp.example.com, not %q", name))
			}
			spec["group"] = group
		}
	}
	written, hasSchema := spec["schema"]
	_, hasVersions := spec["versions"]
	switch {
	case hasSchema && hasVersions:
		errs.Add(d.Position("/spec/schema"), "a Definition has schema or versions, not both: schema is the schema of the spec in its one version, v1; with versions, write it as schema.spec of the version")
	case hasSchema:
		if s, ok := written.(map[string]any); ok {
			full := map[string]any{"type": "object"}
			maps.Copy(full, s)
			written = full
		}
		delete(spec, "schema")
		spec["versions"] = []any{map[string]any{"name": "v1", "schema": map[string]any{"spec": written}}}
	case !hasVersions:
		spec["versions"] = []any{map[string]any{"name": "v1"}}
	}
	fillActions(spec)

	return func(ptr string) string {
		rest, inSchema := strings.CutPrefix(ptr, "/spec/versions/0/schema/spec")
		switch {
		case hasSchema && inSchema:
			return "/spec/schema" + rest
		case hasSchema && strings.HasPrefix(ptr, "/spec/versions"):
			return "/spec/schema"
		case !hasGroup && ptr == "/spec/group":
			return "/metadata/name"
		}
		return ptr
	}
}

// fillActions writes the owner and the defaultAction that follow from the children
// and the actions of spec, that of a Definition. An Interface has neither, and a kind
// that holds data has no actions.
func fillActions(spec map[string]any) {
	if spec["abstract"] == true {
		return
	}
	actions, _ := spec["actions"].([]any)
	_, composes := spec["compose"]
	for _, v := range actions {
		a, _ := v.(map[string]any)
		composes = composes || a["steps"] != nil || a["finally"] != nil
	}
	if _, ok := spec["owner"]; !ok && composes {
		spec["owner"] = map[string]any{"compose": true}
	}
	owner, _ := spec["owner"].(map[string]any)
	if _, ok := spec["defaultAction"]; ok || len(actions) != 1 || owner["data"] == true {
		return
	}
	only, _ := actions[0].(map[string]any)
	name, ok := only["name"].(string)
	lifecycle, _ := spec["lifecycle"].(map[string]any)
	for _, l := range lifecycle {
		ok = ok && l != name
	}
	if ok {
		spec["defaultAction"] = name
	}
}
