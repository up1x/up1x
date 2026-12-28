package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/sdk"
)

// fakeManager stands in for launchctl and systemctl: it holds the units
// that run.
type fakeManager struct {
	running map[string]bool
	calls   []string
	// sudo are the programs that ran as root.
	sudo []string
	// slow is how often launchctl print still shows a service after its
	// bootout, and code the exit code of that.
	slow, code int
}

func (f *fakeManager) run(ctx context.Context, argv ...string) ([]byte, error) {
	line := strings.Join(argv, " ")
	name := filepath.Base(argv[len(argv)-1])
	switch verb := strings.Join(slices.DeleteFunc(slices.Clone(argv[:min(3, len(argv))]), func(a string) bool { return a == "--user" })[:2], " "); verb {
	case "launchctl print":
		if f.slow > 0 && f.called("bootout") > 0 {
			if f.slow--; f.slow == 0 {
				delete(f.running, name)
			}
		}
		if !f.running[name] {
			return nil, exec.CommandContext(ctx, "sh", "-c", "exit 113").Run()
		}
		return []byte("gui/501/x = {\n\tstate = running\n\tpid = 7\n\truns = 1\n\tsub = {\n\t\tstate = active\n\t}\n}\n"), nil
	case "systemctl show":
		if !f.running[name] {
			return []byte("LoadState=not-found\nActiveState=inactive\n"), nil
		}
		return []byte("LoadState=loaded\nActiveState=active\nSubState=running\nMainPID=7\nNRestarts=0\n"), nil
	case "systemctl restart":
		f.running[name] = true
	case "launchctl bootstrap":
		if data, _ := os.ReadFile(argv[len(argv)-1]); strings.Contains(string(data), "<key>Disabled</key><true/>") {
			return nil, exec.CommandContext(ctx, "sh", "-c", "exit 5").Run()
		}
		f.running[strings.TrimSuffix(name, ".plist")] = true
	case "systemctl disable":
		if slices.Contains(argv, "--now") {
			delete(f.running, name)
		}
	case "systemctl stop", "launchctl bootout":
		if f.slow == 0 {
			delete(f.running, name)
		}
		if f.code != 0 {
			f.calls = append(f.calls, line)
			return nil, exec.CommandContext(ctx, "sh", "-c", fmt.Sprintf("exit %d", f.code)).Run()
		}
	}
	f.calls = append(f.calls, line)
	return nil, nil
}

func (f *fakeManager) called(part string) int {
	n := 0
	for _, c := range f.calls {
		if strings.Contains(c, part) {
			n++
		}
	}
	return n
}

// unitPlugin returns a plugin with its home in a folder of the test and
// the service manager f. Its root writes nothing.
func unitPlugin(t *testing.T) (*plugin, *fakeManager) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("TMPDIR", filepath.Join(dir, "plugins", "runtime", "tmp"))
	t.Setenv("USER", "me")
	t.Setenv("PATH", "/usr/bin:/bin")
	f := &fakeManager{running: map[string]bool{}}
	return &plugin{
		run: f.run, home: filepath.Join(dir, "home"), unloadTimeout: 10 * time.Second,
		lookSystem: func(name string) (string, error) { return "/bin/" + name, nil },
		sudo: func(ctx context.Context, _ *sdk.Request, c sdk.SudoCommand) (int, error) {
			f.sudo = append(f.sudo, strings.Join(c.Argv, " "))
			if base := filepath.Base(c.Argv[0]); base != "sh" && base != "rm" {
				_, err := f.run(ctx, append([]string{base}, c.Argv[1:]...)...)
				return 0, err
			}
			return 0, nil
		},
		blob: func(_ context.Context, _ *sdk.Request, digest string) ([]byte, error) {
			return []byte("content " + digest), nil
		},
	}, f
}

const store = "0123456789abcdef"

func unitRequest(spec map[string]any) *sdk.Request {
	r := request("Service", "web", spec)
	r.FencingScope = store
	return r
}

func withConfig(digest string) map[string]any {
	return map[string]any{"file": map[string]any{"path": "etc/web.conf", "digest": digest}}
}

