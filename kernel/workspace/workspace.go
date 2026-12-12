package workspace

import (
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/value"
	"github.com/up1x/up1x/kernel/yamlval"
)

// Files are the objects declared in the root files of a workspace.
type Files struct {
	// Project is the one Project of the workspace. Its spec keeps the
	// shorthand keys, as a Project manifest writes them.
	Project Manifest
	// Manifests are the other manifests, in the order of Paths and, within
	// a file, of its documents.
	Manifests []Manifest
	// Shorthands are the objects written under the shorthand keys of the
	// Project, sorted by key and name.
	Shorthands []Shorthand
	// Paths are the root files that were read: the entry file, then the
	// included files in path order.
	Paths []string
}

// Manifest is an object declared in a root file.
type Manifest struct {
	Object object.Object
	src    source
}

// Position returns where the value at the JSON Pointer ptr within the object
// is written. For a value that is not written, such as a missing field, it
// returns the position of the nearest value around it.
func (m *Manifest) Position(ptr string) yamlval.Position {
	return m.src.position(ptr)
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
	src  source
}

// Position returns where the value at the JSON Pointer ptr within the object
// that the item becomes is written: /metadata/name is the key of the item,
// and /spec/... is within the item.
func (s *Shorthand) Position(ptr string) yamlval.Position {
	return s.src.position(ptr)
}

// source maps JSON Pointers within an object to positions in the document
// that declares it.
type source struct {
	doc *yamlval.Document
	// pointer maps a pointer within the object to a pointer within doc.
	pointer func(string) string
}

func (s source) position(ptr string) yamlval.Position {
	return s.doc.Position(s.pointer(ptr))
}

// within returns the source of a value inside the object, whose pointers f
// maps to pointers within the object.
func (s source) within(f func(string) string) source {
	return source{doc: s.doc, pointer: func(ptr string) string { return s.pointer(f(ptr)) }}
}

func identity(ptr string) string { return ptr }

// Load reads the root files of the workspace at root, starting with entry,
// the path of the entry file relative to root. Problems in the files are
// returned together as a yamlval.Errors sorted by file, line and column. An
// entry file that cannot be read gives an error that wraps the cause.
func Load(root *os.Root, entry string) (*Files, error) {
	if !fs.ValidPath(entry) || entry == "." {
		return nil, fmt.Errorf("entry file %q is not a path within the workspace", entry)
	}
	data, err := readFile(root, entry)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", entry, err)
	}
	l := &loader{root: root, entry: entry, declared: map[object.Key]yamlval.Position{}}
	l.files.Paths = []string{entry}
	l.loadEntry(data)
	if l.project != nil {
		l.loadIncludes()
	}
	if len(l.errs) > 0 {
		l.errs.Sort()
		return nil, l.errs
	}
	return &l.files, nil
}

// loader holds what Load has read so far.
type loader struct {
	root  *os.Root
	entry string
	files Files
	// project is the Project once one is declared, valid or not.
	project *Manifest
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
		case isManifest(d.Value):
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
		if !isManifest(d.Value) {
			l.add(d.Position(""), "an included file holds manifests only; this document has no apiVersion and kind")
			continue
		}
		l.manifest(d, false)
	}
}

// isManifest reports whether the document m is a manifest rather than the
// short form.
func isManifest(m map[string]any) bool {
	_, api := m["apiVersion"]
	_, kind := m["kind"]
	return api && kind
}

