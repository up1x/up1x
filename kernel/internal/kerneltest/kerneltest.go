// Package kerneltest builds what tests of the kernel packages share: a
// catalog installed from Packages in a temporary folder, objects held in
// memory for rendering, and a store.
package kerneltest

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/manifest"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/packages"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/userconfig"
	"github.com/up1x/up1x/kernel/workspace"
)

// Workspace is a workspace written to a temporary folder, with its catalog.
type Workspace struct {
	Dir      string
	Files    *workspace.Files
	Project  *manifest.Manifest
	Packages []*packages.Package
	Catalog  *catalog.Catalog
}

// Install writes files, keyed by path, under a new folder, loads the
// workspace whose entry is up1x.yaml and installs its Packages, after bundled,
// those of up1x. The folder is an official source, so that Packages may bring
// groups under up1x.dev.
func Install(t *testing.T, files map[string]string, bundled ...*packages.Package) *Workspace {
	t.Helper()
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		p := filepath.Join(top, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		mode := os.FileMode(0o600)
		if strings.Contains(name, "/bin/") {
			mode = 0o700
		}
		if err := os.WriteFile(p, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(top)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	ws, err := workspace.Load(root, "up1x.yaml")
	if err != nil {
		t.Fatalf("load the workspace: %v", err)
	}
	pkgs, err := packages.Load(t.Context(), &ws.Project, top, top, packages.Options{})
	if err != nil {
		t.Fatalf("load the Packages: %v", err)
	}
	pkgs = slices.Concat(bundled, pkgs)
	cat, _, err := catalog.Install(&ws.Project, pkgs, &userconfig.Config{OfficialSources: []string{top}})
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	return &Workspace{Dir: top, Files: ws, Project: &ws.Project, Packages: pkgs, Catalog: cat}
}

// Objects holds objects in memory for a Renderer.
type Objects struct {
	Catalog *catalog.Catalog
	Items   map[render.ObjectRef]render.Target
}

// NewObjects returns an empty set of objects of the kinds of cat.
func NewObjects(cat *catalog.Catalog) *Objects {
	return &Objects{Catalog: cat, Items: map[render.ObjectRef]render.Target{}}
}

// Put adds obj, whose effective spec has the digest digest.
func (o *Objects) Put(obj object.Object, digest string) {
	ref := render.ObjectRef{APIVersion: obj.APIVersion, Kind: obj.Kind, Name: obj.Metadata.Name}
	o.Items[ref] = render.Target{Object: obj, Digest: digest}
}

// Get implements render.Objects.
func (o *Objects) Get(_ context.Context, k *catalog.Kind, name string) (render.Target, bool, error) {
	t, ok := o.Items[render.ObjectRef{APIVersion: k.APIVersion(), Kind: k.Names.Kind, Name: name}]
	return t, ok, nil
}

// Kinds implements render.Objects.
func (o *Objects) Kinds(_ context.Context, name string) ([]*catalog.Kind, error) {
	var out []*catalog.Kind
	for _, k := range o.Catalog.Kinds() {
		if k.Origin != kinds.OriginPackage || k.Abstract() {
			continue
		}
		if _, ok := o.Items[render.ObjectRef{APIVersion: k.APIVersion(), Kind: k.Names.Kind, Name: name}]; ok {
			out = append(out, k)
		}
	}
	return out, nil
}

// Object returns an object of the kind written group/Kind named name, with
// a UID derived from its name and the spec written as JSON.
func Object(t *testing.T, cat *catalog.Catalog, kind, name, spec string) object.Object {
	t.Helper()
	k, err := cat.Kind(kind)
	if err != nil {
		t.Fatal(err)
	}
	obj := object.Object{APIVersion: k.APIVersion(), Kind: k.Names.Kind, Metadata: object.Meta{Name: name, UID: "uid-" + name}}
	if spec != "" {
		obj.Spec = Map(t, spec)
	}
	return obj
}

// Map decodes s, a JSON object, keeping numbers as json.Number.
func Map(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("decode %s: %v", s, err)
	}
	return m
}

// RootOwned returns the owners of obj when the root files declare all of
// it.
func RootOwned(obj object.Object) store.Owners {
	return OwnedBy(obj, render.FieldManagerRootFiles)
}

// OwnedBy returns the owners of obj when the field manager manager wrote
// all of it.
func OwnedBy(obj object.Object, manager string) store.Owners {
	o := store.Owners{Object: manager, Spec: map[string]string{}, Labels: map[string]string{}, Annotations: map[string]string{}}
	for k := range obj.Spec {
		o.Spec[k] = manager
	}
	for k := range obj.Metadata.Labels {
		o.Labels[k] = manager
	}
	for k := range obj.Metadata.Annotations {
		o.Annotations[k] = manager
	}
	return o
}

// Render prepares and renders in.
func Render(t *testing.T, r *render.Renderer, in render.Input) (*render.Result, error) {
	t.Helper()
	p, err := r.Prepare(t.Context(), in)
	if err != nil {
		return nil, err
	}
	return p.Render(t.Context())
}

// Grant stores a Role of each of rules, a JSON object, and gives it to
// subject, as an apply of the root files does.
func Grant(t *testing.T, s *store.Store, subject string, rules ...string) {
	t.Helper()
	ctx := t.Context()
	err := s.Tx(ctx, func(tx *store.Tx) error {
		for kind, spec := range map[string]map[string]any{
			kinds.Role:        Map(t, `{"rules": [`+strings.Join(rules, ",")+`]}`),
			kinds.RoleBinding: {"role": "granted", "subjects": []any{subject}},
		} {
			if _, err := tx.Create(ctx, store.Record{Object: object.Object{
				APIVersion: kinds.APIVersion, Kind: kind, Metadata: object.Meta{Name: "granted", Namespace: object.DefaultNamespace}, Spec: spec,
			}}, nil); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Store opens a new store in a temporary folder.
func Store(t *testing.T, opts store.Options) *store.Store {
	t.Helper()
	dir := t.TempDir()
	if opts.Workspace == "" {
		opts.Workspace = dir
	}
	s, err := store.Open(t.Context(), filepath.Join(dir, "store.db"), opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}
