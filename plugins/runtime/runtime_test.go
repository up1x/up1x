package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/up1x/up1x/sdk"
)

// fakeDocker holds networks, volumes and containers, by "what/name", and
// answers the commands of the docker program that the plugin runs.
type fakeDocker struct {
	res    map[string]*resource
	images map[string]string
	calls  []string
	ids    int
	builds int
	// env are the variables that docker got besides those of the plugin, by what it was
	// asked, such as "container create".
	env map[string][]string
}

func newFake() *fakeDocker {
	return &fakeDocker{res: map[string]*resource{}, images: map[string]string{}}
}

func (f *fakeDocker) run(ctx context.Context, args ...string) ([]byte, error) {
	f.calls = append(f.calls, strings.Join(args, " "))
	what, verb := args[0], args[1]
	if env := dockerEnv(ctx); env != nil {
		if f.env == nil {
			f.env = map[string][]string{}
		}
		f.env[what+" "+verb] = env
	}
	switch verb {
	case "ls":
		var out []string
		if label, ok := strings.CutPrefix(args[2], "--filter=label="); ok {
			k, v, _ := strings.Cut(label, "=")
			for key, r := range f.res {
				if strings.HasPrefix(key, what+"/") && r.labels()[k] == v {
					out = append(out, r.labels()[scopeLabel])
				}
			}
			return []byte(strings.Join(out, "\n") + "\n"), nil
		}
		value := strings.TrimPrefix(args[2], "--filter=name=")
		for key, r := range f.res {
			if strings.HasPrefix(key, what+"/") && strings.Contains(r.Name, value) {
				out = append(out, r.Name)
			}
		}
		return []byte(strings.Join(out, "\n") + "\n"), nil
	case "inspect":
		if what == "image" {
			id, ok := f.images[args[len(args)-1]]
			if !ok {
				return nil, errors.New("no such image")
			}
			return []byte(id + "\n"), nil
		}
		r := f.get(what, args[len(args)-1])
		if r == nil {
			return nil, errors.New("no such object")
		}
		return json.Marshal([]resource{*r})
	case "create":
		return f.create(what, args[2:])
	case "rm":
		r := f.get(what, args[len(args)-1])
		if r == nil {
			return nil, errors.New("no such object")
		}
		delete(f.res, what+"/"+r.Name)
		return nil, nil
	case "pull":
		f.images[args[len(args)-1]] = "sha256:pulled"
		return nil, nil
	case "build":
		for _, a := range args {
			if tag, ok := strings.CutPrefix(a, "--tag="); ok {
				f.builds++
				f.images[tag] = fmt.Sprintf("sha256:built%d", f.builds)
			}
		}
		return nil, nil
	case "rename":
		r := f.get(what, args[len(args)-2])
		delete(f.res, what+"/"+r.Name)
		r.Name = args[len(args)-1]
		f.res[what+"/"+r.Name] = r
		return nil, nil
	case "start":
		f.get(what, args[len(args)-1]).State.Running = true
		return nil, nil
	case "stop":
		f.get(what, args[len(args)-1]).State.Running = false
		return nil, nil
	case "update":
		f.get(what, args[len(args)-1]).HostConfig.RestartPolicy.Name = strings.TrimPrefix(args[2], "--restart=")
		return nil, nil
	}
	return nil, nil
}

func (f *fakeDocker) get(what, nameOrID string) *resource {
	for key, r := range f.res {
		if strings.HasPrefix(key, what+"/") && (r.Name == nameOrID || r.ID == nameOrID) {
			return r
		}
	}
	return nil
}

func (f *fakeDocker) create(what string, args []string) ([]byte, error) {
	f.ids++
	r := &resource{ID: fmt.Sprintf("id%d", f.ids), Labels: map[string]string{}, Options: map[string]string{}}
	for i, a := range args {
		k, v, _ := strings.Cut(a, "=")
		switch k {
		case "--driver":
			r.Driver = v
		case "--internal":
			r.Internal = true
		case "--label":
			lk, lv, _ := strings.Cut(v, "=")
			r.Labels[lk] = lv
		case "--opt":
			ok, ov, _ := strings.Cut(v, "=")
			r.Options[ok] = ov
		case "--name":
			r.Name = v
		case "--mount":
			m := mount{Type: "volume"}
			for kv := range strings.SplitSeq(a, ",") {
				if s, ok := strings.CutPrefix(kv, "source="); ok {
					m.Name = s
				} else if s, ok := strings.CutPrefix(kv, "target="); ok {
					m.Destination = s
				}
			}
			r.Mounts = append(r.Mounts, m)
		case "--restart":
			r.HostConfig.RestartPolicy.Name = v
		case "--":
			if r.Name == "" {
				r.Name = args[i+1]
			}
		}
		if k == "--" {
			break
		}
	}
	if what == "container" {
		r.Config.Labels, r.Labels = r.Labels, nil
	}
	if f.get(what, r.Name) != nil {
		return nil, errors.New("name in use")
	}
	f.res[what+"/"+r.Name] = r
	return []byte(r.ID + "\n"), nil
}

// add adds a resource made outside the plugin, marked with scope unless it
// is empty.
func (f *fakeDocker) add(what, name, scope string) *resource {
	r := &resource{ID: "outside-" + name, Name: name, Driver: "local", Labels: map[string]string{}}
	if scope != "" {
		r.Labels[scopeLabel] = scope
	}
	if what == "container" {
		r.Config.Labels, r.Labels = r.Labels, nil
	}
	f.res[what+"/"+name] = r
	return r
}

func (f *fakeDocker) called(prefix string) bool {
	return slices.ContainsFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, prefix) })
}

const scope = "store-a"

// The containers of the Services web and db of the store.
var webContainer, dbContainer = containerName("web", scope), containerName("db", scope)

func request(kind, name string, spec map[string]any) *sdk.Request {
	return &sdk.Request{
		FencingScope: scope, FencingToken: 1,
		Object: sdk.Object{APIVersion: apiVersion, Kind: kind, Metadata: map[string]any{"name": name}, Spec: spec},
	}
}

// objects stands in for the kernel that gives the objects a Service refers
// to.
func objects(objs ...sdk.Object) getFunc {
	return func(_ context.Context, ref sdk.ObjectRef) (sdk.Object, error) {
		for _, o := range objs {
			if o.Kind == ref.Kind && o.Name() == ref.Name {
				return o, nil
			}
		}
		return sdk.Object{}, &sdk.Error{Code: sdk.CodeNotFound, Message: "not found"}
	}
}

func reasonOf(err error) string {
	if e, ok := errors.AsType[*sdk.Error](err); ok {
		return e.Reason
	}
	return ""
}

func TestAVolumeThatAnotherStoreMarkedIsAConflictOnConverge(t *testing.T) {
	t.Parallel()
	f := newFake()
	f.add("volume", "data", "store-b")
	p := &plugin{docker: f.run}
	_, err := p.volumeApply(t.Context(), request("Volume", "data", map[string]any{"driver": "local"}))
	if e, ok := errors.AsType[*sdk.Error](err); !ok || e.Code != sdk.CodeConflict || e.Reason != "ScopeConflict" {
		t.Fatalf("converge = %v, want a Conflict ScopeConflict", err)
	}
	if f.called("volume rm") || f.called("volume create") {
		t.Errorf("calls = %v, want the volume left alone", f.calls)
	}
}

