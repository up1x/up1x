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
	"github.com/up1x/up1x/kernel/value"
	"github.com/up1x/up1x/kernel/yamlval"
)

// Files are the objects declared in the root files of a workspace.
type Files struct {
	// Project is the one Project of the workspace. Its spec keeps the
	// shorthand keys, as a Project manifest writes them.
	Project manifest.Manifest
	// Manifests are the other manifests, in the order of Paths and, within
	// a file, of its documents.
	Manifests []manifest.Manifest
	// Shorthands are the objects written under the shorthand keys of the
	// Project, sorted by key and name.
	Shorthands []Shorthand
	// Paths are the root files that were read: the entry file, then the
	// included files in path order.
	Paths []string
	// Layers are the names of the layers of the workspace, sorted. Their
	// files are read only when a layer is active, with LoadLayer.
	Layers []string
}

// Shorthand is an object written under a shorthand key of the Project. Its
// kind is the kind whose Definition claims the key, known once the Packages
// of the workspace are installed.
type Shorthand struct {
	// Key is the shorthand key, such as webapps.
	Key string
	// Metadata holds the name of the item and the labels, annotations and
	// ownership it writes under its reserved key metadata.
	Metadata object.Meta
	// Spec is the item without its metadata.
	Spec map[string]any
	// KeyPosition is where Key is written.
	KeyPosition yamlval.Position
	src         manifest.Source
}

// Position returns where the value at the JSON Pointer ptr within the object
// that the item becomes is written: /metadata/name is the key of the item,
// and /spec/... is within the item.
func (s *Shorthand) Position(ptr string) yamlval.Position {
	return s.src.Position(ptr)
}

// Source returns where the item is written, as a source of the object it
// becomes.
func (s *Shorthand) Source() manifest.Source {
	return s.src
}

// Load reads the root files of the workspace at root, starting with entry,
// the path of the entry file relative to root. Problems in the files are
// returned together as a yamlval.Errors sorted by file, line and column. An
// entry file that cannot be read gives an error that wraps the cause.
func Load(root *os.Root, entry string) (*Files, error) {
	if !fs.ValidPath(entry) || entry == "." {
		return nil, fmt.Errorf("entry file %q is not a path within the workspace", entry)
	}
	data, err := rootfile.Read(root, entry)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", entry, err)
	}
	l := &loader{root: root, entry: entry, declared: map[object.Key]yamlval.Position{}}
	l.files.Paths = []string{entry}
	l.loadEntry(data)
	if l.project != nil {
		l.loadIncludes()
	}
	layers, err := Layers(root)
	if err != nil {
		l.addFileErrors(".", err)
	}
	l.files.Layers = layers
	if len(l.errs) > 0 {
		l.errs.Sort()
		return nil, l.errs
	}
	return &l.files, nil
}

// Manifests reads data, the content of the file name, as the manifests of objects that
// are sent to a workspace rather than declared in its files. It reports whether the file
// is an entry file instead, as it holds the short form or a Project, and then reads
// nothing more of it. The problems are returned together as those of Load.
func Manifests(name string, data []byte) (objs []object.Object, entry bool, err error) {
	docs, err := yamlval.Parse(name, data)
	if err != nil {
		return nil, false, err
	}
	l := &loader{entry: name, declared: map[object.Key]yamlval.Position{}}
	if len(docs) == 0 {
		l.add(yamlval.Position{File: name}, "the file declares no object")
	}
	for i := range docs {
		v := docs[i].Value
		api, _ := v["apiVersion"].(string)
		if !manifest.Is(v) || v["kind"] == kinds.Project && strings.HasPrefix(api, kinds.Group+"/") {
			return nil, true, nil
		}
	}
	for i := range docs {
		l.manifest(&docs[i], false)
	}
	for i := range l.files.Manifests {
		m := &l.files.Manifests[i]
		objs = append(objs, m.Object)
		if strings.HasPrefix(m.Object.APIVersion, kinds.Group+"/") {
			switch k := m.Object.Kind; k {
			case kinds.Policy, kinds.Role, kinds.RoleBinding:
				l.add(m.Position("/kind"), k+" objects count only in the files of the workspace; put this one in up1x.yaml, or in a file that its include names")
			}
		}
	}
	if len(l.errs) > 0 {
		l.errs.Sort()
		return nil, false, l.errs
	}
	return objs, false, nil
}