func TestAUnitIsRunAgainOnlyWhenWhatItRunsChanged(t *testing.T) {
	for backend, again := range map[string]string{backendSystemd: "systemctl --user restart -- up1x-89abcdef-web.service", backendLaunchd: "launchctl bootstrap gui/"} {
		p, f := unitPlugin(t)
		spec := map[string]any{"backend": backend, "command": []any{"/bin/web", "-c", "{config}"}, "restart": "always", "config": withConfig("a")}
		apply := func(want int) {
			t.Helper()
			res, err := p.unitApply(t.Context(), unitRequest(spec), backend, false)
			if err != nil || res.Outputs["unit"] == nil {
				t.Fatalf("%s: converge = %v %v", backend, res, err)
			}
			if got := f.called(again); got != want {
				t.Fatalf("%s: run %d times, want %d: %v", backend, got, want, f.calls)
			}
		}
		apply(1)
		path := unitFor(backend, false, "89abcdef", "web").path(p.home)
		data, err := os.ReadFile(path)
		conf := filepath.Join(filepath.Dir(os.Getenv("TMPDIR")), "services", "web", "config", "web.conf")
		if err != nil || !strings.Contains(string(data), conf) || mark(scopeMark, data) != store || mark(configMark, data) != conf {
			t.Errorf("%s: file = %v\n%s", backend, err, data)
		}
		apply(1)
		spec["env"] = map[string]any{"A": "1"}
		apply(2)
		spec["config"] = withConfig("b")
		apply(3)
		if c, err := os.ReadFile(conf); string(c) != "content b" {
			t.Errorf("config = %q %v", c, err)
		}
		// One that stopped is run though its file is the same.
		clear(f.running)
		apply(4)
		// A config taken out of the spec goes, and so does all with the
		// Service.
		delete(spec, "config")
		apply(5)
		if _, err := os.Stat(conf); err == nil {
			t.Errorf("%s: the config file is still there", backend)
		}
		if _, err := p.unitRemove(t.Context(), unitRequest(spec), backend, false); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(path); err == nil || len(f.running) != 0 {
			t.Errorf("%s: after remove: file %v, running %v", backend, err, f.running)
		}
		if _, err := p.unitRemove(t.Context(), unitRequest(spec), backend, false); err != nil {
			t.Errorf("%s: remove again = %v", backend, err)
		}
		if len(f.sudo) != 0 {
			t.Errorf("%s: %v ran as root for a service of the user", backend, f.sudo)
		}
	}
}

func TestAUnitOfAnAgentIsMarkedAndThatAloneNeverRunsItAgain(t *testing.T) {
	for backend, want := range map[string]struct{ again, mark, own string }{
		backendSystemd: {"systemctl --user restart -- up1x-89abcdef-web.service", "Environment=\"UP1X_AGENT=1\"\n", "Environment=\"UP1X_AGENT=0\"\n"},
		backendLaunchd: {"launchctl bootstrap gui/", "<key>UP1X_AGENT</key><string>1</string>", "<key>UP1X_AGENT</key><string>0</string>"},
	} {
		p, f := unitPlugin(t)
		spec := map[string]any{"backend": backend, "command": []any{"/bin/web"}, "restart": "always"}
		// apply converges it, for an agent or not, and checks how often it was run by then and
		// whether its file has the mark.
		apply := func(agent bool, times int, marked bool) {
			t.Helper()
			r := unitRequest(spec)
			r.FromAgent = agent
			if _, err := p.unitApply(t.Context(), r, backend, false); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(unitFor(backend, false, "89abcdef", "web").path(p.home))
			if err != nil {
				t.Fatal(err)
			}
			if got := f.called(want.again); got != times || strings.Contains(string(data), want.mark) != marked {
				t.Fatalf("%s, for an agent %t: run %d times, want %d; its file, to have the mark %t:\n%s", backend, agent, got, times, marked, data)
			}
		}
		apply(false, 1, false)
		apply(true, 1, false)
		// What the spec says of the variable gives way.
		spec["env"] = map[string]any{"UP1X_AGENT": "0"}
		apply(true, 2, true)
		if data, _ := os.ReadFile(unitFor(backend, false, "89abcdef", "web").path(p.home)); strings.Contains(string(data), want.own) {
			t.Errorf("%s: the file has the variable of the spec too:\n%s", backend, data)
		}
		apply(false, 2, true)
		// One that stopped is run as who has it run now says.
		clear(f.running)
		apply(false, 3, false)
		clear(f.running)
		apply(true, 4, true)
	}
}

