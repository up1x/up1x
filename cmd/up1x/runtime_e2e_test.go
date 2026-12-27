package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/cmd/up1x/internal/cli"
)

// needDocker skips the test when no Docker daemon answers, unless
// UP1X_TEST_DOCKER is 1, as in the continuous integration on Linux.
func needDocker(t *testing.T) {
	t.Helper()
	if err := dockerAnswers(t); err != nil {
		t.Skipf("no Docker: %v", err)
	}
}

// dockerAnswers returns why no Docker daemon answers, or nil. With UP1X_TEST_DOCKER 1,
// that fails the test.
func dockerAnswers(t *testing.T) error {
	t.Helper()
	err := exec.CommandContext(t.Context(), "docker", "version").Run()
	if err != nil && os.Getenv("UP1X_TEST_DOCKER") == "1" {
		t.Fatalf("docker version: %v", err)
	}
	return err
}

// docker runs the docker program and returns its output and whether it
// succeeded.
func docker(t *testing.T, args ...string) (string, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
	return string(out), err == nil
}

// runsOf returns the Runs of action on the object named name, oldest first.
func (w *world) runsOf(name, action string) []map[string]any {
	w.t.Helper()
	var list struct{ Items []map[string]any }
	if err := json.Unmarshal([]byte(w.must("get", "runs", "-o", "json").stdout), &list); err != nil {
		w.t.Fatal(err)
	}
	var out []map[string]any
	for _, r := range list.Items {
		spec, _ := r["spec"].(map[string]any)
		tgt, _ := spec["target"].(map[string]any)
		if tgt["name"] == name && spec["action"] == action {
			out = append(out, r)
		}
	}
	return out
}

func statusOf(r map[string]any, field string) string {
	st, _ := r["status"].(map[string]any)
	s, _ := st[field].(string)
	return s
}

// before says whether the Run a finished before the Run b started.
func before(t *testing.T, a, b map[string]any) bool {
	t.Helper()
	end, err1 := time.Parse(time.RFC3339Nano, statusOf(a, "finishedAt"))
	start, err2 := time.Parse(time.RFC3339Nano, statusOf(b, "startedAt"))
	if err1 != nil || err2 != nil {
		t.Fatalf("times of the Runs %v %v: %v %v", a["status"], b["status"], err1, err2)
	}
	return !end.After(start)
}

// host returns the name of the container of the Service name, as its outputs say.
func (w *world) host(name string) string {
	w.t.Helper()
	st, _ := w.object("service/" + name)["status"].(map[string]any)
	out, _ := st["outputs"].(map[string]any)
	host, _ := out["host"].(string)
	if !strings.HasPrefix(host, name+"-") {
		w.t.Fatalf("outputs of service/%s = %v, want the host %s-<scope8>", name, out, name)
	}
	return host
}