// loader holds what Load has read so far.
type loader struct {
	root  *os.Root
	entry string
	files Files
	// project is the Project once one is declared, valid or not.
	project *manifest.Manifest
	// shortFormSeen is set once the entry file starts with the short form,
	// whether or not it gives a Project.
	shortFormSeen bool
	// declared maps each object to the position of its name.
	declared map[object.Key]yamlval.Position
	errs     yamlval.Errors
}

func (l *loader) add(pos yamlval.Position, msg string) {
	l.errs.Add(pos, msg)
}

// addFileErrors adds the problems of a file that yamlval could not read.
func (l *loader) addFileErrors(file string, err error) {
	if list, ok := errors.AsType[yamlval.Errors](err); ok {
		l.errs = append(l.errs, list...)
		return
	}
	l.add(yamlval.Position{File: file}, err.Error())
}

func (l *loader) loadEntry(data []byte) {
	docs, err := yamlval.Parse(l.entry, data)
	if err != nil {
		l.addFileErrors(l.entry, err)
		return
	}
	for i := range docs {
		d := &docs[i]
		switch {
		case manifest.Is(d.Value):
			l.manifest(d, true)
		case i == 0:
			l.shortFormSeen = true
			l.shortForm(d)
		default:
			l.add(d.Position(""), "a document without apiVersion and kind is the short form, which only the first document of the entry file may be")
		}
	}
	if l.project == nil && !l.shortFormSeen {
		l.add(yamlval.Position{File: l.entry}, "the entry file declares no Project; start it with the short form, up1x: 1 and project.name, or write a Project manifest")
	}
}

func (l *loader) loadInclude(file string, data []byte) {
	docs, err := yamlval.Parse(file, data)
	if err != nil {
		l.addFileErrors(file, err)
		return
	}
	for i := range docs {
		d := &docs[i]
		if !manifest.Is(d.Value) {
			l.add(d.Position(""), "an included file holds manifests only; this document has no apiVersion and kind")
			continue
		}
		l.manifest(d, false)
	}
}

// manifest reads the manifest in d, a document of the entry file or of an
// included file.
func (l *loader) manifest(d *yamlval.Document, inEntry bool) {
	m, errs := manifest.Decode(d)
	if len(errs) > 0 {
		l.errs = append(l.errs, errs...)
		return
	}
	obj := m.Object
	if !strings.HasPrefix(obj.APIVersion, kinds.Group+"/") {
		l.pluginKind(&m)
		return
	}
	switch obj.Kind {
	case kinds.Project:
		if !inEntry {
			l.add(m.Position("/kind"), "the Project is declared only in the entry file")
			return
		}
		l.setProject(m)
		return
	case kinds.Definition:
		l.add(m.Position("/kind"), "Definitions come only from Packages; put this one in the up1x-package.yaml of a folder, after the lines \"package: { name: <name>, version: 0.1.0 }\" and \"---\", and list the folder under packages")
		return
	case kinds.Package:
		l.add(m.Position("/kind"), "a Package is declared in its own up1x-package.yaml; list it under packages to use it")
		return
	case kinds.Run, kinds.Input, kinds.Plugin:
		l.add(m.Position("/kind"), obj.Kind+" objects are written by the kernel and cannot be declared in a file")
		return
	}
	if l.validate(&m) {
		l.declare(&m)
	}
	l.files.Manifests = append(l.files.Manifests, m)
}