func TestAUnitThatAnotherStoreMarkedIsAConflictUntilAdopted(t *testing.T) {
	for _, backend := range []string{backendSystemd, backendLaunchd} {
		p, f := unitPlugin(t)
		spec := map[string]any{"backend": backend, "command": []any{"/bin/web"}}
		// Another store whose scope ends the same.
		other := unitRequest(spec)
		other.FencingScope = "ffffffff89abcdef"
		if _, err := p.unitApply(t.Context(), other, backend, false); err != nil {
			t.Fatal(err)
		}
		n := len(f.calls)
		r := unitRequest(spec)
		if _, err := p.unitApply(t.Context(), r, backend, false); reasonOf(err) != "ScopeConflict" {
			t.Errorf("%s: converge = %v, want ScopeConflict", backend, err)
		}
		if _, err := p.unitRemove(t.Context(), r, backend, false); reasonOf(err) != "ScopeConflict" {
			t.Errorf("%s: remove = %v, want ScopeConflict", backend, err)
		}
		if len(f.calls) != n {
			t.Errorf("%s: calls %v, want the unit left alone", backend, f.calls[n:])
		}
		if _, err := p.unitAdopt(t.Context(), r, backend, false); err != nil {
			t.Fatal(err)
		}
		path := unitFor(backend, false, "89abcdef", "web").path(p.home)
		if data, _ := os.ReadFile(path); mark(scopeMark, data) != store {
			t.Errorf("%s: after adopt the mark is %q", backend, mark(scopeMark, data))
		}
	}
}

func TestAdoptTakesOverTheUnitOfAnotherStoreUnderItsOwnName(t *testing.T) {
	p, f := unitPlugin(t)
	spec := map[string]any{"backend": backendSystemd, "command": []any{"/bin/web"}}
	for _, scope := range []string{"00000000aaaaaaaa", "00000000bbbbbbbb"} {
		r := unitRequest(spec)
		r.FencingScope = scope
		if _, err := p.unitApply(t.Context(), r, backendSystemd, false); err != nil {
			t.Fatal(err)
		}
	}
	r := unitRequest(spec)
	if _, err := p.unitAdopt(t.Context(), r, backendSystemd, false); reasonOf(err) != "SeveralScopes" {
		t.Errorf("adopt with two stores = %v, want SeveralScopes", err)
	}
	r.FromScope = "00000000aaaaaaaa"
	if _, err := p.unitAdopt(t.Context(), r, backendSystemd, false); err != nil {
		t.Fatal(err)
	}
	if f.running["up1x-aaaaaaaa-web.service"] || !f.running["up1x-bbbbbbbb-web.service"] || !f.running["up1x-89abcdef-web.service"] {
		t.Errorf("running = %v, want that of aaaaaaaa in this store", f.running)
	}
}

func TestAUnitMadeOutsideUp1xIsNeverReplaced(t *testing.T) {
	p, f := unitPlugin(t)
	path := unitFor(backendSystemd, false, "89abcdef", "web").path(p.home)
	if err := writeFile(path, []byte("[Service]\nExecStart=/bin/true\n")); err != nil {
		t.Fatal(err)
	}
	r := unitRequest(map[string]any{"backend": backendSystemd, "command": []any{"/bin/web"}})
	for name, do := range map[string]func(context.Context, *sdk.Request, string, bool) (*sdk.Result, error){"converge": p.unitApply, "remove": p.unitRemove, "adopt": p.unitAdopt} {
		if _, err := do(t.Context(), r, backendSystemd, false); reasonOf(err) != "NotCreatedByUp1x" {
			t.Errorf("%s = %v, want NotCreatedByUp1x", name, err)
		}
	}
	if len(f.calls) != 0 {
		t.Errorf("calls = %v, want none", f.calls)
	}
}