func TestAServiceInDockerWithANetworkAndAVolume(t *testing.T) {
	t.Parallel()
	needDocker(t)
	sfx := fmt.Sprintf("%d", time.Now().UnixNano()%1_000_000_000)
	net, data, old, web := "net-"+sfx, "data-"+sfx, "old-"+sfx, "web-"+sfx
	oldName := "up1x_e2e_old_" + sfx
	var container string
	t.Cleanup(func() {
		docker(t, "container", "rm", "--force", container)
		docker(t, "network", "rm", net)
		docker(t, "volume", "rm", data, oldName)
	})
	if out, ok := docker(t, "volume", "create", oldName); !ok {
		t.Fatalf("docker volume create: %s", out)
	}
	w := newWorld(t)
	head := "up1x: 1\nproject: { name: shop }\npackages: [../../plugins/runtime]\n"
	volumes := "volumes:\n  " + data + ": {}\n  " + old + ": { name: " + oldName + ", metadata: { ownership: observed } }\n"
	services := "services:\n  " + web + ":\n    backend: docker\n    image: busybox:1.36\n    command: [sleep, \"3600\"]\n    restart: always\n" +
		"    networks: [network/" + net + "]\n    volumes: [{ volume: volume/" + data + ", path: /data }, { volume: volume/" + old + ", path: /old }]\n"
	w.write("up1x.yaml", head+"networks:\n  "+net+": {}\n"+volumes+services)
	w.must("trust")
	w.must("apply")

	container = w.host(web)

	// The Network and the Volume converge before the Service.
	svc := w.runsOf(web, "apply")
	for _, name := range []string{net, data} {
		if rs := w.runsOf(name, "apply"); len(rs) != 1 || len(svc) != 1 || !before(t, rs[0], svc[0]) {
			t.Errorf("converge of %s = %v, want it to end before that of the Service %v", name, rs, svc)
		}
	}
	if out, ok := docker(t, "container", "inspect", "--format={{json .Mounts}}", container); !ok || !strings.Contains(out, `"Name":"`+oldName+`"`) {
		t.Errorf("mounts of %s = %s, want the observed volume %s among them", web, out, oldName)
	}
	if rs := w.runsOf(old, "apply"); len(rs) != 0 {
		t.Errorf("Runs of apply of the observed volume = %v, want none", rs)
	}
	if out, ok := docker(t, "container", "inspect", "--format={{.State.Running}} {{index .Config.Labels \"dev.up1x.scope\"}}", container); !ok || !strings.HasPrefix(out, "true ") || len(strings.TrimSpace(out)) < 10 {
		t.Fatalf("container %s = %q, want it running with the mark of the store", container, out)
	}

	// A container with restart always stopped outside up1x is seen by the
	// controller, here when the kernel starts again and an apply without a
	// change loads the workspace: its reconcile writes Ready False and asks
	// for a Run that runs the container again.
	if out, ok := docker(t, "container", "stop", "--time=0", container); !ok {
		t.Fatalf("docker stop: %s", out)
	}
	w.stopKernel()
	w.must("apply")
	if !eventually(func() bool {
		out, _ := docker(t, "container", "inspect", "--format={{.State.Running}}", container)
		return strings.TrimSpace(out) == "true"
	}) {
		t.Fatalf("the stopped container was not run again: %v", w.object("service/"+web))
	}
	if !eventually(func() bool {
		st, _ := w.object("service/" + web)["status"].(map[string]any)
		return fmt.Sprint(st["conditions"]) == "[map[reason:Running status:True type:Ready]]"
	}) {
		t.Errorf("status of the Service = %v, want Ready True again", w.object("service/" + web)["status"])
	}
	var repair map[string]any
	for _, r := range w.runsOf(web, "apply") {
		if r["spec"].(map[string]any)["onBehalfOf"] == "service.runtime.up1x.dev/"+web {
			repair = r
		}
	}
	if repair == nil || repair["spec"].(map[string]any)["surface"] != "controller" {
		t.Errorf("Runs of apply = %v, want one the controller asked for", w.runsOf(web, "apply"))
	}

	// Pruning the Service and the Network removes the container before the
	// Network, and never the Volume.
	w.write("up1x.yaml", head+volumes)
	w.must("apply")
	rmSvc, rmNet := w.runsOf(web, "remove"), w.runsOf(net, "remove")
	if len(rmSvc) != 1 || len(rmNet) != 1 || !before(t, rmSvc[0], rmNet[0]) {
		t.Errorf("removes %v %v, want the Service removed before the Network", rmSvc, rmNet)
	}
	if out, ok := docker(t, "container", "inspect", container); ok {
		t.Errorf("container %s is still there: %s", container, out)
	}
	if out, _ := docker(t, "volume", "ls", "--format={{.Name}}"); !strings.Contains(out, data+"\n") {
		t.Errorf("docker volume ls = %q, want %s still there", out, data)
	}

	// A pruned Volume waits for approval, as its removal is irreversible; an
	// observed one is forgotten and stays in Docker.
	w.write("up1x.yaml", head)
	w.up1x(nil, "apply")
	var rm []map[string]any
	if !eventually(func() bool { rm = w.runsOf(data, "remove"); return len(rm) == 1 && phaseOf(rm[0]) == "AwaitingInput" }) {
		t.Fatalf("prune of %s = %v, want it awaiting approval", data, rm)
	}
	if tr, _ := rm[0]["status"].(map[string]any)["traits"].(map[string]any); tr["reversibility"] != "irreversible" {
		t.Errorf("traits of the prune = %v, want irreversible", tr)
	}
	if r := w.up1x(nil, "get", "volume/"+old); r.code == 0 {
		t.Errorf("volume/%s is still in the store: %s", old, r.stdout)
	}
	if rs := w.runsOf(old, "remove"); len(rs) != 0 {
		t.Errorf("Runs of remove of the observed volume = %v, want none", rs)
	}
	if out, ok := docker(t, "volume", "inspect", oldName); !ok {
		t.Errorf("the observed volume is gone: %s", out)
	}
}

