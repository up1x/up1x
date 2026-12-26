package catalog_test

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// officialPackages are the Packages of plugins/.
var officialPackages = []string{"events", "exec", "flow", "http", "runtime"}

// installOfficial installs those Packages of plugins/, from an official source and
// with a stand-in for the program of each.
func installOfficial(t *testing.T, names ...string) result {
	t.Helper()
	files := map[string]string{"up1x.yaml": workspaceFile("", names...)}
	for _, name := range names {
		dir := filepath.Join("..", "..", "plugins", name)
		found, err := filepath.Glob(filepath.Join(dir, "*", "*.yaml"))
		if err != nil || len(found) == 0 {
			t.Fatalf("Definitions of %s = %v, %v", name, found, err)
		}
		for _, f := range append(found, filepath.Join(dir, "up1x-package.yaml")) {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			rel, err := filepath.Rel(dir, f)
			if err != nil {
				t.Fatal(err)
			}
			files["pkgs/"+name+"/"+filepath.ToSlash(rel)] = string(b)
		}
		files["pkgs/"+name+"/bin/up1x-"+name] = "#!/bin/sh\n"
	}
	r := install(t, files, officialHere)
	if r.err != nil {
		t.Fatalf("Install: %v", r.err)
	}
	return r
}

func TestEveryOfficialActionSaysWhetherItRunsPrograms(t *testing.T) {
	t.Parallel()
	n := 0
	for _, k := range installOfficial(t, officialPackages...).cat.Kinds() {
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