func TestAServiceOfTheMachineChangesOnlyAsRoot(t *testing.T) {
	p, f := unitPlugin(t)
	config := withConfig("a")
	// A file that is there and that no unit of up1x names.
	config["path"] = filepath.Join(p.home, "web.conf")
	if err := writeFile(config["path"].(string), nil); err != nil {
		t.Fatal(err)
	}
	r := unitRequest(map[string]any{"backend": backendSystemd, "scope": "system", "command": []any{"/bin/web"}, "config": config})
	if _, err := p.unitApply(t.Context(), r, backendSystemd, true); reasonOf(err) != "NotCreatedByUp1x" {
		t.Errorf("converge over a config file made outside = %v, want NotCreatedByUp1x", err)
	}
	if err := os.Remove(config["path"].(string)); err != nil {
		t.Fatal(err)
	}
	if _, err := p.unitApply(t.Context(), r, backendSystemd, true); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"/bin/sh -c " + writeAs + " sh /etc/systemd/system/up1x-89abcdef-web.service 0644 0",
		"/bin/sh -c " + writeAs + " sh " + config["path"].(string) + " 0600 0",
		"/bin/systemctl daemon-reload", "/bin/systemctl enable -- up1x-89abcdef-web.service", "/bin/systemctl restart -- up1x-89abcdef-web.service",
	}
	if !slices.Equal(f.sudo, want) {
		t.Errorf("as root: %q\nwant %q", f.sudo, want)
	}
}

func TestTheFilesOfAUnit(t *testing.T) {
	s := unitSpec{
		object: "web", scope: store, argv: []string{"/bin/web", "100%", "$HOME", `a "b"`}, env: []string{"A=<1>"},
		dir: "/home/me", log: "/log", restart: "on-failure",
	}
	unit := string(unitFor(backendSystemd, false, "x", "web").file(s))
	for _, want := range []string{
		`ExecStart="/bin/web" "100%%" "$$HOME" "a \"b\""` + "\n", "X-Up1x-Scope=" + store + "\n", "Restart=on-failure\n", `Environment="A=<1>"` + "\n", "WantedBy=default.target\n",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("unit has no %q:\n%s", want, unit)
		}
	}
	plist := string(unitFor(backendLaunchd, false, "x", "web").file(s))
	for _, want := range []string{
		"<string>$HOME</string>", "<key>A</key><string>&lt;1&gt;</string>", "<key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>", "<key>Label</key><string>dev.up1x.x.web</string>",
	} {
		if !strings.Contains(plist, want) {
			t.Errorf("plist has no %q:\n%s", want, plist)
		}
	}
	s.restart, s.user = "never", "nobody"
	if u := string(unitFor(backendSystemd, true, "x", "web").file(s)); !strings.Contains(u, "Restart=no\n") || !strings.Contains(u, "User=nobody\n") || !strings.Contains(u, "WantedBy=multi-user.target\n") {
		t.Errorf("unit of the machine:\n%s", u)
	}
	if u := string(unitFor(backendLaunchd, true, "x", "web").file(s)); strings.Contains(u, "KeepAlive") || !strings.Contains(u, "<key>UserName</key><string>nobody</string>") {
		t.Errorf("plist of the machine:\n%s", u)
	}
}