// atTerminal runs up1x with args in the test process, whose environment it sets, as
// at a terminal where a person types typed. Such a test is not parallel.
func (w *world) atTerminal(typed string, args ...string) result {
	w.t.Helper()
	for _, kv := range w.env {
		k, v, _ := strings.Cut(kv, "=")
		w.t.Setenv(k, v)
	}
	v, _ := identity(nil)
	var out, errOut bytes.Buffer
	code := cli.Run(w.t.Context(), &cli.Env{
		Args: append([]string{args[0], "-C", w.ws}, args[1:]...), Stdin: strings.NewReader(typed), Stdout: &out, Stderr: &errOut,
		Environ: w.env, Version: v, Program: built.up1x, Terminal: func() bool { return true },
	})
	return result{code: code, stdout: out.String(), stderr: errOut.String()}
}

func TestOneYesTakesDownAServiceItsNetworkAndItsVolume(t *testing.T) {
	needDocker(t)
	sfx := fmt.Sprintf("%d", time.Now().UnixNano()%1_000_000_000)
	net, data, web := "net-"+sfx, "data-"+sfx, "web-"+sfx
	var host string
	t.Cleanup(func() {
		docker(t, "container", "rm", "--force", host)
		docker(t, "network", "rm", net)
		docker(t, "volume", "rm", data)
	})
	w := newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\npackages: [../../plugins/runtime]\nnetworks: { "+net+": {} }\nvolumes: { "+data+": {} }\n"+
		"services:\n  "+web+": { backend: docker, image: \"busybox:1.36\", command: [sleep, \"3600\"], restart: always, networks: [network/"+net+"], volumes: [{ volume: volume/"+data+", path: /data }] }\n")
	w.must("trust")
	w.must("apply")
	host = w.host(web)
	if r := w.up1x(nil, "logs", "service/"+web); r.code != 2 || !strings.Contains(r.stderr, "run: docker logs "+host+"\n") {
		t.Errorf("logs of the Service = %d %q, want what shows them", r.code, r.stderr)
	}
	r := w.atTerminal("y\n", "delete", "--all")
	if r.code != 0 || strings.Count(r.stdout, "[y/N]") != 1 || !strings.Contains(r.stdout, "3 objects will be deleted, 1 of them for good.") || !strings.Contains(r.stdout, "Remove the volume and the data it holds.") {
		t.Errorf("delete --all = %d %q %q, want it done after one question", r.code, r.stdout, r.stderr)
	}
	for what, name := range map[string]string{"container": host, "network": net, "volume": data} {
		if out, ok := docker(t, what, "inspect", name); ok {
			t.Errorf("%s %s is still there: %s", what, name, out)
		}
	}
}

