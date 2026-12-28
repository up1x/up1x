package runtime

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/up1x/up1x/sdk"
)

// withSecret makes the Secrets of p give *value for each reference, or refuse it while
// that is empty.
func withSecret(p *plugin, value *string) {
	p.secret = func(_ context.Context, _ *sdk.Request, ref sdk.SecretRef) (string, error) {
		if *value == "" {
			return "", &sdk.Error{Code: sdk.CodeNotFound, Reason: "SecretValueNotSet", Message: "key " + ref.Key + " of Secret " + ref.Secret + " has no value"}
		}
		return *value, nil
	}
}

// secretEnvSpec is spec.secrets with the variable DB_PASSWORD alone.
var secretEnvSpec = map[string]any{"DB_PASSWORD": map[string]any{"secret": "db", "key": "value"}}

func TestDockerGetsTheValueOfASecretInItsEnvironmentOnly(t *testing.T) {
	t.Parallel()
	f := newFake()
	f.images["db"] = "sha256:db"
	p, value := &plugin{docker: f.run}, ""
	withSecret(p, &value)
	r := request("Service", "db", map[string]any{"backend": "docker", "image": "db", "env": map[string]any{"A": "1"}, "secrets": secretEnvSpec})
	apply := func() (id string, err error) {
		_, err = p.ensureService(t.Context(), r, objects(), false)
		if c := f.get("container", dbContainer); c != nil {
			id = c.ID
		}
		return id, err
	}
	if _, err := apply(); reasonOf(err) != "SecretValueNotSet" || f.called("container create") {
		t.Errorf("apply without a value = %v, calls %v; want it to fail before any container", err, f.calls)
	}
	value = "hunter2"
	first, err := apply()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.env["container create"], []string{"DB_PASSWORD=hunter2"}) {
		t.Errorf("docker got %v, want the value for its create", f.env)
	}
	if !slices.ContainsFunc(f.calls, func(c string) bool { return strings.Contains(c, " --env=A=1 --env=DB_PASSWORD ") }) {
		t.Errorf("calls = %v, want the name of the secret alone", f.calls)
	}
	if again, err := apply(); err != nil || again != first {
		t.Errorf("another apply = %s, %v; want the container %s kept", again, err, first)
	}
	value = "hunter3"
	if again, err := apply(); err != nil || again == first {
		t.Errorf("apply with another value = %s, %v; want another container", again, err)
	}
	if all := strings.Join(f.calls, "\n"); strings.Contains(all, "hunter") {
		t.Errorf("the arguments of docker hold the value: %s", all)
	}
}

func TestAProcessRunsAgainWhenTheValueOfItsSecretChanged(t *testing.T) {
	p, _ := unitPlugin(t)
	t.Cleanup(p.procs.stopAll)
	value := ""
	withSecret(p, &value)
	r := unitRequest(map[string]any{"backend": backendProcess, "restart": "never", "secrets": secretEnvSpec, "command": []any{"sh", "-c", `echo "got $DB_PASSWORD"; exec sleep 300`}})
	r.Workspace = t.TempDir()
	if _, err := p.processApply(t.Context(), r); reasonOf(err) != "SecretValueNotSet" || p.procs.get("web") != nil {
		t.Errorf("apply without a value = %v, want nothing run", err)
	}
	apply := func(v string) int {
		t.Helper()
		value = v
		res, err := p.processApply(t.Context(), r)
		if err != nil {
			t.Fatal(err)
		}
		waitFor(t, "its output", func() bool {
			data, _ := os.ReadFile(res.Outputs["log"].(string))
			return strings.HasSuffix(string(data), "got "+v+"\n")
		})
		return p.procs.get("web").state().pid
	}
	first := apply("hunter2")
	if again := apply("hunter2"); again != first {
		t.Errorf("the same value ran it again: %d, then %d", first, again)
	}
	if again := apply("hunter3"); again == first {
		t.Errorf("another value left the process %d", first)
	}
}

func TestASecretThatNoEnvironmentHoldsLeavesTheProcessAlone(t *testing.T) {
	p, _ := unitPlugin(t)
	t.Cleanup(p.procs.stopAll)
	value := "hunter2"
	withSecret(p, &value)
	r := unitRequest(map[string]any{"backend": backendProcess, "restart": "never", "secrets": secretEnvSpec, "command": []any{"sleep", "300"}})
	r.Workspace = t.TempDir()
	if _, err := p.processApply(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	first := p.procs.get("web").state().pid
	value = "hunter\x003"
	_, err := p.processApply(t.Context(), r)
	if reasonOf(err) != "InvalidInput" || !strings.Contains(err.Error(), "DB_PASSWORD") || strings.Contains(err.Error(), "hunter") {
		t.Errorf("apply with a NUL in the value = %v, want InvalidInput that names the variable alone", err)
	}
	if pr := p.procs.get("web"); pr == nil || pr.state().pid != first || !pr.state().ready {
		t.Errorf("the process %d does not run any more", first)
	}
}

func TestWhereSecretsAreRefused(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		spec map[string]any
		want string
	}{
		"docker":             {map[string]any{"backend": "docker", "image": "db", "secrets": secretEnvSpec}, ""},
		"process":            {map[string]any{"backend": "process", "command": []any{"db"}, "secrets": secretEnvSpec}, ""},
		"systemd":            {map[string]any{"backend": "systemd", "command": []any{"db"}, "secrets": secretEnvSpec}, "/spec/secrets: backend systemd does not support secrets yet; docker and process do"},
		"launchd":            {map[string]any{"backend": "launchd", "command": []any{"db"}, "secrets": secretEnvSpec}, "/spec/secrets: backend launchd does not support secrets yet; docker and process do"},
		"in env too":         {map[string]any{"backend": "process", "command": []any{"db"}, "secrets": secretEnvSpec, "env": map[string]any{"DB_PASSWORD": "x"}}, "/spec/secrets/DB_PASSWORD: DB_PASSWORD is in env too; write it in one of them"},
		"what docker reads":  {map[string]any{"backend": "docker", "image": "db", "secrets": map[string]any{"DOCKER_HOST": secretEnvSpec["DB_PASSWORD"]}}, "/spec/secrets/DOCKER_HOST: the docker program reads DOCKER_HOST itself, so it cannot be one of secrets"},
		"that for a process": {map[string]any{"backend": "process", "command": []any{"db"}, "secrets": map[string]any{"DOCKER_HOST": secretEnvSpec["DB_PASSWORD"]}}, ""},
	} {
		got := ""
		if err := invalid(&sdk.Object{Spec: tt.spec}); err != nil {
			got = err.Error()
		}
		if (got == "") != (tt.want == "") || !strings.Contains(got, tt.want) {
			t.Errorf("%s: %q, want %q", name, got, tt.want)
		}
	}
}