func TestAVolumeMadeOutsideUp1xIsAConflictOnConvergeAndRemove(t *testing.T) {
	t.Parallel()
	f := newFake()
	f.add("volume", "data", "")
	p := &plugin{docker: f.run}
	r := request("Volume", "data", map[string]any{"driver": "local"})
	if _, err := p.volumeApply(t.Context(), r); reasonOf(err) != "NotCreatedByUp1x" {
		t.Errorf("converge = %v, want NotCreatedByUp1x", err)
	}
	if _, err := p.volumeRemove(t.Context(), r); reasonOf(err) != "NotCreatedByUp1x" {
		t.Errorf("remove = %v, want NotCreatedByUp1x", err)
	}
	if f.called("volume rm") {
		t.Errorf("calls = %v, want no volume rm", f.calls)
	}
}

func TestAVolumeIsCreatedOnceAndNeverCreatedAgain(t *testing.T) {
	t.Parallel()
	f := newFake()
	p := &plugin{docker: f.run}
	spec := map[string]any{"name": "shop_data", "driver": "local", "labels": map[string]any{"team": "a"}}
	res, err := p.volumeApply(t.Context(), request("Volume", "data", spec))
	if err != nil || res.Outputs["name"] != "shop_data" {
		t.Fatalf("converge = %v %v, want shop_data", res, err)
	}
	v := f.get("volume", "shop_data")
	if v.Labels[scopeLabel] != scope || v.Labels["team"] != "a" {
		t.Errorf("labels = %v, want the mark and team", v.Labels)
	}
	if _, err := p.volumeApply(t.Context(), request("Volume", "data", spec)); err != nil {
		t.Errorf("converge again = %v", err)
	}
	spec["labels"] = map[string]any{"team": "b"}
	if _, err := p.volumeApply(t.Context(), request("Volume", "data", spec)); reasonOf(err) != "VolumeChanged" {
		t.Errorf("converge of a changed volume = %v, want VolumeChanged", err)
	}
	if f.called("volume rm") {
		t.Errorf("calls = %v, want no volume rm", f.calls)
	}
}

func TestANetworkWhoseSpecChangedIsCreatedAgain(t *testing.T) {
	t.Parallel()
	f := newFake()
	p := &plugin{docker: f.run}
	spec := map[string]any{"driver": "bridge", "internal": false}
	if _, err := p.networkApply(t.Context(), request("Network", "net", spec)); err != nil {
		t.Fatal(err)
	}
	spec["internal"] = true
	if _, err := p.networkApply(t.Context(), request("Network", "net", spec)); err != nil {
		t.Fatal(err)
	}
	if n := f.get("network", "net"); !n.Internal || !f.called("network rm -- net") {
		t.Errorf("network = %+v after %v, want it created again internal", n, f.calls)
	}
}

func TestAdoptMovesTheMarkOfANetworkAndAContainer(t *testing.T) {
	t.Parallel()
	f := newFake()
	f.add("network", "net", "store-b").Driver = "bridge"
	f.add("container", containerName("web", "store-b"), "store-b")
	p := &plugin{docker: f.run}
	net := request("Network", "net", map[string]any{"driver": "bridge"})
	net.FromScope = "store-c"
	if _, err := p.networkAdopt(t.Context(), net); reasonOf(err) != "ScopeConflict" {
		t.Errorf("adopt from store-c of a network of store-b = %v, want ScopeConflict", err)
	}
	net.FromScope = "store-b"
	if _, err := p.networkAdopt(t.Context(), net); err != nil {
		t.Fatal(err)
	}
	if got := f.get("network", "net").Labels[scopeLabel]; got != scope {
		t.Errorf("mark of the network = %q, want %q", got, scope)
	}
	svc := request("Service", "web", map[string]any{"backend": "docker", "image": "busybox"})
	// A container without the label of its object is found only by its scope.
	if res, err := p.ensureService(t.Context(), svc, objects(), true); err != nil || res.Outputs != nil || f.called("container rm") {
		t.Fatalf("adopt = %v %v, calls %v; want nothing taken over", res, err, f.calls)
	}
	svc.FromScope = "store-b"
	res, err := p.ensureService(t.Context(), svc, objects(), true)
	if err != nil || res.Outputs["host"] != webContainer {
		t.Fatalf("adopt = %v %v, want the host %s", res, err, webContainer)
	}
	if f.get("container", containerName("web", "store-b")) != nil {
		t.Error("the container of store-b is still there")
	}
	if got := f.get("container", webContainer).labels()[scopeLabel]; got != scope {
		t.Errorf("mark of the container = %q, want %q", got, scope)
	}
}

func TestRemovingAServiceNeverRemovesItsVolumes(t *testing.T) {
	t.Parallel()
	f := newFake()
	p := &plugin{docker: f.run}
	vol := request("Volume", "data", map[string]any{"name": "shop_data", "driver": "local"})
	if _, err := p.volumeApply(t.Context(), vol); err != nil {
		t.Fatal(err)
	}
	svc := request("Service", "db", map[string]any{
		"backend": "docker", "image": "mariadb",
		"volumes": []any{map[string]any{"volume": "volume/data", "path": "/var/lib/mysql"}},
	})
	if _, err := p.ensureService(t.Context(), svc, objects(vol.Object), false); err != nil {
		t.Fatal(err)
	}
	if !f.called("container create --name="+dbContainer) || !slices.ContainsFunc(f.calls, func(c string) bool {
		return strings.Contains(c, "--mount=type=volume,source=shop_data,target=/var/lib/mysql ")
	}) {
		t.Fatalf("calls = %v, want the volume shop_data mounted", f.calls)
	}
	if _, err := p.serviceRemove(t.Context(), svc); err != nil {
		t.Fatal(err)
	}
	if f.get("container", dbContainer) != nil || f.get("volume", "shop_data") == nil {
		t.Errorf("after remove: container %v, volume %v; want only the container gone", f.get("container", dbContainer), f.get("volume", "shop_data"))
	}
	for _, c := range f.calls {
		if strings.Contains(c, "--volumes") || strings.HasPrefix(c, "volume rm") {
			t.Errorf("call %q removes volumes", c)
		}
	}
}

func TestAServiceRunsItsContainerAgainOnlyWhenItsSpecChanged(t *testing.T) {
	t.Parallel()
	f := newFake()
	p := &plugin{docker: f.run}
	spec := map[string]any{"backend": "docker", "image": "busybox", "command": []any{"sleep", "60"}, "restart": "never"}
	first, err := p.ensureService(t.Context(), request("Service", "web", spec), objects(), false)
	if err != nil {
		t.Fatal(err)
	}
	f.get("container", webContainer).State.Running = false
	again, err := p.ensureService(t.Context(), request("Service", "web", spec), objects(), false)
	if err != nil || again.Outputs["container"] != first.Outputs["container"] || !f.called("container start") {
		t.Fatalf("converge of a stopped container = %v %v, want it started again, %v", again, err, f.calls)
	}
	spec["command"] = []any{"sleep", "120"}
	changed, err := p.ensureService(t.Context(), request("Service", "web", spec), objects(), false)
	if err != nil || changed.Outputs["container"] == first.Outputs["container"] {
		t.Fatalf("converge of a changed spec = %v %v, want a new container", changed, err)
	}
	if changed.Outputs["host"] != webContainer {
		t.Errorf("outputs = %v, want the host of its container", changed.Outputs)
	}
}