// manifest reads the manifest in d, a document of the entry file or of an
// included file.
func (l *loader) manifest(d *yamlval.Document, inEntry bool) {
	src := source{doc: d, pointer: identity}
	var obj object.Object
	if err := value.UnmarshalValue(d.Value, &obj); err != nil {
		ptr, msg := decodeProblem(err)
		l.add(d.Position(ptr), msg)
		return
	}
	m := Manifest{Object: obj, src: src}
	if !strings.HasPrefix(obj.APIVersion, kinds.Group+"/") {
		l.pluginKind(&m)
		return
	}
	switch obj.Kind {
	case kinds.Project:
		if !inEntry {
			l.add(src.position("/kind"), "the Project is declared only in the entry file")
			return
		}
		l.setProject(m)
		return
	case kinds.Definition:
		l.add(src.position("/kind"), "Definitions come only from Packages; declare a kind of the workspace in a local Package")
		return
	case kinds.Package:
		l.add(src.position("/kind"), "a Package is declared in its own up1x-package.yaml; list it under packages to use it")
		return
	case kinds.Run, kinds.Input, kinds.Plugin:
		l.add(src.position("/kind"), obj.Kind+" objects are written by the kernel and cannot be declared in a file")
		return
	}
	if l.validate(&m) {
		l.declare(&m)
	}
	l.files.Manifests = append(l.files.Manifests, m)
}

// pluginKind checks what makes the identity of a manifest of a plugin kind.
// The rest is checked against the Definition of the kind.
func (l *loader) pluginKind(m *Manifest) {
	obj := m.Object
	ok := true
	check := func(ptr string, err error) {
		if err != nil {
			l.add(m.Position(ptr), err.Error())
			ok = false
		}
	}
	_, _, err := object.ParseAPIVersion(obj.APIVersion)
	check("/apiVersion", err)
	check("/kind", object.CheckKind(obj.Kind))
	if obj.Metadata.Name == "" {
		check("/metadata", errors.New(`missing required field "name"`))
	} else {
		check("/metadata/name", object.CheckName(obj.Metadata.Name))
	}
	check("/metadata/namespace", object.CheckNamespace(obj.Metadata.Namespace))
	if ok {
		l.declare(m)
	}
	l.files.Manifests = append(l.files.Manifests, *m)
}

// validate validates a manifest of a kernel kind and reports whether it is
// valid.
func (l *loader) validate(m *Manifest) bool {
	err := kinds.Validate(m.Object)
	if err == nil {
		return true
	}
	if ve, ok := errors.AsType[*schema.ValidationError](err); ok {
		for _, p := range ve.Problems {
			l.add(m.Position(p.Pointer), p.Message)
		}
	} else {
		l.add(m.Position(""), err.Error())
	}
	return false
}

// declare records the identity of m and reports a second declaration of the
// same object.
func (l *loader) declare(m *Manifest) {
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
func (l *loader) setProject(m Manifest) {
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
				Key:      key,
				Metadata: object.Meta{Name: name},
				Spec:     map[string]any{},
				src:      l.project.src.within(itemPointer("/spec/" + escape(key) + "/" + escape(name))),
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

// decodeProblem returns the pointer and the message of an error from
// decoding a manifest into an object.
func decodeProblem(err error) (ptr, msg string) {
	se, ok := errors.AsType[*jsonv2.SemanticError](err)
	if !ok {
		return "", err.Error()
	}
	ptr = string(se.JSONPointer)
	if errors.Is(err, jsonv2.ErrUnknownName) {
		return ptr, fmt.Sprintf("unknown field %q", unescape(ptr[strings.LastIndex(ptr, "/")+1:]))
	}
	if se.GoType != nil && se.JSONKind != 0 {
		return ptr, fmt.Sprintf("got %s, want %s", jsonKindName(se.JSONKind.String()), goKindName(se.GoType.Kind()))
	}
	return ptr, se.Error()
}

func jsonKindName(k string) string {
	switch k {
	case "{":
		return "object"
	case "[":
		return "array"
	case "true", "false":
		return "boolean"
	}
	return k
}

func goKindName(k reflect.Kind) string {
	switch k {
	case reflect.Map, reflect.Struct:
		return "object"
	case reflect.Slice, reflect.Array:
		return "array"
	case reflect.Bool:
		return "boolean"
	case reflect.String:
		return "string"
	default:
		return "number"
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