func TestAUnitThatStoppedIsRepairedAsItsRestartPolicySays(t *testing.T) {
	for _, c := range []struct {
		backend, out, restart, reason string
		repair                        bool
	}{
		{backendSystemd, "LoadState=loaded\nActiveState=active\nSubState=running\n", "always", "Running", false},
		{backendSystemd, "LoadState=loaded\nActiveState=activating\nSubState=auto-restart\n", "always", "Restarting", false},
		{backendSystemd, "LoadState=loaded\nActiveState=inactive\nSubState=dead\n", "always", "Exited", true},
		{backendSystemd, "LoadState=loaded\nActiveState=inactive\nSubState=dead\n", "on-failure", "Exited", false},
		{backendSystemd, "LoadState=loaded\nActiveState=failed\nSubState=failed\n", "on-failure", "Failed", true},
		{backendSystemd, "LoadState=loaded\nActiveState=failed\nSubState=failed\n", "never", "Failed", false},
		{backendSystemd, "LoadState=not-found\n", "never", "ServiceMissing", true},
		// The program still runs though its file is gone, so a remove stops it.
		{backendSystemd, "LoadState=not-found\nActiveState=active\nSubState=running\n", "never", "Running", false},
		{backendLaunchd, "x = {\n\tstate = running\n\tlast exit code = 1\n}\n", "always", "Running", false},
		{backendLaunchd, "x = {\n\tstate = spawn scheduled\n\tlast exit code = 1\n}\n", "always", "Failed", false},
		{backendLaunchd, "x = {\n\tstate = not running\n\tlast exit code = 0\n}\n", "never", "Exited", false},
		{backendLaunchd, "x = {\n\tstate = spawn scheduled\n\tlast exit code = (never exited)\n}\n", "never", "Starting", false},
	} {
		k := &kernelFake{}
		p := k.plugin(newFake())
		p.run = func(context.Context, ...string) ([]byte, error) { return []byte(c.out), nil }
		o := service(nil)
		o.Spec["restart"] = c.restart
		o.Status["backend"], o.Status["unit"] = c.backend, "web.service"
		if err := p.serviceReconcile(t.Context(), o); err != nil {
			t.Fatal(err)
		}
		if len(k.statuses) != 1 || readyOf(k.statuses[0])["reason"] != c.reason || (len(k.runs) == 1) != c.repair {
			t.Errorf("%s %q restart %s: statuses %v, runs %v; want %s, repair %v", c.backend, c.out, c.restart, k.statuses, k.runs, c.reason, c.repair)
		}
		// Nothing more is written while nothing changes.
		o.Status = k.statuses[0]
		o.Status["convergedGeneration"] = 1.0
		if err := p.serviceReconcile(t.Context(), o); err != nil || len(k.statuses) != 1 {
			t.Errorf("reconcile again = %v, statuses %v", err, k.statuses)
		}
	}
}

func TestAServiceManagerThatDoesNotAnswerChangesNothing(t *testing.T) {
	k := &kernelFake{}
	p := k.plugin(newFake())
	p.run = func(context.Context, ...string) ([]byte, error) { return nil, errors.New("no bus") }
	o := service(nil)
	o.Status["backend"], o.Status["unit"] = backendSystemd, "web.service"
	if err := p.serviceReconcile(t.Context(), o); err == nil || len(k.statuses)+len(k.runs) != 0 {
		t.Errorf("reconcile = %v, statuses %v, runs %v; want an error alone", err, k.statuses, k.runs)
	}
}

func TestAServiceNeverMovesToAnotherBackendWhileItExists(t *testing.T) {
	p, f := unitPlugin(t)
	r := unitRequest(map[string]any{"backend": backendProcess, "command": []any{"true"}})
	r.Object.Status = map[string]any{"backend": backendSystemd, "scope": "user"}
	if _, err := p.serviceApply(t.Context(), r); reasonOf(err) != "BackendChanged" {
		t.Errorf("converge = %v, want BackendChanged", err)
	}
	// The remove looks where the program runs, not where the spec says.
	f.running["up1x-89abcdef-web.service"] = true
	if _, err := p.serviceRemove(t.Context(), r); err != nil || len(f.running) != 0 {
		t.Errorf("remove = %v, running %v", err, f.running)
	}
}

