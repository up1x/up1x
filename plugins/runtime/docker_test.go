package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestTheDataOfARealContainerOutlivesAFailedRunAgain needs a Docker daemon,
// and skips without one unless UP1X_TEST_DOCKER is 1.
func TestTheDataOfARealContainerOutlivesAFailedRunAgain(t *testing.T) {
	if err := exec.CommandContext(t.Context(), "docker", "version").Run(); err != nil {
		if os.Getenv("UP1X_TEST_DOCKER") == "1" {
			t.Fatalf("docker version: %v", err)
		}
		t.Skipf("no Docker: %v", err)
	}
	sfx := fmt.Sprint(time.Now().UnixNano() % 1_000_000_000)
	db, taken, net, image := "db-"+sfx, "taken-"+sfx, "net-"+sfx, "up1x-test-db:"+sfx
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
			{"container", "rm", "--force", "--volumes", db, db + nextSuffix, taken},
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
		_, err := p.ensureService(t.Context(), request("Service", db, spec), objects(request("Network", net, nil).Object), false)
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
	// Its name on the network is its own, not the one it was created with.
	docker("container", "exec", taken, "nslookup", db+".")
	if _, err := p.serviceRemove(t.Context(), request("Service", db, spec)); err != nil {
		t.Error(err)
	}
	if got := docker("container", "ls", "--all", "--quiet", "--filter=name="+db); got != "" {
		t.Errorf("remove left the containers %s", got)
	}
}
