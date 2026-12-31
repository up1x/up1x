package runtime

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/up1x/up1x/sdk"
)

// suspended returns r with suspend set.
func suspended(r *sdk.Request) *sdk.Request {
	r.Object.Spec["suspend"] = true
	return r
}

func TestASuspendedContainerIsKeptStoppedAndRunsOnAsTheSameOne(t *testing.T) {
	t.Parallel()
	f := newFake()
	p := &plugin{docker: f.run}
	spec := map[string]any{"backend": "docker", "image": "mariadb", "restart": "always"}
	first, err := p.ensureService(t.Context(), request("Service", "db", spec), objects(), false)
	if err != nil {
		t.Fatal(err)
	}
	c := f.get("container", dbContainer)
	anon := []mount{{"volume", strings.Repeat("ab", 32), "/var/lib/mysql"}}
	label := c.labels()[configLabel]
	c.Mounts = anon

	for range 2 {
		f.calls = nil
		res, err := p.serviceSuspend(t.Context(), suspended(request("Service", "db", spec)), backendDocker, false)
		if err != nil || res.Outputs["container"] != first.Outputs["container"] || res.Outputs["host"] != dbContainer {
			t.Fatalf("suspend = %v %v, want the outputs %v still", res, err, first.Outputs)
		}
		if c.State.Running || c.policy() != "no" || c.labels()[configLabel] != label || f.called("container rm") || f.called("container create") {
			t.Fatalf("container = %+v after %v, want it stopped, with no restart policy, and kept", c, f.calls)
		}
	}
	if f.called("container stop") || f.called("container update") {
		t.Errorf("calls of a suspend again = %v, want it only to look", f.calls)
	}

	delete(spec, "suspend")
	res, err := p.ensureService(t.Context(), request("Service", "db", spec), objects(), false)
	if err != nil || res.Outputs["container"] != first.Outputs["container"] || !c.State.Running || c.policy() != "always" || !slices.Equal(c.Mounts, anon) {
		t.Fatalf("converge once resumed = %v %v, container %+v; want the same one, running, with its restart policy and data", res, err, c)
	}

	// Another image waits until it runs again.
	spec["image"] = "mariadb:12"
	f.calls = nil
	if _, err := p.serviceSuspend(t.Context(), suspended(request("Service", "db", spec)), backendDocker, false); err != nil {
		t.Fatal(err)
	}
	if f.get("container", dbContainer) != c || c.State.Running || f.called("image") {
		t.Errorf("calls = %v, want the old container stopped and no image looked for", f.calls)
	}
	delete(spec, "suspend")
	res, err = p.ensureService(t.Context(), request("Service", "db", spec), objects(), false)
	if now := f.get("container", dbContainer); err != nil || res.Outputs["container"] == first.Outputs["container"] || !now.State.Running || !slices.Equal(now.Mounts, anon) {
		t.Errorf("converge of another image once resumed = %v %v, want a new container with the data of the old one", res, err)
	}
}

func TestAContainerThatIsHalfReplacedIsStoppedWhole(t *testing.T) {
	t.Parallel()
	f := newFake()
	p := &plugin{docker: f.run}
	for _, name := range []string{dbContainer, dbContainer + nextSuffix} {
		c := f.add("container", name, scope)
		c.State.Running, c.HostConfig.RestartPolicy.Name = true, "always"
	}
	if _, err := p.serviceSuspend(t.Context(), suspended(request("Service", "db", map[string]any{"backend": "docker"})), backendDocker, false); err != nil {
		t.Fatal(err)
	}
	for name, c := range f.res {
		if c.State.Running || c.policy() != "no" {
			t.Errorf("%s = %+v, want it stopped", name, c)
		}
	}
	if len(f.res) != 2 {
		t.Errorf("containers = %v, want both kept", f.res)
	}
	// One of another store is not stopped.
	f.add("container", webContainer, "store-b").State.Running = true
	if _, err := p.serviceSuspend(t.Context(), suspended(request("Service", "web", map[string]any{"backend": "docker"})), backendDocker, false); reasonOf(err) != "ScopeConflict" || !f.get("container", webContainer).State.Running {
		t.Errorf("suspend of the container of another store = %v, want ScopeConflict", err)
	}
}

func TestAServiceThatStartsSuspendedMakesNothing(t *testing.T) {
	for _, backend := range []string{backendDocker, backendSystemd, backendLaunchd, backendProcess} {
		p, m := unitPlugin(t)
		f := newFake()
		p.docker = f.run
		r := suspended(unitRequest(map[string]any{"backend": backend, "image": "busybox", "command": []any{"/bin/web"}}))
		res, err := p.serviceSuspend(t.Context(), r, backend, false)
		if err != nil || res.Outputs != nil {
			t.Errorf("%s: suspend = %v %v, want no outputs", backend, res, err)
		}
		if len(f.res) != 0 || f.called("image") || len(m.calls) != 0 || p.procs.get("web") != nil {
			t.Errorf("%s: containers %v, calls %v and %v; want nothing made", backend, f.res, f.calls, m.calls)
		}
	}
}