func TestAContainerOfAnAgentIsMarkedAndThatAloneNeverRunsItAgain(t *testing.T) {
	t.Parallel()
	f := newFake()
	p := &plugin{docker: f.run}
	r := request("Service", "web", map[string]any{"backend": "docker", "image": "busybox", "env": map[string]any{"UP1X_AGENT": "0"}, "restart": "never"})
	r.FromAgent = true
	first, err := p.ensureService(t.Context(), r, objects(), false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(f.calls, func(c string) bool {
		return strings.HasPrefix(c, "container create") && strings.Contains(c, "--env=UP1X_AGENT=0 --env=UP1X_AGENT=1 --restart=no")
	}) {
		t.Errorf("calls = %q, want the mark after the variable of the spec", f.calls)
	}
	r.FromAgent = false
	if again, err := p.ensureService(t.Context(), r, objects(), false); err != nil || again.Outputs["container"] != first.Outputs["container"] {
		t.Errorf("converge by a person = %v %v, want the same container", again, err)
	}
}

func TestAContainerMadeOutsideUp1xIsNeverReplaced(t *testing.T) {
	t.Parallel()
	f := newFake()
	f.add("container", webContainer, "")
	p := &plugin{docker: f.run}
	svc := request("Service", "web", map[string]any{"backend": "docker", "image": "busybox"})
	if _, err := p.ensureService(t.Context(), svc, objects(), false); reasonOf(err) != "NotCreatedByUp1x" {
		t.Errorf("converge = %v, want NotCreatedByUp1x", err)
	}
	if _, err := p.ensureService(t.Context(), svc, objects(), true); reasonOf(err) != "NotCreatedByUp1x" {
		t.Errorf("adopt = %v, want NotCreatedByUp1x", err)
	}
	if _, err := p.serviceRemove(t.Context(), svc); reasonOf(err) != "NotCreatedByUp1x" {
		t.Errorf("remove = %v, want NotCreatedByUp1x", err)
	}
	if f.called("container rm") || f.called("container create") {
		t.Errorf("calls = %v, want the container left alone", f.calls)
	}
}

func TestAContainerNamedAsTheServiceIsLeftBesideItAndNeverAdopted(t *testing.T) {
	t.Parallel()
	svc := request("Service", "db", map[string]any{"backend": "docker", "image": "busybox"})
	f := newFake()
	f.add("container", "db", "")
	p := &plugin{docker: f.run}
	if _, err := p.ensureService(t.Context(), svc, objects(), true); reasonOf(err) != "NotCreatedByUp1x" {
		t.Errorf("adopt = %v, want NotCreatedByUp1x", err)
	}
	if _, err := p.ensureService(t.Context(), svc, objects(), false); err != nil {
		t.Errorf("converge = %v, want a container of its own", err)
	}
	if _, err := p.serviceRemove(t.Context(), svc); err != nil || f.get("container", "db") == nil || len(f.res) != 1 {
		t.Errorf("remove = %v, left %v; want db of the other tool alone", err, f.res)
	}

	// One that this Store marked under that name is run again under its own.
	f = newFake()
	f.add("container", "db", scope)
	p = &plugin{docker: f.run}
	if res, err := p.ensureService(t.Context(), svc, objects(), true); err != nil || res.Outputs["host"] != dbContainer || len(f.res) != 1 || f.get("container", dbContainer) == nil {
		t.Errorf("adopt = %v %v, left %v; want %s alone", res, err, f.res, dbContainer)
	}
}

func TestAnAdoptWithoutAScopeTakesOverTheOneContainerOfAnotherStore(t *testing.T) {
	t.Parallel()
	anon := []mount{{"volume", strings.Repeat("ab", 32), "/var/lib/mysql"}}
	f := newFake()
	p := &plugin{docker: f.run}
	of := func(name, scope string) *sdk.Request {
		r := request("Service", name, map[string]any{"backend": "docker", "image": "mariadb"})
		r.FencingScope = scope
		return r
	}
	run := func(name, scope string) {
		t.Helper()
		if _, err := p.ensureService(t.Context(), of(name, scope), objects(), false); err != nil {
			t.Fatal(err)
		}
	}
	run("db", "store-b")
	f.get("container", "db-store-b").Mounts = anon
	// One of a Service whose name only begins alike is no concern of it.
	run("db2", "store-c")
	res, err := p.ensureService(t.Context(), of("db", scope), objects(), true)
	if err != nil || res.Outputs["host"] != dbContainer {
		t.Fatalf("adopt = %v %v, want %s", res, err, dbContainer)
	}
	if c := f.get("container", dbContainer); c == nil || !slices.Equal(c.Mounts, anon) || len(f.res) != 2 {
		t.Errorf("after the adopt %v, want %s with the data and db2", f.res, dbContainer)
	}

	// With one of its own, this store takes none.
	run("db", "store-b")
	if res, err := p.ensureService(t.Context(), of("db", scope), objects(), true); err != nil || res.Outputs["host"] != dbContainer || f.get("container", "db-store-b") == nil {
		t.Errorf("adopt again = %v %v, want that of store-b left alone", res, err)
	}

	run("db", "store-c")
	calls := len(f.calls)
	if _, err := p.ensureService(t.Context(), of("db", "store-d"), objects(), true); reasonOf(err) != "SeveralScopes" {
		t.Errorf("adopt with containers of three stores = %v, want SeveralScopes", err)
	}
	for _, c := range f.calls[calls:] {
		if !strings.HasPrefix(c, "container ls") && !strings.HasPrefix(c, "container inspect") {
			t.Errorf("call %q of an adopt that is refused, want it only to look", c)
		}
	}
}

func TestAServiceThatIsOnlyObservedNowKeepsItsContainer(t *testing.T) {
	t.Parallel()
	f := newFake()
	k := &kernelFake{}
	o := service(nil)
	o.Metadata["ownership"], o.Spec["backend"] = "observed", backendDocker
	c := f.add("container", webContainer, scope)
	c.State.Running = true
	o.Status["outputs"] = map[string]any{"host": webContainer, "container": c.ID}
	step := reconciled(t, k, k.plugin(f).serviceReconcile, &o)
	if st := step(); readyOf(st)["status"] != "True" || mapOf(st["outputs"])["host"] != webContainer {
		t.Errorf("status = %v, want it Ready with the host %s", st, webContainer)
	}
	// Once that is gone, one of its name counts.
	delete(f.res, "container/"+webContainer)
	f.add("container", "web", "").State.Running = true
	if st := step(); readyOf(st)["status"] != "True" || mapOf(st["outputs"])["host"] != "web" {
		t.Errorf("status = %v, want it Ready with the host web", st)
	}
	delete(f.res, "container/web")
	if st := step(); readyOf(st)["reason"] != containerMissing || st["outputs"] != nil {
		t.Errorf("status = %v, want %s without outputs", st, containerMissing)
	}
}

func TestAnAdoptAfterAnApplyTakesOverTheContainerOfTheOldStoreWithItsData(t *testing.T) {
	t.Parallel()
	anon := []mount{{"volume", strings.Repeat("ab", 32), "/var/lib/mysql"}}
	old := containerName("db", "store-b")
	for _, fail := range []string{"", "container create", "container rm", "container rename", "container start"} {
		f := newFake()
		fails := 0
		p := &plugin{docker: func(ctx context.Context, args ...string) ([]byte, error) {
			if fail != "" && strings.HasPrefix(strings.Join(args, " "), fail) {
				// The adopt that goes on from there fails once more, one step later.
				if fails++; fails < 3 {
					return nil, errors.New("it failed")
				}
			}
			// The old container holds the port of the Service while it is there.
			if args[1] == "start" && f.get("container", old) != nil {
				return nil, errors.New("port is already allocated")
			}
			return f.run(ctx, args...)
		}}
		svc := request("Service", "db", map[string]any{"backend": "docker", "image": "mariadb", "ports": []any{"3306:3306"}})
		f.add("container", old, "store-b").Mounts = anon
		// What the apply after a fork left: a container of this store, without data.
		f.add("container", dbContainer, scope).Mounts = []mount{{"volume", strings.Repeat("cd", 32), "/var/lib/mysql"}}
		svc.FromScope = "store-b"
		for i := range 4 {
			_, err := p.ensureService(t.Context(), svc, objects(), true)
			if err == nil {
				break
			}
			if fail == "" || i == 3 {
				t.Fatalf("%q fails: adopt = %v", fail, err)
			}
		}
		c := f.get("container", dbContainer)
		if len(f.res) != 1 || c == nil || !c.State.Running || c.labels()[scopeLabel] != scope || !slices.Equal(c.Mounts, anon) {
			t.Errorf("%q failed, then %+v of %d containers; want that of this store alone, running with the data of the old one", fail, c, len(f.res))
		}
		if slices.ContainsFunc(f.calls, func(c string) bool { return strings.Contains(c, "--volumes") }) {
			t.Errorf("calls = %v, want no volume removed", f.calls)
		}
		// Adopted already, it stays as it is.
		id := c.ID
		if res, err := p.ensureService(t.Context(), svc, objects(), true); err != nil || res.Outputs["container"] != id {
			t.Errorf("adopt again = %v %v, want the same container", res, err)
		}
	}
}

func TestServicesOfTheSameNameInTwoStoresNeverMeet(t *testing.T) {
	t.Parallel()
	f := newFake()
	p := &plugin{docker: f.run}
	net := request("Network", "net", map[string]any{"name": "shared", "driver": "bridge"})
	spec := map[string]any{"backend": "docker", "image": "busybox", "networks": []any{"network/net"}}
	of := func(scope string) *sdk.Request {
		r := request("Service", "db", maps.Clone(spec))
		r.FencingScope = scope
		return r
	}
	hosts := map[string]any{}
	for _, scope := range []string{"store-a", "store-b"} {
		res, err := p.ensureService(t.Context(), of(scope), objects(net.Object), false)
		if err != nil {
			t.Fatal(err)
		}
		hosts[scope] = res.Outputs["host"]
	}
	if hosts["store-a"] != "db-store-a" || hosts["store-b"] != "db-store-b" || len(f.res) != 2 {
		t.Fatalf("hosts = %v, containers %v; want one of each store", hosts, f.res)
	}
	if !slices.ContainsFunc(f.calls, func(c string) bool { return strings.Contains(c, " --network=name=shared,alias=db ") }) {
		t.Errorf("calls = %v, want db as an alias on the network", f.calls)
	}
	other := f.get("container", "db-store-b").ID
	spec["command"] = []any{"sleep", "1"}
	if _, err := p.ensureService(t.Context(), of("store-a"), objects(net.Object), false); err != nil {
		t.Fatal(err)
	}
	if _, err := p.serviceRemove(t.Context(), of("store-a")); err != nil {
		t.Fatal(err)
	}
	if c := f.get("container", "db-store-b"); len(f.res) != 1 || c == nil || c.ID != other {
		t.Errorf("after a change and a remove in store-a: %v, want the container of store-b as it was", f.res)
	}
	if got := networkArg("bridge", "db"); got != "--network=bridge" {
		t.Errorf("the network bridge = %s, which takes no alias", got)
	}
}

func TestANetworkMadeOutsideUp1xIsNeverAdopted(t *testing.T) {
	t.Parallel()
	f := newFake()
	f.add("network", "net", "")
	p := &plugin{docker: f.run}
	if _, err := p.networkAdopt(t.Context(), request("Network", "net", map[string]any{"driver": "bridge"})); reasonOf(err) != "NotCreatedByUp1x" {
		t.Errorf("adopt = %v, want NotCreatedByUp1x", err)
	}
	if f.called("network rm") || f.called("network create") {
		t.Errorf("calls = %v, want the network left alone", f.calls)
	}
}

func TestAContainerWhoseNameHoldsThatOfTheServiceIsLeftAlone(t *testing.T) {
	t.Parallel()
	f := newFake()
	f.add("container", webContainer+"2", "")
	p := &plugin{docker: f.run}
	svc := request("Service", "web", map[string]any{"backend": "docker", "image": "busybox"})
	if _, err := p.ensureService(t.Context(), svc, objects(), false); err != nil {
		t.Fatal(err)
	}
	if _, err := p.serviceRemove(t.Context(), svc); err != nil {
		t.Fatal(err)
	}
	if f.get("container", webContainer+"2") == nil || f.called("container rm --force -- outside-"+webContainer+"2") {
		t.Errorf("calls = %v, want web2 left alone", f.calls)
	}
	if !f.called("container create --name=" + webContainer + " ") {
		t.Errorf("calls = %v, want web run", f.calls)
	}
}

func TestTwoObjectsNeverShareAVolume(t *testing.T) {
	t.Parallel()
	f := newFake()
	p := &plugin{docker: f.run}
	spec := map[string]any{"name": "shared", "driver": "local"}
	if _, err := p.volumeApply(t.Context(), request("Volume", "a", spec)); err != nil {
		t.Fatal(err)
	}
	if _, err := p.volumeApply(t.Context(), request("Volume", "b", spec)); reasonOf(err) != "OtherObject" {
		t.Errorf("converge of a second Volume = %v, want OtherObject", err)
	}
	if _, err := p.volumeRemove(t.Context(), request("Volume", "b", spec)); reasonOf(err) != "OtherObject" || f.get("volume", "shared") == nil {
		t.Errorf("remove by a second Volume = %v, want OtherObject and the volume kept", err)
	}
}

func TestADriverOfAPluginMatchesWithItsTag(t *testing.T) {
	t.Parallel()
	f := newFake()
	p := &plugin{docker: f.run}
	spec := map[string]any{"driver": "vieux/sshfs"}
	if _, err := p.volumeApply(t.Context(), request("Volume", "data", spec)); err != nil {
		t.Fatal(err)
	}
	f.get("volume", "data").Driver = "vieux/sshfs:latest"
	if _, err := p.volumeApply(t.Context(), request("Volume", "data", spec)); err != nil {
		t.Errorf("converge again = %v, want the volume kept", err)
	}
	for got, ok := range map[string]bool{"vieux/sshfs:latest": true, "vieux/sshfs:1.0": false, "local": false} {
		if sameDriver(got, "vieux/sshfs") != ok {
			t.Errorf("sameDriver(%s, vieux/sshfs) = %v", got, !ok)
		}
	}
	if sameDriver("localhost:5000/x:latest", "localhost:5000/x") != true || sameDriver("x:2", "x:2") != true {
		t.Error("sameDriver of a registry with a port or a tag")
	}
}

func TestARebuiltImageRunsTheContainerAgain(t *testing.T) {
	t.Parallel()
	f := newFake()
	p := &plugin{docker: f.run}
	r := request("Service", "web", map[string]any{"backend": "docker", "build": map[string]any{"context": map[string]any{"path": "web"}}})
	r.Dirs = map[string]string{"web": "/copy/web"}
	first, err := p.ensureService(t.Context(), r, objects(), false)
	if err != nil {
		t.Fatal(err)
	}
	if !f.called("image build --tag=up1x-web-store-a -- /copy/web") {
		t.Errorf("calls = %v, want a build tagged with the store", f.calls)
	}
	again, err := p.ensureService(t.Context(), r, objects(), false)
	if err != nil || again.Outputs["container"] == first.Outputs["container"] {
		t.Errorf("converge after a new build = %v %v, want a new container", again, err)
	}

	// A pulled image with the same id keeps its container.
	r = request("Service", "db", map[string]any{"backend": "docker", "image": "mariadb"})
	one, err := p.ensureService(t.Context(), r, objects(), false)
	if err != nil {
		t.Fatal(err)
	}
	two, err := p.ensureService(t.Context(), r, objects(), false)
	if err != nil || two.Outputs["container"] != one.Outputs["container"] || !f.called("image pull --quiet -- mariadb") {
		t.Errorf("converge again = %v %v, want the same container", two, err)
	}
}

func TestABuildNeedsItsFolderAndAFileInIt(t *testing.T) {
	t.Parallel()
	p := &plugin{docker: newFake().run}
	r := request("Service", "web", map[string]any{"backend": "docker", "build": map[string]any{"context": map[string]any{"path": "web"}}})
	if _, err := p.build(t.Context(), r, scope); reasonOf(err) != "NoBuildContext" {
		t.Errorf("build without the folder = %v, want NoBuildContext", err)
	}
	r.Dirs = map[string]string{"web": "/copy/web"}
	r.Object.Spec["build"].(map[string]any)["dockerfile"] = "../Dockerfile"
	if _, err := p.build(t.Context(), r, scope); reasonOf(err) != "InvalidSpec" {
		t.Errorf("build with a Dockerfile outside = %v, want InvalidSpec", err)
	}
	f := newFake()
	p = &plugin{docker: f.run}
	r.Object.Spec["build"].(map[string]any)["dockerfile"] = "docker/Dockerfile"
	r.Object.Spec["image"] = "shop/web:1"
	if image, err := p.build(t.Context(), r, scope); err != nil || image != "shop/web:1" ||
		!f.called("image build --tag=shop/web:1 --file=/copy/web/docker/Dockerfile -- /copy/web") {
		t.Errorf("build = %q %v, calls %v", image, err, f.calls)
	}
}

func TestTheArgumentsOfAContainerAreExactAndStable(t *testing.T) {
	t.Parallel()
	spec := map[string]any{
		"backend": "docker", "image": "busybox",
		"entrypoint": []any{"a", "b"}, "command": []any{"c"}, "restart": "never",
		"healthcheck": map[string]any{"test": "true", "interval": "5s", "timeout": "2s", "retries": 3.0},
		"ports":       []any{"8080:80", "127.0.0.1:53:53/udp"},
		"env":         map[string]any{"B": "2", "A": "1"},
		"user":        "1000:1000",
	}
	want := "--env=A=1 --env=B=2 --publish=8080:80 --publish=127.0.0.1:53:53/udp --user=1000:1000 --restart=no " +
		"--health-cmd=true --health-interval=5s --health-retries=3 --health-timeout=2s --entrypoint=a -- busybox b c"
	for range 20 {
		args, err := runArgs(t.Context(), request("Service", "web", spec), objects(), "busybox")
		if got := strings.Join(args, " "); err != nil || got != want {
			t.Fatalf("runArgs =\n%s %v\nwant\n%s", got, err, want)
		}
	}
}

func TestTheAnonymousVolumesOfAContainerRunAgainAreKept(t *testing.T) {
	t.Parallel()
	f := newFake()
	p := &plugin{docker: f.run}
	spec := map[string]any{"backend": "docker", "image": "mariadb", "env": map[string]any{"A": "1"}}
	if _, err := p.ensureService(t.Context(), request("Service", "db", spec), objects(), false); err != nil {
		t.Fatal(err)
	}
	anon := strings.Repeat("ab", 32)
	c := f.get("container", dbContainer)
	c.Mounts = append(c.Mounts, mount{"volume", anon, "/var/lib/mysql"}, mount{"volume", "named", "/old"})
	spec["env"] = map[string]any{"A": "2"}
	if _, err := p.ensureService(t.Context(), request("Service", "db", spec), objects(), false); err != nil {
		t.Fatal(err)
	}
	if got := f.get("container", dbContainer).Mounts; !slices.Equal(got, []mount{{"volume", anon, "/var/lib/mysql"}}) {
		t.Errorf("mounts of the container run again = %v, want only the anonymous volume", got)
	}
}

func TestAContainerKeepsItsAnonymousVolumesWhereverARunAgainFails(t *testing.T) {
	t.Parallel()
	anon := []mount{{"volume", strings.Repeat("ab", 32), "/var/lib/mysql"}}
	for _, fail := range []string{"container create", "container rm", "container rename", "container start"} {
		f := newFake()
		broken := false
		p := &plugin{docker: func(ctx context.Context, args ...string) ([]byte, error) {
			if broken && strings.HasPrefix(strings.Join(args, " "), fail) {
				return nil, errors.New("it failed")
			}
			return f.run(ctx, args...)
		}}
		spec := map[string]any{"backend": "docker", "image": "mariadb"}
		apply := func() error {
			_, err := p.ensureService(t.Context(), request("Service", "db", spec), objects(), false)
			return err
		}
		if err := apply(); err != nil {
			t.Fatal(err)
		}
		f.get("container", dbContainer).Mounts = anon
		broken = true
		for _, v := range []string{"1", "2"} {
			spec["env"] = map[string]any{"A": v}
			if err := apply(); err == nil {
				t.Errorf("%s fails: converge passed", fail)
			}
		}
		broken = false
		spec["env"] = map[string]any{"A": "3"}
		if err := apply(); err != nil {
			t.Errorf("%s failed, converge again = %v", fail, err)
		}
		c := f.get("container", dbContainer)
		if c == nil || !c.State.Running || !slices.Equal(c.Mounts, anon) || len(f.res) != 1 {
			t.Errorf("%s failed, then %+v of %d containers; want db alone, running with its volume", fail, c, len(f.res))
		}
	}
}

func TestAContainerRemovedWhileItIsLookedAtIsMadeAgainWithItsData(t *testing.T) {
	t.Parallel()
	anon := []mount{{"volume", strings.Repeat("ab", 32), "/var/lib/mysql"}}
	for _, at := range []string{"container inspect", "container start", "a removal under way"} {
		f := newFake()
		goes, removed, looks := false, false, 0
		p := &plugin{docker: func(ctx context.Context, args ...string) ([]byte, error) {
			if goes && !removed && strings.HasPrefix(strings.Join(args, " "), at) {
				removed = true
				delete(f.res, "container/"+dbContainer)
				return nil, errors.New("No such container")
			}
			c := f.get("container", dbContainer)
			switch {
			case !goes || removed || at != "a removal under way":
			case args[1] == "start":
				c.State.Status = "removing"
				return nil, errors.New("container is marked for removal and cannot be started")
			case args[1] == "inspect" && c.State.Status == "removing":
				if looks++; looks == 3 {
					removed = true
					delete(f.res, "container/"+dbContainer)
				}
			}
			return f.run(ctx, args...)
		}}
		apply := func() (*sdk.Result, error) {
			return p.ensureService(t.Context(), request("Service", "db", map[string]any{"backend": "docker", "image": "mariadb"}), objects(), false)
		}
		first, err := apply()
		if err != nil {
			t.Fatal(err)
		}
		c := f.get("container", dbContainer)
		c.Mounts, c.State.Running, goes = anon, false, true
		again, err := apply()
		if err != nil || !removed || again.Outputs["container"] == first.Outputs["container"] {
			t.Fatalf("removed at %s: converge = %v %v, want another container", at, again, err)
		}
		c = f.get("container", dbContainer)
		if c == nil || !c.State.Running || at != "container inspect" && !slices.Equal(c.Mounts, anon) {
			t.Errorf("removed at %s: container = %+v, want one that runs, with the volume of the old one", at, c)
		}
	}
	// One that cannot start for another reason stays, and the converge fails.
	f := newFake()
	p := &plugin{docker: func(ctx context.Context, args ...string) ([]byte, error) {
		if args[1] == "start" {
			return nil, errors.New("port is already allocated")
		}
		return f.run(ctx, args...)
	}}
	r := request("Service", "db", map[string]any{"backend": "docker", "image": "mariadb"})
	for range 2 {
		if _, err := p.ensureService(t.Context(), r, objects(), false); err == nil || len(f.res) != 1 || f.ids != 1 {
			t.Errorf("converge = %v, containers %v; want it to fail and keep the container", err, f.res)
		}
	}
}

func TestWhatAFailedRunAgainLeftIsRemovedWithItsServiceAndNeverThatOfAnother(t *testing.T) {
	t.Parallel()
	svc := request("Service", "web", map[string]any{"backend": "docker", "image": "busybox"})
	f := newFake()
	f.add("container", webContainer, scope)
	f.add("container", webContainer+nextSuffix, scope)
	if _, err := (&plugin{docker: f.run}).serviceRemove(t.Context(), svc); err != nil || len(f.res) != 0 {
		t.Errorf("remove = %v, left %v", err, f.res)
	}

	// An adopt takes over what another Store left so.
	f = newFake()
	f.add("container", containerName("web", "store-b")+nextSuffix, "store-b").Mounts = []mount{{"volume", strings.Repeat("ab", 32), "/data"}}
	from := request("Service", "web", svc.Object.Spec)
	from.FromScope = "store-b"
	if _, err := (&plugin{docker: f.run}).ensureService(t.Context(), from, objects(), true); err != nil {
		t.Fatal(err)
	}
	if c := f.get("container", webContainer); c == nil || len(c.Mounts) != 1 {
		t.Errorf("adopt left %v, want web with the volume of the other", f.res)
	}
	if c := f.get("container", webContainer); c == nil || c.labels()[scopeLabel] != scope || len(f.res) != 1 {
		t.Errorf("adopt left %v, want web of this store alone", f.res)
	}

	for mark, want := range map[string]string{"": "NotCreatedByUp1x", "store-b": "ScopeConflict"} {
		f = newFake()
		f.add("container", webContainer+nextSuffix, mark)
		p := &plugin{docker: f.run}
		if _, err := p.ensureService(t.Context(), svc, objects(), false); reasonOf(err) != want {
			t.Errorf("converge beside a container marked %q = %v, want %s", mark, err, want)
		}
		if _, err := p.serviceRemove(t.Context(), svc); reasonOf(err) != want || len(f.res) != 1 {
			t.Errorf("remove beside a container marked %q = %v, left %v; want %s", mark, err, f.res, want)
		}
	}
}

func TestAServiceThatRunsElsewhereIsNeitherConvergedNorAdopted(t *testing.T) {
	t.Parallel()
	for _, was := range []map[string]any{{"backend": backendLaunchd}, {"backend": backendDocker, "scope": "system"}} {
		f := newFake()
		p := &plugin{docker: f.run}
		r := request("Service", "web", map[string]any{"backend": "docker", "image": "busybox"})
		r.Object.Status = was
		for name, action := range map[string]sdk.ActionFunc{"converge": p.serviceApply, "adopt": p.serviceAdopt} {
			if _, err := action(t.Context(), r); reasonOf(err) != "BackendChanged" || len(f.calls) != 0 {
				t.Errorf("%s of a Service that ran as %v = %v, calls %v; want BackendChanged and none", name, was, err, f.calls)
			}
		}
	}
}

func TestABindMountStaysInTheWorkspace(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	if err := os.Mkdir(filepath.Join(ws, "site"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(ws, "out")); err != nil {
		t.Fatal(err)
	}
	for bind, ok := range map[string]bool{"site": true, "../x": false, "/etc": false, "out": false, "missing": false} {
		_, err := bindSource(ws, bind)
		if (err == nil) != ok {
			t.Errorf("bind %s = %v, want ok %v", bind, err, ok)
		}
	}
	if _, err := bindSource("", "site"); err == nil {
		t.Error("bind without the workspace passed")
	}
}

// kernelFake records what the controller writes and asks for.
type kernelFake struct {
	statuses []map[string]any
	runs     []sdk.NewRun
	refuse   error
}

func (k *kernelFake) plugin(f *fakeDocker) *plugin {
	return &plugin{
		docker: f.run,
		setStatus: func(_ context.Context, _ sdk.ObjectRef, st map[string]any) (string, error) {
			k.statuses = append(k.statuses, st)
			return "2", nil
		},
		createRun: func(_ context.Context, n sdk.NewRun) (sdk.CreatedRun, error) {
			k.runs = append(k.runs, n)
			return sdk.CreatedRun{}, k.refuse
		},
	}
}

func service(ready map[string]any) sdk.Object {
	st := map[string]any{"convergedGeneration": 1.0, "outputs": map[string]any{"host": webContainer}}
	if ready != nil {
		st["conditions"] = []any{ready}
	}
	return sdk.Object{APIVersion: apiVersion, Kind: "Service", Metadata: map[string]any{"name": "web", "generation": 1.0}, Spec: map[string]any{}, Status: st}
}

// stopped adds the container name of the store, stopped with exit code
// under the restart policy.
func stopped(f *fakeDocker, name, policy string, code int) {
	c := f.add("container", name, scope)
	c.HostConfig.RestartPolicy.Name = policy
	c.State.ExitCode = code
}

func TestAContainerStoppedOutsideUp1xIsNotReadyAndConvergedAgain(t *testing.T) {
	t.Parallel()
	f := newFake()
	stopped(f, webContainer, "always", 137)
	k := &kernelFake{}
	web := service(nil)
	if err := k.plugin(f).serviceReconcile(t.Context(), web); err != nil {
		t.Fatal(err)
	}
	if len(k.statuses) != 1 || readyOf(k.statuses[0])["reason"] != "ContainerStopped" || readyOf(k.statuses[0])["status"] != "False" {
		t.Fatalf("statuses = %v, want Ready False ContainerStopped", k.statuses)
	}
	if mapOf(k.statuses[0]["outputs"])["host"] != webContainer {
		t.Errorf("status %v lost the outputs that others read", k.statuses[0])
	}
	if _, ok := k.statuses[0]["convergedGeneration"]; ok {
		t.Errorf("status %v holds what only the kernel writes", k.statuses[0])
	}
	if len(k.runs) != 1 || k.runs[0].Action != "apply" || k.runs[0].OnBehalfOf != "service.runtime.up1x.dev/web" {
		t.Fatalf("runs = %v, want an apply on behalf of service.runtime.up1x.dev/web", k.runs)
	}

	// A removed container too; a pending converge is no error.
	k = &kernelFake{refuse: &sdk.Error{Code: sdk.CodeLocked, Reason: "ConvergePending"}}
	if err := k.plugin(newFake()).serviceReconcile(t.Context(), service(nil)); err != nil || len(k.runs) != 1 {
		t.Fatalf("reconcile of a removed container = %v, runs %v", err, k.runs)
	}
}

func TestAContainerThatEndedUnderItsRestartPolicyStaysStopped(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		policy string
		code   int
		run    bool
	}{{"no", 0, false}, {"no", 1, false}, {"on-failure", 0, false}, {"on-failure", 1, true}, {"always", 0, true}} {
		f := newFake()
		stopped(f, webContainer, c.policy, c.code)
		k := &kernelFake{}
		if err := k.plugin(f).serviceReconcile(t.Context(), service(nil)); err != nil {
			t.Fatal(err)
		}
		want := map[bool]string{true: "ContainerStopped", false: "ContainerExited"}[c.run]
		if (len(k.runs) == 1) != c.run || len(k.statuses) != 1 || readyOf(k.statuses[0])["reason"] != want {
			t.Errorf("%s exit %d: runs %v, statuses %v; want Run %v and %s", c.policy, c.code, k.runs, k.statuses, c.run, want)
		}
	}
}

func TestTheControllerLeavesAServiceItShouldNotTouch(t *testing.T) {
	t.Parallel()
	failed := service(map[string]any{"type": "Ready", "status": "False", "reason": "ConvergeFailed"})
	ahead := service(nil)
	ahead.Metadata["generation"] = 2.0
	removing := service(nil)
	removing.Status["deletionRequested"] = "run-1"
	deleted := service(nil)
	deleted.Metadata["deletionTimestamp"] = "2026-12-18T00:00:00Z"
	for name, o := range map[string]sdk.Object{"ConvergeFailed": failed, "new generation": ahead, "deletionRequested": removing, "deletionTimestamp": deleted} {
		f := newFake()
		f.add("container", webContainer, scope).State.Running = true
		k := &kernelFake{}
		if err := k.plugin(f).serviceReconcile(t.Context(), o); err != nil {
			t.Fatal(err)
		}
		if len(k.runs) != 0 || len(k.statuses) != 0 {
			t.Errorf("%s: runs %v, statuses %v; want none", name, k.runs, k.statuses)
		}
	}
}

func TestTheHealthOfAContainerIsItsReadiness(t *testing.T) {
	t.Parallel()
	for health, want := range map[string]string{"starting": "Starting", "unhealthy": "Unhealthy", "healthy": "Running", "": "Running"} {
		f := newFake()
		c := f.add("container", webContainer, scope)
		c.State.Running = true
		if health != "" {
			c.State.Health = &struct {
				Status string `json:"Status"`
			}{health}
		}
		k := &kernelFake{}
		if err := k.plugin(f).serviceReconcile(t.Context(), service(nil)); err != nil {
			t.Fatal(err)
		}
		if len(k.runs) != 0 || len(k.statuses) != 1 || readyOf(k.statuses[0])["reason"] != want {
			t.Errorf("health %q: runs %v, statuses %v; want Ready %s and no Run", health, k.runs, k.statuses, want)
		}
	}
}

func TestAnObservedServiceIsOnlyRead(t *testing.T) {
	t.Parallel()
	// It was managed until the last apply, or has never been.
	was, never, unit := service(nil), service(nil), service(nil)
	never.Status, unit.Status = nil, nil
	was.Spec = map[string]any{"backend": backendDocker}
	never.Spec = was.Spec
	unit.Spec = map[string]any{"backend": backendLaunchd}
	for name, c := range map[string]struct {
		o        sdk.Object
		statuses int
	}{"managed before": {was, 1}, "never managed": {never, 1}, "a unit nobody knows": {unit, 0}} {
		c.o.Metadata["ownership"] = "observed"
		f := newFake()
		stopped(f, "web", "always", 137)
		k := &kernelFake{}
		if err := k.plugin(f).serviceReconcile(t.Context(), c.o); err != nil {
			t.Fatal(err)
		}
		if len(k.runs) != 0 || len(k.statuses) != c.statuses || c.statuses == 1 && readyOf(k.statuses[0])["reason"] != "ContainerStopped" {
			t.Errorf("%s: runs %v, statuses %v; want no Run and %d status", name, k.runs, k.statuses, c.statuses)
		}
	}
}

func TestAnObservedVolumeOrNetworkHasOutputsOnlyWhileItIsThere(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"Volume", "Network"} {
		f := newFake()
		k := &kernelFake{}
		p := k.plugin(f)
		reconcile := p.resourceReconcile(strings.ToLower(kind))
		o := request(kind, "legacy", map[string]any{"name": "compose_legacy"}).Object
		o.Metadata["ownership"] = "observed"
		step := reconciled(t, k, reconcile, &o)
		if st := step(); readyOf(st)["status"] != "False" || readyOf(st)["reason"] != kind+"Missing" || st["outputs"] != nil {
			t.Errorf("status of a missing %s = %v", kind, st)
		}
		f.add(strings.ToLower(kind), "compose_legacy", "")
		if st := step(); readyOf(st)["status"] != "True" || mapOf(st["outputs"])["name"] != "compose_legacy" {
			t.Errorf("status of a %s made outside up1x = %v, want it Ready with its name", kind, st)
		}
		if st := step(); st != nil {
			t.Errorf("the same %s wrote its status again: %v", kind, st)
		}
		f.res = map[string]*resource{}
		if st := step(); readyOf(st)["status"] != "False" || st["outputs"] != nil {
			t.Errorf("status of a %s that went away = %v, want no outputs", kind, st)
		}
		p.docker = func(context.Context, ...string) ([]byte, error) { return nil, &sdk.Error{Reason: "DockerMissing"} }
		if st := step(); readyOf(st)["reason"] != "DockerMissing" {
			t.Errorf("status without Docker = %v, want DockerMissing", st)
		}
		if len(k.runs) != 0 || f.called("volume rm") || f.called("network rm") {
			t.Errorf("runs %v, calls %v; want it only read", k.runs, f.calls)
		}
	}
}