func TestASuspendedContainerStaysStoppedAndRunsOnWithItsData(t *testing.T) {
	t.Parallel()
	needDocker(t)
	sfx := fmt.Sprintf("%d", time.Now().UnixNano()%1_000_000_000)
	db, data, image := "db-"+sfx, "data-"+sfx, "up1x-e2e-db:"+sfx
	var host, anon string
	t.Cleanup(func() {
		docker(t, "container", "rm", "--force", host)
		docker(t, "volume", "rm", data, anon)
		docker(t, "image", "rm", image)
	})
	w := newWorld(t)
	w.write("db/Dockerfile", "FROM busybox:1.36\nVOLUME /anon\n")
	declare := func(fields string) {
		w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\npackages: [../../plugins/runtime]\nvolumes: { "+data+": {} }\n"+
			"services:\n  "+db+":\n    backend: docker\n    image: "+image+"\n    build: { context: ./db }\n    command: [sleep, \"3600\"]\n    restart: always\n"+
			"    volumes: [{ volume: volume/"+data+", path: /data }]\n"+fields)
	}
	// One that starts suspended builds no image and makes no container.
	declare("    suspend: true\n")
	w.must("trust")
	w.must("apply")
	if got := w.readyReason("service/" + db); got != "False Suspended" {
		t.Errorf("Ready = %q, want False Suspended", got)
	}
	if out, _ := docker(t, "container", "ls", "--all", "--quiet", "--filter=name="+db); out != "" {
		t.Errorf("containers = %q, want none", out)
	}
	if _, ok := docker(t, "image", "inspect", image); ok {
		t.Error("the image was built")
	}

	declare("")
	w.must("apply")
	host = w.host(db)
	state := func() string {
		t.Helper()
		out, _ := docker(t, "container", "inspect", "--format={{.Id}} {{.State.Running}} {{.HostConfig.RestartPolicy.Name}}", host)
		return strings.TrimSpace(out)
	}
	id, _, _ := strings.Cut(state(), " ")
	out, _ := docker(t, "container", "inspect", `--format={{range .Mounts}}{{if eq .Destination "/anon"}}{{.Name}}{{end}}{{end}}`, host)
	anon = strings.TrimSpace(out)
	if out, ok := docker(t, "container", "exec", host, "sh", "-c", "echo kept >/data/row; echo kept >/anon/row"); !ok {
		t.Fatal(out)
	}

	// Suspended, it stays stopped, whatever looks at it.
	declare("    suspend: true\n")
	w.must("apply")
	stopped := id + " false no"
	if got := state(); got != stopped {
		t.Fatalf("container = %q, want %q", got, stopped)
	}
	w.stopKernel()
	w.must("get", "service/"+db)
	w.must("apply")
	if !eventually(func() bool { return w.readyReason("service/"+db) == "False Suspended" }) || state() != stopped {
		t.Errorf("after a restart of the kernel: container %q, Ready %q; want %q and Suspended", state(), w.readyReason("service/"+db), stopped)
	}
	if n := len(w.runsOf(db, "apply")); n != 3 {
		t.Errorf("%d Runs of apply, want one for each change", n)
	}
	// One started outside up1x is told, and left alone.
	docker(t, "container", "start", host)
	w.stopKernel()
	w.must("get", "service/"+db)
	if !eventually(func() bool { return w.readyReason("service/"+db) == "False RunningWhileSuspended" }) || state() != id+" true no" {
		t.Errorf("container %q started outside up1x, Ready %q; want it told and left alone", state(), w.readyReason("service/"+db))
	}

	declare("")
	w.must("apply")
	if got := state(); got != id+" true always" {
		t.Errorf("container once resumed = %q, want the same one, with its restart policy", got)
	}
	if out, ok := docker(t, "container", "exec", host, "cat", "/data/row", "/anon/row"); !ok || out != "kept\nkept\n" {
		t.Errorf("rows = %q, want both volumes as they were", out)
	}

	// up1x stop does the same without the file, until up1x start or the next
	// apply.
	for _, on := range [][]string{{"start", "service/" + db}, {"apply"}} {
		w.must("stop", "service/"+db)
		w.stopKernel()
		w.must("get", "service/"+db)
		if !eventually(func() bool { return w.readyReason("service/"+db) == "False Suspended" }) || state() != stopped {
			t.Errorf("after stop and a restart of the kernel: container %q, Ready %q; want %q and Suspended", state(), w.readyReason("service/"+db), stopped)
		}
		if out := w.must("status").stdout; !strings.Contains(out, "Stopped with suspend:\n") {
			t.Errorf("status = %q, want the Service among the stopped", out)
		}
		n := len(w.runsOf(db, "apply"))
		w.must(on...)
		if got := state(); got != id+" true always" || len(w.runsOf(db, "apply")) != n+1 {
			t.Errorf("container after %v = %q after %d more Runs, want the same one running after one", on, got, len(w.runsOf(db, "apply"))-n)
		}
	}
	if out, ok := docker(t, "container", "exec", host, "cat", "/data/row", "/anon/row"); !ok || out != "kept\nkept\n" {
		t.Errorf("rows after stop and start = %q, want both volumes as they were", out)
	}
}

