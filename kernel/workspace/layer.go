package workspace

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/internal/rootfile"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/manifest"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/yamlval"
)

// layerFile returns the layer that the file name at the root of a
// workspace is for, and whether it is a layer file: up1x.<layer>.yaml or
// up1x.<layer>.yml, other than the entry files up1x.yaml and up1x.yml.
func layerFile(name string) (layer string, ok bool) {
	stem, ok := strings.CutSuffix(name, ".yaml")
	if !ok {
		stem, ok = strings.CutSuffix(name, ".yml")
	}
	if !ok {
		return "", false
	}
	return strings.CutPrefix(stem, "up1x.")
}

// Layers returns the names of the layers of the workspace at root, sorted:
// each up1x.<layer>.yaml or up1x.<layer>.yml at its root. A layer name is
// a DNS-1123 label. A file whose name gives anything else, and a layer
// written with both extensions, are problems, returned together as a
// yamlval.Errors.
func Layers(root *os.Root) ([]string, error) {
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return nil, fmt.Errorf("read the root of the workspace: %w", err)
	}
	var errs yamlval.Errors
	files := map[string]string{}
	for _, e := range entries {
		name := e.Name()
		layer, ok := layerFile(name)
		if !ok || e.IsDir() {
			continue
		}
		if err := object.CheckName(layer); err != nil {
			errs.Add(yamlval.Position{File: name}, fmt.Sprintf("%s is not a layer file: the layer name %q must be lowercase letters, digits and dashes, starting and ending with a letter or digit, as in up1x.prod.yaml", name, layer))
			continue
		}
		if first, dup := files[layer]; dup {
			errs.Add(yamlval.Position{File: name}, fmt.Sprintf("layer %s is written in both %s and %s; keep one", layer, first, name))
			continue
		}
		files[layer] = name
	}
	if len(errs) > 0 {
		errs.Sort()
		return nil, errs
	}
	return slices.Sorted(maps.Keys(files)), nil
}

// LoadLayer reads the file of the layer name of the workspace at root and
// returns its Overlays, in the order of the file. A layer file holds
// Overlay manifests only. Problems are returned together as a
// yamlval.Errors sorted by file, line and column.
func LoadLayer(root *os.Root, name string) ([]manifest.Manifest, error) {
	layers, err := Layers(root)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(layers, name) {
		return nil, fmt.Errorf("the workspace has no layer %q; its layers are %s", name, listOrNone(layers))
	}
	file := "up1x." + name + ".yaml"
	data, err := rootfile.Read(root, file)
	if errors.Is(err, fs.ErrNotExist) {
		file = "up1x." + name + ".yml"
		data, err = rootfile.Read(root, file)
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", file, err)
	}
	docs, err := yamlval.Parse(file, data)
	if err != nil {
		return nil, err
	}
	var errs yamlval.Errors
	var out []manifest.Manifest
	declared := map[object.Key]yamlval.Position{}
	for i := range docs {
		d := &docs[i]
		if !manifest.Is(d.Value) {
			errs.Add(d.Position(""), "a layer file holds Overlay manifests only; this document has no apiVersion and kind")
			continue
		}
		m, problems := manifest.Decode(d)
		if len(problems) > 0 {
			errs = append(errs, problems...)
			continue
		}
		if m.Object.APIVersion != kinds.APIVersion || m.Object.Kind != kinds.Overlay {
			errs.Add(m.Position("/kind"), fmt.Sprintf("a layer file holds Overlays only; this manifest is of kind %s", m.Object.Kind))
			continue
		}
		if problems := m.Validate(); len(problems) > 0 {
			errs = append(errs, problems...)
			continue
		}
		key := m.Object.Key()
		if first, dup := declared[key]; dup {
			errs.Add(m.Position("/metadata/name"), fmt.Sprintf("Overlay %s is declared twice; it is first declared at %s", key.Name, first))
			continue
		}
		declared[key] = m.Position("/metadata/name")
		out = append(out, m)
	}
	if len(errs) > 0 {
		errs.Sort()
		return nil, errs
	}
	return out, nil
}

// listOrNone returns the names separated by commas, or "none".
func listOrNone(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}