// reconciled returns a function that reconciles o, which takes the status
// that is written, and returns that status, or nil when none is.
func reconciled(t *testing.T, k *kernelFake, reconcile sdk.ReconcileFunc, o *sdk.Object) func() map[string]any {
	return func() map[string]any {
		t.Helper()
		n := len(k.statuses)
		if err := reconcile(t.Context(), *o); err != nil {
			t.Fatal(err)
		}
		if len(k.statuses) == n {
			return nil
		}
		done := o.Status["convergedGeneration"]
		o.Status = maps.Clone(k.statuses[n])
		o.Status["convergedGeneration"] = done
		return o.Status
	}
}

func TestAManagedVolumeOrNetworkThatWentAwayIsNotReadyAndKeepsItsOutputs(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"Volume", "Network"} {
		f := newFake()
		k := &kernelFake{}
		o := request(kind, "data", map[string]any{"name": "shop_data"}).Object
		o.Metadata["generation"] = 1.0
		o.Status = map[string]any{}
		step := reconciled(t, k, k.plugin(f).resourceReconcile(strings.ToLower(kind)), &o)
		if st := step(); st != nil || len(f.calls) != 0 {
			t.Errorf("status of a %s before its converge = %v, calls %v; want none", kind, st, f.calls)
		}
		o.Status["convergedGeneration"] = 1.0
		o.Status["deletionRequested"] = "run-1"
		if st := step(); st != nil {
			t.Errorf("status of a %s being removed = %v, want none", kind, st)
		}
		delete(o.Status, "deletionRequested")

		// One converged before outputs were written gets them.
		f.add(strings.ToLower(kind), "shop_data", scope)
		found := func(when string) {
			t.Helper()
			if st := step(); readyOf(st)["status"] != "True" || mapOf(st["outputs"])["name"] != "shop_data" {
				t.Errorf("status of a %s %s = %v, want it Ready with its name", kind, when, st)
			}
			if st := step(); st != nil {
				t.Errorf("the same %s wrote its status again: %v", kind, st)
			}
		}
		found("that is there")
		f.res = map[string]*resource{}
		if st := step(); readyOf(st)["status"] != "False" || readyOf(st)["reason"] != kind+"Missing" || mapOf(st["outputs"])["name"] != "shop_data" {
			t.Errorf("status of a %s that went away = %v, want it not Ready, with its name", kind, st)
		}
		if st := step(); st != nil {
			t.Errorf("the same missing %s wrote its status again: %v", kind, st)
		}
		f.add(strings.ToLower(kind), "shop_data", scope)
		found("that is back")
		if len(k.runs) != 0 {
			t.Errorf("runs = %v, want none", k.runs)
		}
	}
}

