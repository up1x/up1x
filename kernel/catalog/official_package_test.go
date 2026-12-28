package catalog_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/packages"
	"github.com/up1x/up1x/plugins"
)

// installOfficial installs the Packages of plugins/ that names gives, or all of
// them.
func installOfficial(t *testing.T, names ...string) result {
	t.Helper()
	var bundles []packages.Bundle
	for _, p := range plugins.All() {
		if len(names) == 0 || slices.Contains(names, p.Name) {
			bundles = append(bundles, packages.Bundle{Name: p.Name, Files: p.Files})
		}
	}
	pkgs, err := packages.LoadBundled(t.Context(), bundles, "0.1.0", "")
	if err != nil {
		t.Fatal(err)
	}
	cat, warns, err := catalog.Install(nil, pkgs, nil)
	if err != nil || len(warns) > 0 {
		t.Fatalf("Install: %v, %v", err, warns)
	}
	return result{cat: cat}
}

func TestEveryOfficialActionSaysWhetherItRunsPrograms(t *testing.T) {
	t.Parallel()
	n := 0
	for _, k := range installOfficial(t).cat.Kinds() {
		if k.Spec == nil || k.Package == nil {
			continue
		}
		for _, a := range k.Spec.Actions {
			if a.Orchestrates {
				continue // Its traits are those of what it calls.
			}
			if n++; a.Traits == nil || a.Traits.RunsPrograms == nil {
				t.Errorf("action %s of %s does not say runsPrograms", a.Name, k.Name())
			}
		}
	}
	if n == 0 {
		t.Error("the official Packages have no actions")
	}
}

func TestWhatRunsAProgramThatTheSpecOrTheInputsChooseSaysSo(t *testing.T) {
	t.Parallel()
	cat := installOfficial(t, "exec", "runtime").cat
	docker := func(volumes ...any) map[string]any {
		return map[string]any{"backend": "docker", "image": "web:1", "volumes": volumes}
	}
	backend := func(b string, more map[string]any) map[string]any {
		spec := map[string]any{"backend": b, "command": []any{"true"}}
		maps.Copy(spec, more)
		return spec
	}
	for name, tt := range map[string]struct {
		action string // <kind>.<action>
		spec   map[string]any
		want   bool
	}{
		"a command":                 {"Command.run", map[string]any{"argv": []any{"true"}}, true},
		"exec":                      {"Host.exec", map[string]any{}, true},
		"exec-root":                 {"Host.exec-root", map[string]any{}, true},
		"probe":                     {"Host.probe", map[string]any{}, false},
		"a process":                 {"Service.apply", backend("process", nil), true},
		"launchd":                   {"Service.apply", backend("launchd", nil), true},
		"systemd":                   {"Service.apply", backend("systemd", nil), true},
		"a process that is stopped": {"Service.apply", backend("process", map[string]any{"suspend": true}), false},
		"a container":               {"Service.apply", map[string]any{"backend": "docker", "image": "web:1"}, false},
		"with a volume":             {"Service.apply", docker(map[string]any{"volume": "volume/data", "path": "/data"}), false},
		"with a folder to read":     {"Service.apply", docker(map[string]any{"bind": "./src", "path": "/src", "readOnly": true}), false},
		"with a folder to write":    {"Service.apply", docker(map[string]any{"volume": "volume/data", "path": "/data"}, map[string]any{"bind": "./src", "path": "/src"}), true},
		"adopting a process":        {"Service.adopt", backend("process", nil), true},
		"adopting a unit":           {"Service.adopt", backend("systemd", nil), true},
		"adopting a container":      {"Service.adopt", map[string]any{"backend": "docker", "image": "web:1"}, false},
		"adopting one with a folder": {
			"Service.adopt", docker(map[string]any{"bind": "./src", "path": "/src", "readOnly": false}), true,
		},
		"removing a process": {"Service.remove", backend("process", nil), false},
		"a network":          {"Network.apply", map[string]any{}, false},
		"a volume":           {"Volume.apply", map[string]any{}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			kind, action, _ := strings.Cut(tt.action, ".")
			group := "runtime.up1x.dev/"
			if kind == "Command" || kind == "Host" {
				group = "exec.up1x.dev/"
			}
			k, err := cat.Kind(group + kind)
			if err != nil {
				t.Fatal(err)
			}
			got, err := k.Traits(action, k.Action(action).Traits.Complete(), map[string]any{
				"apiVersion": k.APIVersion(), "kind": kind, "metadata": map[string]any{"name": "x", "uid": "u"}, "spec": k.Schema.Normalize(tt.spec, nil),
			})
			if err != nil {
				t.Fatal(err)
			}
			if *got.RunsPrograms != tt.want {
				t.Errorf("runsPrograms = %t, want %t", *got.RunsPrograms, tt.want)
			}
			if most := k.MostTraits(action, *k.Action(action).Traits); tt.want && !*most.RunsPrograms {
				t.Error("the install table does not say that it may run programs")
			}
		})
	}
}