func TestASuspendedUnitStaysOffAtTheNextLoginAndKeepsItsFile(t *testing.T) {
	for _, backend := range []string{backendSystemd, backendLaunchd} {
		p, f := unitPlugin(t)
		spec := map[string]any{"backend": backend, "command": []any{"/bin/web"}, "restart": "always"}
		if _, err := p.unitApply(t.Context(), unitRequest(spec), backend, false); err != nil {
			t.Fatal(err)
		}
		u := unitFor(backend, false, "89abcdef", "web")
		file := func() string {
			t.Helper()
			data, err := os.ReadFile(u.path(p.home))
			if err != nil {
				t.Fatal(err)
			}
			return string(data)
		}
		before := file()
		// What else changed waits.
		spec["env"] = map[string]any{"A": "1"}
		for range 2 {
			res, err := p.serviceSuspend(t.Context(), suspended(unitRequest(spec)), backend, false)
			if err != nil || res.Outputs["unit"] != u.name || len(f.running) != 0 {
				t.Fatalf("%s: suspend = %v %v, running %v; want it stopped, its unit still", backend, res, err, f.running)
			}
		}
		after := file()
		if backend == backendSystemd && (f.called("systemctl --user disable --now -- "+u.name) == 0 || after != before) ||
			backend == backendLaunchd && after != strings.Replace(before, plistEnd, disabledKey+plistEnd, 1) {
			t.Errorf("%s: calls %v, file\n%s\nwant it off, and its file kept", backend, f.calls, after)
		}
		delete(spec, "suspend")
		if _, err := p.unitApply(t.Context(), unitRequest(spec), backend, false); err != nil || !f.running[u.name] || strings.Contains(file(), disabledKey) || file() == before {
			t.Errorf("%s: converge once resumed = %v, running %v, file\n%s\nwant it on, with the new variable", backend, err, f.running, file())
		}
	}
}

func TestASuspendOfAServiceOfTheMachineRunsAsRoot(t *testing.T) {
	p, f, _ := machine(t)
	spec := map[string]any{"backend": backendSystemd, "scope": "system", "command": []any{"/bin/web"}}
	if _, err := p.unitApply(t.Context(), unitRequest(spec), backendSystemd, true); err != nil {
		t.Fatal(err)
	}
	f.sudo = nil
	if _, err := p.serviceSuspend(t.Context(), suspended(unitRequest(spec)), backendSystemd, true); err != nil {
		t.Fatal(err)
	}
	if want := []string{"/bin/systemctl disable --now -- up1x-89abcdef-web.service"}; !slices.Equal(f.sudo, want) {
		t.Errorf("as root: %q, want %q", f.sudo, want)
	}
}

func TestAnAdoptOfASuspendedServiceDoesNotRunIt(t *testing.T) {
	p, m := unitPlugin(t)
	f := newFake()
	p.docker = f.run
	old := request("Service", "db", map[string]any{"backend": "docker", "image": "mariadb", "restart": "always"})
	old.FencingScope = "store-b"
	if _, err := p.ensureService(t.Context(), old, objects(), false); err != nil {
		t.Fatal(err)
	}
	r := suspended(request("Service", "db", map[string]any{"backend": "docker", "image": "mariadb", "restart": "always"}))
	if _, err := p.ensureService(t.Context(), r, objects(), true); err != nil {
		t.Fatal(err)
	}
	c := f.get("container", dbContainer)
	if len(f.res) != 1 || c.State.Running || c.policy() != "no" {
		t.Errorf("container = %+v of %d, want one, stopped", c, len(f.res))
	}
	delete(r.Object.Spec, "suspend")
	if _, err := p.ensureService(t.Context(), r, objects(), false); err != nil || f.get("container", dbContainer) != c || !c.State.Running || c.policy() != "always" {
		t.Errorf("converge once resumed = %v, container %+v; want the adopted one, running", err, c)
	}

	for _, backend := range []string{backendSystemd, backendLaunchd} {
		spec := map[string]any{"backend": backend, "command": []any{"/bin/web"}}
		other := unitRequest(spec)
		other.FencingScope = "00000000aaaaaaaa"
		if _, err := p.unitApply(t.Context(), other, backend, false); err != nil {
			t.Fatal(err)
		}
		if _, err := p.unitAdopt(t.Context(), suspended(unitRequest(spec)), backend, false); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(unitFor(backend, false, "89abcdef", "web").path(p.home)); err != nil || len(m.running) != 0 {
			t.Errorf("%s: adopt left the file %v and running %v, want the file alone", backend, err, m.running)
		}
	}
}

