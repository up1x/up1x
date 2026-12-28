package runtime

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// needDocker skips the test without a Docker daemon, unless UP1X_TEST_DOCKER is 1.
func needDocker(t *testing.T) {
	t.Helper()
	if err := exec.CommandContext(t.Context(), "docker", "version").Run(); err != nil {
		if os.Getenv("UP1X_TEST_DOCKER") == "1" {
			t.Fatalf("docker version: %v", err)
		}
		t.Skipf("no Docker: %v", err)
	}
}

func TestABuildOfTheSameFolderKeepsItsRealContainer(t *testing.T) {
	needDocker(t)
	sfx := fmt.Sprint(time.Now().UnixNano() % 1_000_000_000)
	service, image := "web-"+sfx, "up1x-test-web:"+sfx
	web := containerName(service, scope)
	t.Cleanup(func() {
		for _, args := range [][]string{{"container", "rm", "--force", web}, {"image", "rm", image}} {
			_ = exec.Command("docker", args...).Run() //nolint:noctx // what the test made, removed once its context ended
		}
	})
	p := &plugin{docker: runDocker}
	// Each converge gets a copy of the folder of its own.
	apply := func(content string) string {
		t.Helper()
		dir := t.TempDir()
		for name, data := range map[string]string{"Dockerfile": "FROM busybox:1.36\nCOPY page /page\nRUN date >/built\n", "page": content} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		r := request("Service", service, map[string]any{"backend": "docker", "image": image, "command": []any{"sleep", "300"}, "build": map[string]any{"context": map[string]any{"path": "web"}}})
		r.Dirs = map[string]string{"web": dir}
		res, err := p.ensureService(t.Context(), r, objects(), false)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprint(res.Outputs["container"])
	}
	first := apply("one")
	for range 2 {
		if got := apply("one"); got != first {
			t.Fatalf("converge of the same folder runs the container %s, want %s still", got, first)
		}
	}
	if got := apply("two"); got == first {
		t.Error("converge of a changed folder keeps the old container")
	}
}

func TestARealContainerGetsTheValueOfASecret(t *testing.T) {
	needDocker(t)
	service := "secret-" + fmt.Sprint(time.Now().UnixNano()%1_000_000_000)
	c := containerName(service, scope)
	t.Cleanup(func() {
		_ = exec.Command("docker", "container", "rm", "--force", c).Run() //nolint:noctx // what the test made, removed once its context ended
	})
	p, value := &plugin{docker: runDocker}, "two\nlines, a=b $HOME"
	withSecret(p, &value)
	r := request("Service", service, map[string]any{"backend": "docker", "image": "busybox:1.36", "command": []any{"sleep", "300"}, "secrets": secretEnvSpec})
	if _, err := p.ensureService(t.Context(), r, objects(), false); err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(t.Context(), "docker", "container", "exec", c, "printenv", "DB_PASSWORD").Output()
	if err != nil || string(out) != value+"\n" {
		t.Errorf("DB_PASSWORD in the container = %q, %v; want %q", out, err, value)
	}
}

