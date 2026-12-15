package catalog_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/kinds"
)

// httpPackage returns a workspace that installs the Package http of
// plugins/http, with a stand-in for its program.
func httpPackage(t *testing.T) map[string]string {
	t.Helper()
	files := map[string]string{
		"up1x.yaml":               workspaceFile("", "http"),
		"pkgs/http/bin/up1x-http": "#!/bin/sh\n",
	}
	for _, f := range []string{"up1x-package.yaml", "defs/httpapi.yaml"} {
		b, err := os.ReadFile(filepath.Join("..", "..", "plugins", "http", f))
		if err != nil {
			t.Fatal(err)
		}
		files["pkgs/http/"+f] = string(b)
	}
	return files
}

// installHTTP installs the Package http, from an official source.
func installHTTP(t *testing.T) result {
	t.Helper()
	r := install(t, httpPackage(t), officialHere)
	if r.err != nil {
		t.Fatalf("Install: %v", r.err)
	}
	return r
}

func TestTheActionsOfHttpApiHaveTheTraitsOfTheirMethods(t *testing.T) {
	t.Parallel()
	r := installHTTP(t)
	k, err := r.cat.Kind("http.up1x.dev/HttpApi")
	if err != nil {
		t.Fatal(err)
	}
	yes, no := true, false
	read := kinds.Traits{Effect: kinds.EffectRead, Reversibility: kinds.Reversible, Idempotent: &yes, DryRun: &no, Privilege: kinds.PrivilegeUser}
	idempotentWrite := kinds.Traits{Effect: kinds.EffectWrite, Reversibility: kinds.Irreversible, Idempotent: &yes, DryRun: &no, Privilege: kinds.PrivilegeUser}
	write := kinds.Traits{Effect: kinds.EffectWrite, Reversibility: kinds.Irreversible, Idempotent: &no, DryRun: &no, Privilege: kinds.PrivilegeUser}
	want := map[string]kinds.Traits{
		"get": read, "head": read,
		"put": idempotentWrite, "delete": idempotentWrite,
		"post": write, "patch": write,
	}
	got := map[string]kinds.Traits{}
	for _, a := range k.Spec.Actions {
		tr, err := k.Traits(a.Name, *a.Traits, map[string]any{"spec": map[string]any{"baseURL": "https://api.example.com"}})
		if err != nil {
			t.Fatal(err)
		}
		got[a.Name] = tr
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("traits (-want +got):\n%s", diff)
	}
}

func TestHttpApiGivesTheOutputsOfAConnection(t *testing.T) {
	t.Parallel()
	r := installHTTP(t)
	k, err := r.cat.Kind("http.up1x.dev/HttpApi")
	if err != nil {
		t.Fatal(err)
	}
	i, err := r.cat.Interface("connection.up1x.dev/v1")
	if err != nil {
		t.Fatal(err)
	}
	const url = "https://api.example.com"
	value := map[string]any{"secret": "api", "key": "token"}
	for _, tc := range []struct {
		name string
		auth map[string]any
		want map[string]any
	}{
		{"none", nil, nil},
		{"bearer", map[string]any{"type": "bearer", "value": value}, map[string]any{"type": "bearer", "secret": "api", "key": "token"}},
		{"basic", map[string]any{"type": "basic", "value": value}, map[string]any{"type": "basic", "secret": "api", "key": "token"}},
		{"header", map[string]any{"type": "header", "name": "X-Api-Key", "value": value}, map[string]any{"type": "header", "name": "X-Api-Key", "secret": "api", "key": "token"}},
		{"query", map[string]any{"type": "query", "name": "key", "value": value}, map[string]any{"type": "query", "name": "key", "secret": "api", "key": "token"}},
		{"pathSegment", map[string]any{"type": "pathSegment", "value": value}, map[string]any{"type": "pathSegment", "secret": "api", "key": "token"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spec := map[string]any{"baseURL": url}
			want := map[string]any{"endpoint": url}
			if tc.auth != nil {
				spec["auth"], want["auth"] = tc.auth, tc.want
			}
			got, err := k.Implementation(i).Outputs(map[string]any{"spec": spec})
			if err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(want, got); diff != "" {
				t.Errorf("outputs (-want +got):\n%s", diff)
			}
		})
	}
}