// pluginKind checks what makes the identity of a manifest of a plugin kind.
// The rest is checked against the Definition of the kind.
func (l *loader) pluginKind(m *manifest.Manifest) {
	errs := m.CheckIdentity()
	if len(errs) == 0 {
		l.declare(m)
	}
	l.errs = append(l.errs, errs...)
	l.files.Manifests = append(l.files.Manifests, *m)
}

// validate validates a manifest of a kernel kind and reports whether it is
// valid.
func (l *loader) validate(m *manifest.Manifest) bool {
	errs := m.Validate()
	l.errs = append(l.errs, errs...)
	return len(errs) == 0
}

// declare records the identity of m and reports a second declaration of the
// same object.
func (l *loader) declare(m *manifest.Manifest) {
	key := m.Object.Key()
	pos := m.Position("/metadata/name")
	if first, dup := l.declared[key]; dup {
		l.add(pos, fmt.Sprintf("%s %s is declared twice; it is first declared at %s", key.Kind, key.Name, first))
		return
	}
	l.declared[key] = pos
}

// setProject records the Project of the workspace, validates it, and reads
// the objects under its shorthand keys.
func (l *loader) setProject(m manifest.Manifest) {
	if l.project != nil {
		l.add(m.Position("/metadata/name"), fmt.Sprintf("a workspace has exactly one Project; the first is declared at %s", l.project.Position("/metadata/name")))
		return
	}
	l.files.Project = m
	l.project = &l.files.Project
	if l.validate(l.project) {
		l.shorthands()
	}
}

// shorthands reads the objects under the shorthand keys of the valid
// Project.
func (l *loader) shorthands() {
	spec := l.project.Object.Spec
	for _, key := range slices.Sorted(maps.Keys(spec)) {
		if kinds.IsReservedKey(key) {
			continue
		}
		items, _ := spec[key].(map[string]any)
		for _, name := range slices.Sorted(maps.Keys(items)) {
			item, _ := items[name].(map[string]any)
			s := Shorthand{
				Key:         key,
				Metadata:    object.Meta{Name: name},
				Spec:        map[string]any{},
				KeyPosition: l.project.Position("/spec/" + escape(key)),
				src:         l.project.Source().Within(itemPointer("/spec/" + escape(key) + "/" + escape(name))),
			}
			for k, v := range item {
				if k != "metadata" {
					s.Spec[k] = v
				}
			}
			if meta, ok := item["metadata"]; ok {
				var reserved struct {
					Labels      map[string]string `json:"labels"`
					Annotations map[string]string `json:"annotations"`
					Ownership   object.Ownership  `json:"ownership"`
				}
				// The schema of the Project has checked the shape.
				if err := value.UnmarshalValue(meta, &reserved); err != nil {
					l.add(s.Position("/metadata"), err.Error())
					continue
				}
				s.Metadata.Labels = reserved.Labels
				s.Metadata.Annotations = reserved.Annotations
				s.Metadata.Ownership = reserved.Ownership
			}
			l.files.Shorthands = append(l.files.Shorthands, s)
		}
	}
}

// itemPointer maps pointers within the object that the item at prefix, a
// pointer within the Project, becomes: its name is the key of the item, its
// metadata is under the reserved key metadata, and its spec is the rest.
func itemPointer(prefix string) func(string) string {
	return func(ptr string) string {
		switch {
		case ptr == "/metadata/name":
			return prefix
		case ptr == "/metadata" || strings.HasPrefix(ptr, "/metadata/"):
			return prefix + ptr
		case strings.HasPrefix(ptr, "/spec/"):
			return prefix + strings.TrimPrefix(ptr, "/spec")
		}
		return prefix
	}
}

// escape escapes a reference token of a JSON Pointer.
func escape(tok string) string {
	return strings.ReplaceAll(strings.ReplaceAll(tok, "~", "~0"), "/", "~1")
}

// unescape reverses escape.
func unescape(tok string) string {
	return strings.ReplaceAll(strings.ReplaceAll(tok, "~1", "/"), "~0", "~")
}