func TestAnObjectThatWaitsForWhatItReadsIsReadyAgainOnlyOnceItIsThere(t *testing.T) {
	t.Parallel()
	for _, c := range [][2]string{{"Volume", "managed"}, {"Network", "observed"}, {"Service", "managed"}, {"Service", "observed"}} {
		kind := c[0]
		f := newFake()
		k := &kernelFake{}
		p := k.plugin(f)
		o, reconcile := service(nil), p.serviceReconcile
		o.Metadata["ownership"], o.Spec["backend"] = c[1], backendDocker
		if kind != "Service" {
			o.Kind, reconcile = kind, p.resourceReconcile(strings.ToLower(kind))
			f.add(strings.ToLower(kind), "web", scope)
		} else {
			f.add("container", map[string]string{"managed": webContainer, "observed": "web"}[c[1]], scope).State.Running = true
		}
		step := reconciled(t, k, reconcile, &o)
		if st := step(); readyOf(st)["status"] != "True" {
			t.Errorf("status of a %v = %v, want it Ready", c, st)
		}
		// The kernel says that it waits, or does not render, and takes that
		// back: neither changes its generation.
		ready := o.Status["conditions"]
		for _, reason := range []string{"RefsNotReady", "RenderFailed"} {
			o.Status["conditions"] = []any{map[string]any{"type": "Ready", "status": "False", "reason": reason}}
			if st := step(); st != nil {
				t.Errorf("status of a %v that is %s = %v, want that of the kernel kept", c, reason, st)
			}
		}
		delete(o.Status, "conditions")
		if st := step(); !reflect.DeepEqual(st["conditions"], ready) {
			t.Errorf("status of a %v that waits no more = %v, want it Ready again", c, st)
		}
		if len(k.runs) != 0 {
			t.Errorf("%v: runs = %v, want none", c, k.runs)
		}
	}
}