func TestAnAdoptOfASuspendedServiceStopsWhatRunsInItsOwnStore(t *testing.T) {
	p, m := unitPlugin(t)
	f := newFake()
	p.docker = f.run
	spec := map[string]any{"backend": "docker", "image": "mariadb", "restart": "always"}
	if _, err := p.ensureService(t.Context(), request("Service", "db", spec), objects(), false); err != nil {
		t.Fatal(err)
	}
	c := f.get("container", dbContainer)
	res, err := p.ensureService(t.Context(), suspended(request("Service", "db", spec)), objects(), true)
	if err != nil || res.Outputs["container"] != c.ID || f.get("container", dbContainer) != c || c.State.Running || c.policy() != "no" {
		t.Errorf("adopt = %v %v, container %+v; want the same one, stopped, with no restart policy", res, err, c)
	}

	for _, backend := range []string{backendSystemd, backendLaunchd} {
		u := unitFor(backend, false, "89abcdef", "web")
		for _, others := range []bool{false, true} {
			spec := map[string]any{"backend": backend, "command": []any{"/bin/web"}}
			if _, err := p.unitApply(t.Context(), unitRequest(spec), backend, false); err != nil || !m.running[u.name] {
				t.Fatalf("%s: converge = %v, running %v", backend, err, m.running)
			}
			if others {
				other := unitRequest(spec)
				other.FencingScope = "00000000aaaaaaaa"
				if _, err := p.unitApply(t.Context(), other, backend, false); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := p.unitAdopt(t.Context(), suspended(unitRequest(spec)), backend, false); err != nil || len(m.running) != 0 {
				t.Errorf("%s, with a unit of another store %v: adopt = %v, running %v; want none", backend, others, err, m.running)
			}
			if data, err := os.ReadFile(u.path(p.home)); err != nil || backend == backendLaunchd && !strings.Contains(string(data), disabledKey) {
				t.Errorf("%s: its file is %q (%v), want it kept and off", backend, data, err)
			}
		}
	}
}

func TestTheControllerNeverRunsNorStopsASuspendedService(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		set    func(*resource)
		reason string
	}{
		"stopped":    {func(c *resource) { c.HostConfig.RestartPolicy.Name = "always" }, reasonSuspended},
		"running":    {func(c *resource) { c.State.Running = true }, reasonStillRuns},
		"restarting": {func(c *resource) { c.State.Restarting = true }, reasonStillRuns},
		"gone":       {nil, reasonSuspended},
	} {
		f := newFake()
		if c.set != nil {
			c.set(f.add("container", webContainer, scope))
		}
		k := &kernelFake{}
		o := service(nil)
		o.Spec["suspend"] = true
		for range 2 {
			if err := k.plugin(f).serviceReconcile(t.Context(), o); err != nil {
				t.Fatal(err)
			}
			if len(k.statuses) != 1 || readyOf(k.statuses[0])["status"] != "False" || readyOf(k.statuses[0])["reason"] != c.reason || len(k.runs) != 0 {
				t.Fatalf("%s: statuses %v, runs %v; want Ready False %s once, and no Run", name, k.statuses, k.runs, c.reason)
			}
			if mapOf(k.statuses[0]["outputs"])["host"] != webContainer {
				t.Errorf("%s: status %v lost the outputs that others read", name, k.statuses[0])
			}
			o.Status = k.statuses[0]
			o.Status["convergedGeneration"] = 1.0
		}
		if f.called("container stop") || f.called("container start") {
			t.Errorf("%s: calls = %v, want it only to look", name, f.calls)
		}
	}

	// One that up1x only reads is as it is, whatever its spec says.
	f := newFake()
	f.add("container", webContainer, scope).State.Running = true
	k := &kernelFake{}
	o := service(nil)
	o.Metadata["annotations"], o.Spec["backend"], o.Spec["suspend"] = ownership("observed"), backendDocker, true
	if err := k.plugin(f).serviceReconcile(t.Context(), o); err != nil || readyOf(k.statuses[0])["reason"] != "Running" {
		t.Errorf("reconcile of an observed one = %v, statuses %v; want Running", err, k.statuses)
	}
}

func TestASuspendedProcessIsStoppedAndNotRunAgainByTheNextKernel(t *testing.T) {
	p, _ := unitPlugin(t)
	spec := map[string]any{"backend": backendProcess, "command": []any{"sleep", "60"}, "restart": "always"}
	r := unitRequest(spec)
	r.Workspace = t.TempDir()
	if _, err := p.processApply(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	pr := p.procs.get("web")
	if _, err := p.serviceSuspend(t.Context(), suspended(r), backendProcess, false); err != nil || p.procs.get("web") != nil || pr.state().ready {
		t.Errorf("suspend = %v, process %+v; want it stopped", err, pr.state())
	}
	k := &kernelFake{}
	kp := k.plugin(newFake())
	o := service(nil)
	o.Status["backend"], o.Spec["suspend"] = backendProcess, true
	if err := kp.serviceReconcile(t.Context(), o); err != nil || len(k.runs) != 0 || readyOf(k.statuses[0])["reason"] != reasonSuspended {
		t.Errorf("reconcile = %v, statuses %v, runs %v; want Suspended and no Run", err, k.statuses, k.runs)
	}
}
