package workspace_test

import (
	"errors"
	"os"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/workspace"
	"github.com/up1x/up1x/kernel/yamlval"
)

const entry = "up1x: 1\nproject: { name: shop }\ninclude: [\"*.yaml\", \"conf/*.yaml\"]\n"

const prodOverlay = "apiVersion: up1x.dev/v1alpha1\nkind: Overlay\nmetadata: { name: prod-port }\nspec:\n  target: { kind: WebApp, name: shop }\n  patch: { spec: { port: 80 } }\n"

func loadLayer(t *testing.T, dir, name string) ([]string, error) {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	overlays, err := workspace.LoadLayer(root, name)
	var names []string
	for _, m := range overlays {
		names = append(names, m.Object.Metadata.Name)
	}
	return names, err
}

func TestLayerNames(t *testing.T) {
	t.Parallel()
	dir := tree(t, map[string]string{
		"up1x.yaml":         entry,
		"up1x.prod-eu.yaml": prodOverlay,
		"up1x.dev.yml":      "",
		"up1x.lock":         "schemaVersion: 1\n",
	})
	files := mustLoad(t, dir)
	if diff := cmp.Diff([]string{"dev", "prod-eu"}, files.Layers); diff != "" {
		t.Errorf("Layers (-want +got):\n%s", diff)
	}
	for _, p := range files.Paths {
		if p != "up1x.yaml" {
			t.Errorf("include read the root file %s", p)
		}
	}
}

func TestInvalidLayerNamesAreRejectedAtLoad(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"up1x.Prod.yaml", "up1x.prod.eu.yaml", "up1x..yaml", "up1x.-x.yml"} {
		dir := tree(t, map[string]string{"up1x.yaml": entry, name: prodOverlay})
		wantError(t, loadErrors(t, dir), name, 0, 0, "is not a layer file")
	}
	dir := tree(t, map[string]string{"up1x.yaml": entry, "up1x.prod.yaml": prodOverlay, "up1x.prod.yml": prodOverlay})
	wantError(t, loadErrors(t, dir), "up1x.prod.yml", 0, 0, "layer prod is written in both up1x.prod.yaml and up1x.prod.yml")
}

func TestLayerOverlaysApplyOnlyWhenTheLayerIsLoaded(t *testing.T) {
	t.Parallel()
	always := "apiVersion: up1x.dev/v1alpha1\nkind: Overlay\nmetadata: { name: always }\nspec:\n  target: { kind: WebApp, name: shop }\n  patch: { spec: { replicas: 2 } }\n"
	dir := tree(t, map[string]string{"up1x.yaml": entry, "up1x.prod.yaml": prodOverlay, "conf/always.yaml": always})
	files := mustLoad(t, dir)
	var names []string
	for _, m := range files.Manifests {
		names = append(names, m.Object.Metadata.Name)
	}
	if diff := cmp.Diff([]string{"always"}, names); diff != "" {
		t.Errorf("Overlays of the root files (-want +got):\n%s", diff)
	}
	layer, err := loadLayer(t, dir, "prod")
	if err != nil {
		t.Fatalf("LoadLayer: %v", err)
	}
	if diff := cmp.Diff([]string{"prod-port"}, layer); diff != "" {
		t.Errorf("Overlays of the layer (-want +got):\n%s", diff)
	}
}

func TestLayerFileHoldsOverlaysOnly(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, content, msg string
	}{
		{"secret", "apiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: token }\nspec: { keys: [a] }\n", "holds Overlays only; this manifest is of kind Secret"},
		{"plugin kind", "apiVersion: web.example.com/v1\nkind: WebApp\nmetadata: { name: shop }\n", "holds Overlays only"},
		{"short form", "webapps: { shop: {} }\n", "holds Overlay manifests only"},
		{"invalid overlay", "apiVersion: up1x.dev/v1alpha1\nkind: Overlay\nmetadata: { name: o }\nspec: { target: { kind: WebApp }, patch: {} }\n", "exactly one of name and labelSelector"},
		{"declared twice", prodOverlay + "---\n" + prodOverlay, "declared twice"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := tree(t, map[string]string{"up1x.yaml": entry, "up1x.prod.yaml": tt.content})
			_, err := loadLayer(t, dir, "prod")
			list, ok := errors.AsType[yamlval.Errors](err)
			if !ok {
				t.Fatalf("LoadLayer error = %v, want problems", err)
			}
			wantError(t, list, "up1x.prod.yaml", 0, 0, tt.msg)
		})
	}
}

func TestLoadLayerNeedsAnExistingLayer(t *testing.T) {
	t.Parallel()
	dir := tree(t, map[string]string{"up1x.yaml": entry, "up1x.dev.yml": prodOverlay})
	if _, err := loadLayer(t, dir, "prod"); err == nil || err.Error() != `the workspace has no layer "prod"; its layers are dev` {
		t.Errorf("LoadLayer(prod) error = %v", err)
	}
	names, err := loadLayer(t, dir, "dev")
	if err != nil || len(names) != 1 {
		t.Errorf("LoadLayer(dev) = %v, %v", names, err)
	}
}