func TestTheOutputsOfAServiceFollowItsContainer(t *testing.T) {
	t.Parallel()
	for _, ownership := range []string{"managed", "observed"} {
		f := newFake()
		name := map[string]string{"managed": webContainer, "observed": "web"}[ownership]
		k := &kernelFake{}
		o := service(nil)
		o.Metadata["ownership"], o.Spec["backend"] = ownership, backendDocker
		step := reconciled(t, k, k.plugin(f).serviceReconcile, &o)
		for _, id := range []string{"first", "second"} {
			c := f.add("container", name, scope)
			c.ID, c.State.Running = id, true
			if out := mapOf(step()["outputs"]); out["host"] != name || out["container"] != id {
				t.Errorf("%s: outputs = %v, want host %s and container %s", ownership, out, name, id)
			}
			if st := step(); st != nil {
				t.Errorf("%s: the same container wrote the status again: %v", ownership, st)
			}
		}
		f.res = map[string]*resource{}
		st := step()
		if out := mapOf(st["outputs"]); readyOf(st)["reason"] != "ContainerMissing" || (out["container"] == "second") != (ownership == "managed") || (st["outputs"] == nil) != (ownership == "observed") {
			t.Errorf("%s: status without its container = %v, want its outputs kept only when managed", ownership, st)
		}
		if st := step(); st != nil {
			t.Errorf("%s: the same missing container wrote the status again: %v", ownership, st)
		}
	}
}

func TestAContainerMadeByAnotherToolGivesAManagedServiceNoOutputs(t *testing.T) {
	t.Parallel()
	for _, ownership := range []string{"managed", "observed"} {
		f := newFake()
		name := map[string]string{"managed": webContainer, "observed": "web"}[ownership]
		k := &kernelFake{}
		o := service(nil)
		o.Metadata["ownership"], o.Spec["backend"] = ownership, backendDocker
		o.Status["outputs"] = map[string]any{"host": name, "container": "ours"}
		f.add("container", name, "").State.Running = true
		want := map[string]string{"managed": "ours", "observed": "outside-web"}[ownership]
		if out := mapOf(reconciled(t, k, k.plugin(f).serviceReconcile, &o)()["outputs"]); out["container"] != want {
			t.Errorf("%s: outputs = %v, want the container %s", ownership, out, want)
		}
	}
}