func TestEachBackendTakesItsOwnFields(t *testing.T) {
	t.Parallel()
	cmd := []any{"/bin/web"}
	for _, c := range []struct {
		spec map[string]any
		bad  string
	}{
		{map[string]any{"backend": "docker", "image": "x"}, ""},
		{map[string]any{"backend": "docker"}, "/spec/image"},
		{map[string]any{"backend": "docker", "image": "x", "scope": "system"}, "/spec/scope"},
		{map[string]any{"backend": "docker", "image": "x", "config": map[string]any{}}, "/spec/config"},
		{map[string]any{"backend": "process", "command": []any{"./web"}}, ""},
		{map[string]any{"backend": "process", "command": cmd, "scope": "system"}, "/spec/scope"},
		{map[string]any{"backend": "process", "command": cmd, "ports": []any{"80"}}, "/spec/ports"},
		{map[string]any{"backend": "process", "command": cmd, "user": "x"}, "/spec/user"},
		{map[string]any{"backend": "launchd"}, "/spec/command"},
		{map[string]any{"backend": "systemd", "command": []any{"web"}}, ""},
		{map[string]any{"backend": "systemd", "command": []any{"./web"}}, "/spec/command"},
		{map[string]any{"backend": "systemd", "command": []any{"web"}, "scope": "system"}, "/spec/command"},
		{map[string]any{"backend": "systemd", "command": cmd, "scope": "system", "user": "x"}, ""},
		{map[string]any{"backend": "systemd", "command": cmd, "scope": "system", "user": "x:y"}, "/spec/user"},
		{map[string]any{"backend": "systemd", "command": cmd, "scope": "system", "config": map[string]any{}}, "/spec/config"},
		{map[string]any{"backend": "systemd", "command": cmd, "config": map[string]any{"path": "/etc/x"}}, "/spec/config/path"},
		{map[string]any{"backend": "systemd", "command": cmd, "scope": "system", "config": map[string]any{"path": "/etc/../x"}}, "/spec/config/path"},
	} {
		got := validate(&sdk.Object{Spec: c.spec})
		if c.bad == "" && len(got) != 0 || c.bad != "" && (len(got) != 1 || got[0].Field != c.bad) {
			t.Errorf("validate %v = %v, want %q", c.spec, got, c.bad)
		}
	}
}

func TestWhatLaunchctlPrintSays(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]observed{
		"running":   {ready: true, reason: "Running", detail: "running"},
		"succeeded": {reason: "Exited", detail: "not running"},
		"exited":    {reason: "Failed", detail: "not running"},
		"killed":    {reason: "Failed", detail: "not running"},
	} {
		out, err := os.ReadFile(filepath.Join("testdata", "launchctl-"+name+".txt"))
		if err != nil {
			t.Fatal(err)
		}
		got := launchdState(string(out))
		if got.ready != (got.pid != 0) {
			t.Errorf("%s: pid %d", name, got.pid)
		}
		got.pid = 0
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %+v, want %+v", name, got, want)
		}
	}
}

func TestAServiceThatLaunchdTakesLongToLetGoOfIsWaitedFor(t *testing.T) {
	u := unitFor(backendLaunchd, false, "89abcdef", "web")
	for _, code := range []int{0, launchdInProgress} {
		p, f := unitPlugin(t)
		f.running[u.name], f.slow, f.code = true, 2, code
		if err := p.halt(t.Context(), nil, u); err != nil || f.running[u.name] {
			t.Errorf("bootout with %d: halt = %v, running %v", code, err, f.running)
		}
	}
	p, f := unitPlugin(t)
	f.running[u.name], f.slow, p.unloadTimeout = true, 1000, 200*time.Millisecond
	if err := p.halt(t.Context(), nil, u); reasonOf(err) != "UnloadTimeout" {
		t.Errorf("halt of one that launchd keeps = %v, want UnloadTimeout", err)
	}
	// One that is gone by then is fine; another failure is not.
	p, f = unitPlugin(t)
	f.running[u.name], f.code = true, 3
	if err := p.halt(t.Context(), nil, u); err != nil {
		t.Errorf("halt of one that is gone = %v", err)
	}
	p, f = unitPlugin(t)
	f.running[u.name], f.slow, f.code = true, 1000, 5
	if err := p.halt(t.Context(), nil, u); exitCode(err) != 5 {
		t.Errorf("halt that fails = %v, want its exit code", err)
	}
}

// rootFiles makes the programs that p runs as root write and remove files
// for real, as the user.
func rootFiles(p *plugin) {
	fake := p.sudo
	p.sudo = func(ctx context.Context, r *sdk.Request, c sdk.SudoCommand) (int, error) {
		code, err := fake(ctx, r, c)
		if base := filepath.Base(c.Argv[0]); base == "sh" || base == "rm" {
			argv := slices.Clone(c.Argv)
			if base == "sh" {
				argv[2] = strings.ReplaceAll(argv[2], `chown "$3" "$t";`, "")
			}
			cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
			cmd.Stdin = strings.NewReader(c.Stdin)
			if out, err := cmd.CombinedOutput(); err != nil {
				return 1, fmt.Errorf("%w: %s", err, out)
			}
		}
		return code, err
	}
}