func TestAServiceOfACompositionReachesItsSiblingByTheHostOfItsOutputs(t *testing.T) {
	needDocker(t)
	name := fmt.Sprintf("site-%d", time.Now().UnixNano()%1_000_000_000)
	db, web, net, data := name+"-db", name+"-web", name+"-net", name+"-data"
	var webHost, dbHost string
	t.Cleanup(func() {
		docker(t, "container", "rm", "--force", webHost, dbHost)
		docker(t, "network", "rm", net)
		docker(t, "volume", "rm", data)
	})
	w := newWorld(t)
	w.write("pkgs/site/up1x-package.yaml", "package: { name: site, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n")
	w.write("pkgs/site/defs/site.yaml", `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: sites.site.example.com }
spec:
  group: site.example.com
  names: { kind: Site, plural: sites, singular: site }
  shorthand: sites
  owner: { compose: true }
  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object } } }]
  compose:
    - { id: net, template: { apiVersion: runtime.up1x.dev/v1alpha1, kind: Network, spec: {} } }
    - { id: data, template: { apiVersion: runtime.up1x.dev/v1alpha1, kind: Volume, spec: {} } }
    - id: db
      template:
        apiVersion: runtime.up1x.dev/v1alpha1
        kind: Service
        spec: { backend: docker, image: "busybox:1.36", command: [sleep, "3600"], restart: always, networks: ["network/${self.metadata.name}-net"] }
    - id: web
      template:
        apiVersion: runtime.up1x.dev/v1alpha1
        kind: Service
        spec:
          backend: docker
          image: busybox:1.36
          command: [sleep, "3600"]
          networks: ["network/${self.metadata.name}-net"]
          env: { DB: "${db.status.outputs.host}", ID: "${db.status.outputs.container}", NET: "${net.status.outputs.name}", DATA: "${data.status.outputs.name}" }
`)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\npackages: [../../plugins/runtime, ./pkgs/site]\nsites: { "+name+": {} }\n")
	w.must("trust")
	w.must("apply")

	webHost, dbHost = w.host(web), w.host(db)
	out, ok := docker(t, "container", "exec", webHost, "sh", "-c", `echo "$DB $NET $DATA" && nslookup "$DB." && nslookup "$0."`, db)
	if !ok || !strings.HasPrefix(out, dbHost+" "+net+" "+data+"\n") {
		t.Fatalf("the program of %s sees %q, want the names of its siblings, and %s and %s found on the network", web, out, dbHost, db)
	}
	outputs := func(ref string) map[string]any {
		st, _ := w.object(ref)["status"].(map[string]any)
		o, _ := st["outputs"].(map[string]any)
		return o
	}
	first := outputs("service/" + db)
	if id, _ := docker(t, "container", "inspect", "--format={{.Id}}", dbHost); first["host"] != dbHost || first["container"] != strings.TrimSpace(id) {
		t.Errorf("outputs of %s = %v, want its name and the id %s", db, first, id)
	}

	if !eventually(func() bool { return strings.HasPrefix(w.readyReason("site/"+name), "True") }) {
		t.Errorf("status of the Composition = %v, want Ready True as its children are", w.object("site/" + name)["status"])
	}

	// The controller sees the container stopped, writes Ready False and then,
	// once it runs again, True. The outputs stay.
	if out, ok := docker(t, "container", "stop", "--time=0", dbHost); !ok {
		t.Fatalf("docker stop: %s", out)
	}
	w.stopKernel()
	w.must("get", "service/"+db)
	if !eventually(func() bool { return len(w.runsOf(db, "apply")) == 2 && w.readyReason("service/"+db) == "True Running" }) {
		t.Fatalf("the stopped container was not run again: %v", w.object("service/"+db))
	}
	if got := outputs("service/" + db); fmt.Sprint(got) != fmt.Sprint(first) {
		t.Errorf("outputs of %s after its reconcile = %v, want %v still", db, got, first)
	}
	if rs := w.runsOf(web, "apply"); len(rs) != 1 {
		t.Errorf("Runs of apply of %s = %d, want 1: what it reads did not change", web, len(rs))
	}

	// A container that is gone is run again with another id, which its
	// sibling reads: the Composition converges again.
	if out, ok := docker(t, "container", "rm", "--force", dbHost); !ok {
		t.Fatalf("docker rm: %s", out)
	}
	w.stopKernel()
	w.must("get", "service/"+db)
	if !eventually(func() bool {
		id, there := docker(t, "container", "inspect", "--format={{.Id}}", dbHost)
		env, _ := docker(t, "container", "inspect", "--format={{json .Config.Env}}", webHost)
		return there && strings.Contains(env, `"ID=`+strings.TrimSpace(id)+`"`)
	}) {
		t.Errorf("%s does not hold the id of the container of %s that was run again: %v", web, db, w.object("site/" + name)["status"])
	}
}