// TestTheDataOfARealContainerOutlivesAFailedRunAgain needs a Docker daemon,
// and skips without one unless UP1X_TEST_DOCKER is 1.
func TestTheDataOfARealContainerOutlivesAFailedRunAgain(t *testing.T) {
	needDocker(t)
	sfx := fmt.Sprint(time.Now().UnixNano() % 1_000_000_000)
	service, taken, net, image := "db-"+sfx, "taken-"+sfx, "net-"+sfx, "up1x-test-db:"+sfx
	db := containerName(service, scope)
	docker := func(args ...string) string {
		t.Helper()
		out, err := runDocker(t.Context(), args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	var data string
	t.Cleanup(func() {
		for _, args := range [][]string{
			{"container", "rm", "--force", "--volumes", db, db + nextSuffix, containerName(service, "store-b"), taken},
			{"volume", "rm", data},
			{"network", "rm", net},
			{"image", "rm", image},
		} {
			_ = exec.Command("docker", args...).Run() //nolint:noctx // what the test made, removed once its context ended
		}
	})
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM busybox:1.36\nVOLUME /data\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	docker("image", "build", "--tag="+image, "--", dir)
	docker("network", "create", "--", net)
	docker("container", "run", "--detach", "--name="+taken, "--network="+net, "--publish=127.0.0.1::80", "--", "busybox:1.36", "sleep", "300")
	_, port, _ := strings.Cut(docker("container", "port", taken, "80"), ":")

	p := &plugin{docker: runDocker}
	spec := map[string]any{"backend": "docker", "image": image, "command": []any{"sleep", "300"}, "networks": []any{"network/" + net}}
	apply := func() error {
		_, err := p.ensureService(t.Context(), request("Service", service, spec), objects(request("Network", net, nil).Object), false)
		return err
	}
	if err := apply(); err != nil {
		t.Fatal(err)
	}
	data = docker("container", "inspect", "--format={{(index .Mounts 0).Name}}", db)
	docker("container", "exec", db, "sh", "-c", "echo kept >/data/row")
	for field, refused := range map[string]any{
		// Docker refuses to create the one, and to start the other.
		"healthcheck": map[string]any{"test": "true", "interval": "1us"},
		"ports":       []any{"127.0.0.1:" + port + ":80"},
	} {
		spec[field] = refused
		if err := apply(); err == nil {
			t.Errorf("converge with %s %v passed", field, refused)
		}
		delete(spec, field)
	}
	if err := apply(); err != nil {
		t.Fatal(err)
	}
	if got := docker("container", "exec", db, "cat", "/data/row"); got != "kept" {
		t.Errorf("/data/row = %q, want kept", got)
	}
	// Its names on the network are its own and that of the Service, not the one it
	// was created with.
	docker("container", "exec", taken, "nslookup", db+".")
	docker("container", "exec", taken, "nslookup", service+".")
	// Another store runs a Service of the same name on the same network beside it.
	other := request("Service", service, spec)
	other.FencingScope = "store-b"
	res, err := p.ensureService(t.Context(), other, objects(request("Network", net, nil).Object), false)
	if err != nil || res.Outputs["host"] != containerName(service, "store-b") {
		t.Fatalf("the Service of another store = %v %v", res, err)
	}
	if got := docker("container", "ls", "--quiet", "--filter=name="+service); len(strings.Fields(got)) != 2 {
		t.Errorf("running containers = %q, want one of each store", got)
	}
	if _, err := p.serviceRemove(t.Context(), other); err != nil {
		t.Error(err)
	}
	if got := docker("container", "exec", db, "cat", "/data/row"); got != "kept" {
		t.Errorf("/data/row after the remove of another store = %q, want kept", got)
	}
	// The other store takes over the container after an apply ran one of its own.
	net1 := objects(request("Network", net, nil).Object)
	if _, err := p.ensureService(t.Context(), other, net1, false); err != nil {
		t.Fatal(err)
	}
	other.FromScope = scope
	if _, err := p.ensureService(t.Context(), other, net1, true); err != nil {
		t.Fatal(err)
	}
	if got := docker("container", "exec", containerName(service, "store-b"), "cat", "/data/row"); got != "kept" {
		t.Errorf("/data/row after the adopt = %q, want kept", got)
	}
	if got := docker("container", "ls", "--all", "--quiet", "--filter=name="+service); len(strings.Fields(got)) != 1 {
		t.Errorf("containers after the adopt = %q, want that of the other store alone", got)
	}
	// The first store takes it back without naming the other, which its label tells.
	if _, err := p.ensureService(t.Context(), request("Service", service, spec), net1, true); err != nil {
		t.Fatal(err)
	}
	if got := docker("container", "exec", db, "cat", "/data/row"); got != "kept" {
		t.Errorf("/data/row after the adopt back = %q, want kept", got)
	}
	if _, err := p.serviceRemove(t.Context(), request("Service", service, spec)); err != nil {
		t.Error(err)
	}
	if got := docker("container", "ls", "--all", "--quiet", "--filter=name="+db); got != "" {
		t.Errorf("remove left the containers %s", got)
	}
}