func TestTheConfigOfAServiceOfTheMachineIsReadOnlyByItsUser(t *testing.T) {
	p, f := unitPlugin(t)
	rootFiles(p)
	dir := t.TempDir()
	u := unit{backendSystemd, true, "x.service"}
	for user, mode := range map[string]os.FileMode{"": 0o600, "web": 0o400} {
		path := filepath.Join(dir, "etc"+user, "web.conf")
		if err := p.writeConfig(t.Context(), nil, u, unitSpec{config: path, user: user}, []byte("secret")); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != mode {
			t.Errorf("user %q: %v %v, want mode %o", user, info, err, mode)
		}
		if left, _ := os.ReadDir(filepath.Dir(path)); len(left) != 1 {
			t.Errorf("user %q: the folder holds %v", user, left)
		}
	}
	if last := f.sudo[len(f.sudo)-1] + f.sudo[0]; !strings.Contains(last, "0400 web") || !strings.Contains(last, "0600 0") {
		t.Errorf("as root: %q, want the owners web and root", f.sudo)
	}
}

func TestAConfigPathThatCannotBeReadIsNeverWrittenOver(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads every folder")
	}
	p, f := unitPlugin(t)
	dir := filepath.Join(t.TempDir(), "closed")
	if err := os.Mkdir(dir, 0); err != nil {
		t.Fatal(err)
	}
	config := withConfig("a")
	config["path"] = filepath.Join(dir, "web.conf")
	r := unitRequest(map[string]any{"backend": backendSystemd, "scope": "system", "command": []any{"/bin/web"}, "config": config})
	if _, err := p.unitApply(t.Context(), r, backendSystemd, true); reasonOf(err) != "ConfigPathUnknown" || len(f.sudo) != 0 {
		t.Errorf("converge = %v, as root %q; want ConfigPathUnknown and nothing run", err, f.sudo)
	}
}

func TestAnApplyThatFailedOnTheWayIsFinishedByTheNext(t *testing.T) {
	p, f := unitPlugin(t)
	spec := map[string]any{"backend": backendSystemd, "command": []any{"/bin/web"}, "config": withConfig("a")}
	if _, err := p.unitApply(t.Context(), unitRequest(spec), backendSystemd, false); err != nil {
		t.Fatal(err)
	}
	conf := filepath.Join(filepath.Dir(os.Getenv("TMPDIR")), "services", "web", "config", "web.conf")
	// The service manager fails once everything is written.
	run := p.run
	p.run = func(ctx context.Context, argv ...string) ([]byte, error) {
		if slices.Contains(argv, "daemon-reload") {
			return nil, errors.New("no bus")
		}
		return run(ctx, argv...)
	}
	spec["config"] = withConfig("b")
	if _, err := p.unitApply(t.Context(), unitRequest(spec), backendSystemd, false); err == nil || len(f.running) != 0 {
		t.Fatalf("converge = %v, running %v; want it failed and stopped", err, f.running)
	}
	p.run = run
	// What the disk holds of the config counts for nothing.
	if err := writeFile(conf, []byte("cut")); err != nil {
		t.Fatal(err)
	}
	if _, err := p.unitApply(t.Context(), unitRequest(spec), backendSystemd, false); err != nil || len(f.running) != 1 {
		t.Fatalf("converge again = %v, running %v", err, f.running)
	}
	if data, _ := os.ReadFile(conf); string(data) != "content b" {
		t.Errorf("config = %q, want that of the spec", data)
	}
}

func TestAWriteThatFailsKeepsTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "web.conf")
	if err := writeFile(path, []byte("good")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path+".new", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(path, []byte("bad")); err == nil {
		t.Error("the write passed")
	}
	if data, _ := os.ReadFile(path); string(data) != "good" {
		t.Errorf("file = %q, want good", data)
	}
}

// machine puts the units of the machine of p, which are in /etc, in a
// folder of the test.
func machine(t *testing.T) (p *plugin, f *fakeManager, etc string) {
	t.Helper()
	p, f = unitPlugin(t)
	rootFiles(p)
	etc = t.TempDir()
	p.root = t.TempDir()
	return p, f, etc
}

func TestTheConfigOfAServiceOfTheMachineGoesWithItAndWithItsAdopt(t *testing.T) {
	p, f, etc := machine(t)
	config := withConfig("a")
	conf := filepath.Join(etc, "web.conf")
	config["path"] = conf
	spec := map[string]any{"backend": backendSystemd, "scope": "system", "command": []any{"/bin/web"}, "config": config}
	other := unitRequest(spec)
	other.FencingScope = "00000000aaaaaaaa"
	if _, err := p.unitApply(t.Context(), other, backendSystemd, true); err != nil {
		t.Fatal(err)
	}

	// An adopt that cannot make its own unit leaves the other alone.
	taken := filepath.Join(etc, "mine.conf")
	if err := writeFile(taken, nil); err != nil {
		t.Fatal(err)
	}
	config["path"] = taken
	if _, err := p.unitAdopt(t.Context(), unitRequest(spec), backendSystemd, true); reasonOf(err) != "NotCreatedByUp1x" || !f.running["up1x-aaaaaaaa-web.service"] {
		t.Errorf("adopt over a file made outside = %v, running %v", err, f.running)
	}

	// The same path is no conflict: the file goes with the other unit.
	config["path"] = conf
	f.sudo = nil
	if _, err := p.unitAdopt(t.Context(), unitRequest(spec), backendSystemd, true); err != nil {
		t.Fatal(err)
	}
	rm, write := slices.Index(f.sudo, "/bin/rm -f -- "+conf), slices.IndexFunc(f.sudo, func(c string) bool { return strings.HasSuffix(c, " sh "+conf+" 0600 0") })
	if rm < 0 || write < rm || f.running["up1x-aaaaaaaa-web.service"] || !f.running["up1x-89abcdef-web.service"] {
		t.Errorf("adopt as root: %q, running %v; want the config removed, then written", f.sudo, f.running)
	}

	// Another path, after an apply that failed between the unit and the
	// config, moves the file.
	moved := filepath.Join(etc, "moved.conf")
	config["path"] = moved
	sudo := p.sudo
	p.sudo = func(ctx context.Context, r *sdk.Request, c sdk.SudoCommand) (int, error) {
		if slices.Contains(c.Argv, moved) {
			return 1, nil
		}
		return sudo(ctx, r, c)
	}
	if _, err := p.unitApply(t.Context(), unitRequest(spec), backendSystemd, true); exitCode(err) != 1 {
		t.Fatalf("converge = %v, want it to fail at the config", err)
	}
	p.sudo = sudo
	if _, err := p.unitApply(t.Context(), unitRequest(spec), backendSystemd, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(conf); err == nil {
		t.Error("the config is still at its old path")
	}

	f.sudo = nil
	if _, err := p.unitRemove(t.Context(), unitRequest(spec), backendSystemd, true); err != nil {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(etc); !slices.Contains(f.sudo, "/bin/rm -f -- "+moved) || len(left) != 1 || left[0].Name() != "mine.conf" {
		t.Errorf("remove as root: %q, left %v", f.sudo, left)
	}
}

func TestAnInvalidServiceFailsItsRunAndNotThePlugin(t *testing.T) {
	p, f := unitPlugin(t)
	for _, spec := range []map[string]any{
		{"backend": backendProcess},
		{"backend": backendSystemd},
		{"backend": backendDocker},
		{"backend": backendLaunchd, "scope": "system", "command": []any{"web"}},
	} {
		for name, do := range map[string]sdk.ActionFunc{"apply": p.serviceApply, "adopt": p.serviceAdopt} {
			_, err := do(t.Context(), unitRequest(spec))
			if e, ok := errors.AsType[*sdk.Error](err); !ok || e.Code != sdk.CodeInvalidInput || e.Reason != "InvalidSpec" {
				t.Errorf("%s of %v = %v, want InvalidSpec", name, spec, err)
			}
		}
	}
	if len(f.calls)+len(f.sudo) != 0 {
		t.Errorf("calls %v, as root %v; want none", f.calls, f.sudo)
	}
}
