package daemon_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/workspace"
)

// manager stands in for launchctl, systemctl and loginctl: starting the
// service runs a kernel service of version in the test process, stopping
// it stops that kernel. A call that contains fail fails.
type manager struct {
	w       *ws
	linger  string
	version string
	fail    string

	mu     sync.Mutex
	calls  []string
	loaded bool
	starts int
	k      *proc
}

// proc is a kernel the manager runs.
type proc struct {
	cancel context.CancelFunc
	exited chan struct{}
	err    error
}

func newManager(w *ws) *manager {
	m := &manager{w: w, linger: "yes", version: "1.0.0"}
	// The kernels of these tests run in the test process, which never
	// exits.
	w.t.Cleanup(daemon.SetAlive(func(int) bool { return false }))
	w.t.Cleanup(m.stop)
	return m
}

func (m *manager) run(_ context.Context, name string, args ...string) ([]byte, error) {
	call := name + " " + strings.Join(args, " ")
	m.mu.Lock()
	m.calls = append(m.calls, call)
	loaded := m.loaded
	m.mu.Unlock()
	if m.fail != "" && strings.Contains(call, m.fail) {
		return nil, errors.New("the manager failed")
	}
	verb := ""
	if len(args) > 0 {
		verb = args[0]
		if name == "systemctl" && len(args) > 1 {
			verb = args[1]
		}
	}
	switch {
	case name == "loginctl":
		return []byte(m.linger + "\n"), nil
	case name == "launchctl" && (verb == "print" || verb == "kickstart" || verb == "bootout") && !loaded:
		return nil, errors.New("not loaded")
	case verb == "bootout", verb == "disable":
		m.setLoaded(false)
		m.stop()
	case verb == "bootstrap":
		m.setLoaded(true)
		m.start()
	case verb == "restart":
		m.stop()
		m.start()
	case verb == "kickstart", verb == "start":
		m.start()
	default:
	}
	return nil, nil
}

func (m *manager) setLoaded(v bool) {
	m.mu.Lock()
	m.loaded = v
	m.mu.Unlock()
}

// took returns the calls made since the last time, and forgets them.
func (m *manager) took() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	calls := m.calls
	m.calls = nil
	return calls
}

// start starts a kernel service, unless one runs.
func (m *manager) start() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.k != nil {
		select {
		case <-m.k.exited:
		default:
			return
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	k := &proc{cancel: cancel, exited: make(chan struct{})}
	m.k = k
	m.starts++
	opts := daemon.Options{
		Dir: m.w.dir, Entry: "up1x.yaml", Version: m.version, Program: kerneltest.Self(),
		Tick: 10 * time.Millisecond, Service: true,
	}
	go func() {
		defer close(k.exited)
		k.err = daemon.Run(ctx, opts)
	}()
}

func (m *manager) stop() {
	m.mu.Lock()
	k := m.k
	m.k = nil
	m.mu.Unlock()
	if k == nil {
		return
	}
	k.cancel()
	<-k.exited
	// A kernel service that found the store held fails, as it should.
	if k.err != nil && !errors.Is(k.err, daemon.ErrRunning) {
		m.w.t.Errorf("kernel service: %v", k.err)
	}
}

func (m *manager) started() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.starts
}

// install runs up1x kernel install-service for the workspace of w as goos
// does, with the up1x program at program.
func (m *manager) install(goos, program string, uninstall bool) (stdout, stderr string, err error) {
	var out, errOut bytes.Buffer
	i := daemon.InstallService{
		Entry: workspace.Entry{Dir: m.w.dir, Name: "up1x.yaml"}, Version: "1.0.0", Program: program,
		Uninstall: uninstall, Stdout: &out, Stderr: &errOut,
		Service: daemon.ServiceOptions{GOOS: goos, Run: m.run},
	}
	err = i.Do(m.w.t.Context())
	return out.String(), errOut.String(), err
}

func TestInstallingTheKernelServiceTwiceChangesNothing(t *testing.T) {
	// The program path holds what a plist or a unit file must escape.
	const program = `/opt/a&b "$c" 100%/up1x`
	for goos, want := range map[string][]string{
		"darwin": {"<string>/opt/a&amp;b &#34;$c&#34; 100%/up1x</string>", "<string>--service</string>", "<key>SuccessfulExit</key><false/>"},
		"linux":  {`ExecStart="/opt/a&b \"$$c\" 100%%/up1x" "kernel" "--service"`, "Restart=on-failure", "WantedBy=default.target"},
	} {
		t.Run(goos, func(t *testing.T) {
			w := newWS(t)
			m := newManager(w)
			out, _, err := m.install(goos, program, false)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out, "installed") {
				t.Errorf("stdout = %q, want the service installed", out)
			}
			svc := daemon.NewService(w.loc.ID, daemon.ServiceOptions{GOOS: goos})
			first, err := os.ReadFile(svc.Path)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(first), "WorkingDirectory") {
				t.Errorf("the service starts in a folder that may be gone:\n%s", first)
			}
			for _, s := range append(want, w.loc.Workspace) {
				if !strings.Contains(string(first), s) {
					t.Errorf("service file lacks %q:\n%s", s, first)
				}
			}
			m.took()
			if _, _, err := m.install(goos, program, false); err != nil {
				t.Fatal(err)
			}
			again, err := os.ReadFile(svc.Path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(first, again) {
				t.Errorf("the second install changed the file:\n%s\nto\n%s", first, again)
			}
			calls := m.took()
			for _, c := range calls {
				if !strings.Contains(c, "kickstart") && !strings.Contains(c, "--user start") && !strings.Contains(c, "--user reset-failed") && c != "loginctl show-user "+uid()+" --property=Linger --value" {
					t.Errorf("the second install ran %q, want it only to start the service", c)
				}
			}
			if held, _ := daemon.Held(w.loc.Dir); !held {
				t.Error("no kernel runs after the install")
			}
		})
	}
}

func uid() string { return strconv.Itoa(os.Getuid()) }

func TestTheKernelServiceIsNotInstalledOnTheStoreOfAServer(t *testing.T) {
	for name, runs := range map[string]bool{"that runs": true, "that stopped": false} {
		t.Run(name, func(t *testing.T) {
			w := newWS(t)
			if runs {
				w.serve()
			} else {
				w.withStore(func(s *store.Store) {
					if err := s.MarkServer(t.Context()); err != nil {
						t.Fatal(err)
					}
				})
			}
			m := newManager(w)
			if _, _, err := m.install("linux", "/usr/bin/up1x", false); !errors.Is(err, daemon.ErrServerStore) {
				t.Errorf("install = %v, want ErrServerStore", err)
			}
			if calls := m.took(); len(calls) != 0 {
				t.Errorf("the service manager was called: %v", calls)
			}
			svc := daemon.NewService(w.loc.ID, daemon.ServiceOptions{GOOS: "linux"})
			for _, p := range []string{svc.Path, filepath.Join(w.loc.Dir, daemon.ServiceEnvFile)} {
				if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("%s = %v, want it not written", p, err)
				}
			}
			if _, _, err := m.install("linux", "/usr/bin/up1x", true); err != nil {
				t.Errorf("uninstall of nothing = %v", err)
			}
		})
	}
}

func TestUninstallingTheKernelServiceRemovesItsFileAndStopsTheKernel(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		t.Run(goos, func(t *testing.T) {
			w := newWS(t)
			m := newManager(w)
			if _, _, err := m.install(goos, "/usr/bin/up1x", false); err != nil {
				t.Fatal(err)
			}
			out, _, err := m.install(goos, "/usr/bin/up1x", true)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out, "removed") {
				t.Errorf("stdout = %q, want the service removed", out)
			}
			svc := daemon.NewService(w.loc.ID, daemon.ServiceOptions{GOOS: goos})
			if _, err := os.Stat(svc.Path); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the service file is left: %v", err)
			}
			if held, _ := daemon.Held(w.loc.Dir); held {
				t.Error("the kernel still runs")
			}
			if out, _, err := m.install(goos, "/usr/bin/up1x", true); err != nil || !strings.Contains(out, "no kernel service") {
				t.Errorf("a second uninstall = %q, %v; want it to say there is none", out, err)
			}
		})
	}
}

func TestLingerOffIsWarned(t *testing.T) {
	for linger, warned := range map[string]bool{"no": true, "yes": false} {
		t.Run("linger "+linger, func(t *testing.T) {
			w := newWS(t)
			m := newManager(w)
			m.linger = linger
			_, stderr, err := m.install("linux", "/usr/bin/up1x", false)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(stderr, "loginctl enable-linger"); got != warned {
				t.Errorf("stderr = %q, want a warning of linger: %v", stderr, warned)
			}
		})
	}
}

func TestAClientAsksTheServiceManagerToStartAnInstalledKernelService(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("no user service manager")
	}
	w := newWS(t)
	m := newManager(w)
	if _, _, err := m.install(runtime.GOOS, "/usr/bin/up1x", false); err != nil {
		t.Fatal(err)
	}
	m.stop()
	m.took()
	// The program does not exist, so only the manager can start a kernel.
	c, err := daemon.Connect(t.Context(), w.loc, daemon.ConnectOptions{Version: "1.0.0", Program: "/nonexistent", Service: m.run})
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	if calls := m.took(); !slices.ContainsFunc(calls, func(c string) bool {
		return strings.Contains(c, "kickstart") || strings.Contains(c, "--user start")
	}) {
		t.Errorf("calls = %q, want the service started", calls)
	}
}

func TestAKernelServiceNeverStopsForIdle(t *testing.T) {
	w := newWS(t)
	k := w.start(daemon.Options{Idle: 200 * time.Millisecond, Service: true})
	time.Sleep(time.Second)
	select {
	case err := <-k.done:
		t.Fatalf("the kernel service stopped after idle: %v", err)
	default:
	}
}

func TestAKernelServiceRefusesWhatItCannotHold(t *testing.T) {
	w := newWS(t)
	m := newManager(w)
	if _, _, err := m.install("linux", "/usr/bin/up\n1x", false); err == nil {
		t.Error("a program path with a line end was installed")
	}
	if _, _, err := m.install("windows", "/usr/bin/up1x", false); !errors.Is(err, daemon.ErrNoService) {
		t.Errorf("install on windows = %v, want ErrNoService", err)
	}
}

func TestClientsWaitForAKernelServiceThatIsStarting(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("no user service manager")
	}
	w := newWS(t)
	m := newManager(w)
	if _, _, err := m.install(runtime.GOOS, "/usr/bin/up1x", false); err != nil {
		t.Fatal(err)
	}
	m.stop()
	// A kernel service that is starting, as at login, holds the store
	// before it answers.
	release, err := daemon.Lock(w.loc.Dir)
	if err != nil {
		t.Fatal(err)
	}
	m.took()
	errs := make(chan error, 2)
	for range 2 {
		go func() {
			c, err := daemon.Connect(t.Context(), w.loc, daemon.ConnectOptions{Version: "1.0.0", Program: "/nonexistent", Service: m.run})
			if err == nil {
				_ = c.Close()
			}
			errs <- err
		}()
	}
	time.Sleep(300 * time.Millisecond)
	if calls := m.took(); len(calls) > 0 {
		t.Errorf("calls while the store was held = %q, want none", calls)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Errorf("connect: %v", err)
		}
	}
}

func TestAClientReplacesAKernelServiceOfAnotherVersionOnce(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("no user service manager")
	}
	w := newWS(t)
	m := newManager(w)
	m.version = "0.9.0"
	if _, _, err := m.install(runtime.GOOS, "/usr/bin/up1x", false); err != nil {
		t.Fatal(err)
	}
	connect := func(version string) (*daemon.Client, error) {
		return daemon.Connect(t.Context(), w.loc, daemon.ConnectOptions{Version: version, Program: "/nonexistent", Service: m.run})
	}
	// The service now runs the new version, as after an upgrade.
	m.version = "1.0.0"
	c, err := connect("1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if c.Status.Version != "1.0.0" || !c.Status.Service {
		t.Errorf("status = %+v, want the kernel service 1.0.0", c.Status)
	}
	_ = c.Close()
	// A client of a version the service does not run is told to install
	// it again, having replaced the kernel once.
	before := m.started()
	if _, err := connect("2.0.0"); err == nil || !strings.Contains(err.Error(), "install-service again") {
		t.Errorf("connect of another version = %v, want to install the service again", err)
	}
	if n := m.started() - before; n != 1 {
		t.Errorf("kernels started = %d, want 1", n)
	}
}

func TestInstallingReplacesAChangedServiceAndAKernelAClientStarted(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		t.Run(goos, func(t *testing.T) {
			w := newWS(t)
			m := newManager(w)
			if _, _, err := m.install(goos, "/usr/bin/up1x", false); err != nil {
				t.Fatal(err)
			}
			if _, _, err := m.install(goos, "/opt/up1x/bin/up1x", false); err != nil {
				t.Fatal(err)
			}
			svc := daemon.NewService(w.loc.ID, daemon.ServiceOptions{GOOS: goos})
			if data, _ := os.ReadFile(svc.Path); !strings.Contains(string(data), "/opt/up1x/bin/up1x") {
				t.Errorf("service file = %s, want the new program", data)
			}
			if n := m.started(); n != 2 {
				t.Errorf("kernels started = %d, want the old one stopped and a new one started", n)
			}
			// A kernel a client started, while the service did not run.
			m.stop()
			w.start(daemon.Options{})
			if _, _, err := m.install(goos, "/opt/up1x/bin/up1x", false); err != nil {
				t.Fatal(err)
			}
			c, err := daemon.Dial(t.Context(), w.loc)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = c.Close() }()
			if !c.Status.Service {
				t.Error("the kernel a client started still runs, want the kernel service")
			}
		})
	}
}

func TestAServiceTheManagerCannotLoadLeavesNoFile(t *testing.T) {
	for goos, fail := range map[string]string{"darwin": "bootstrap", "linux": "--user restart"} {
		t.Run(goos, func(t *testing.T) {
			w := newWS(t)
			m := newManager(w)
			m.fail = fail
			if _, _, err := m.install(goos, "/usr/bin/up1x", false); err == nil {
				t.Fatal("the install succeeded though the manager failed")
			}
			svc := daemon.NewService(w.loc.ID, daemon.ServiceOptions{GOOS: goos})
			if svc.Installed() {
				t.Error("the service file is left")
			}
		})
	}
}

func TestUninstallRemovesTheFileEvenWhenTheManagerFails(t *testing.T) {
	w := newWS(t)
	m := newManager(w)
	if _, _, err := m.install("linux", "/usr/bin/up1x", false); err != nil {
		t.Fatal(err)
	}
	m.fail = "disable"
	if _, _, err := m.install("linux", "/usr/bin/up1x", true); err == nil {
		t.Error("the uninstall succeeded though the manager failed")
	}
	if daemon.NewService(w.loc.ID, daemon.ServiceOptions{GOOS: "linux"}).Installed() {
		t.Error("the service file is left")
	}
}

func TestTheServiceFileHoldsNoValueOfEnvAllow(t *testing.T) {
	w := newWS(t)
	cfg := os.Getenv("UP1X_HOME")
	if err := os.MkdirAll(cfg, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg, "config.yaml"), []byte("env:\n  allow: [UP1X_TEST_TOKEN]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("UP1X_TEST_TOKEN", "s3cret-token-value")
	m := newManager(w)
	out, _, err := m.install("linux", "/usr/bin/up1x", false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "UP1X_TEST_TOKEN") || strings.Contains(out, "s3cret") {
		t.Errorf("stdout = %q, want the name kept and never the value", out)
	}
	unit, err := os.ReadFile(daemon.NewService(w.loc.ID, daemon.ServiceOptions{GOOS: "linux"}).Path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(unit), "s3cret") || strings.Contains(string(unit), "UP1X_TEST_TOKEN") {
		t.Errorf("the unit holds the variable of env.allow:\n%s", unit)
	}
	kept := filepath.Join(w.loc.Dir, daemon.ServiceEnvFile)
	info, err := os.Stat(kept)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("%s has mode %v, want 0600", kept, info.Mode().Perm())
	}
	if _, _, err := m.install("linux", "/usr/bin/up1x", true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(kept); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s is left after the uninstall: %v", kept, err)
	}
}

func TestAKernelServiceFailsOnAHeldStore(t *testing.T) {
	w := newWS(t)
	w.start(daemon.Options{})
	var out bytes.Buffer
	o := daemon.CommandOptions{Workspace: workspace.Query{Dir: w.dir}, Version: "1.0.0", Stdout: &out, Stderr: &out}
	if err := daemon.Command(t.Context(), o, true); err == nil {
		t.Error("the kernel service ended without an error, want one")
	}
	if err := daemon.Command(t.Context(), o, false); err != nil {
		t.Errorf("the kernel, which another one is running for: %v", err)
	}
}

func TestAKernelServiceWaitsOutAClientHoldingTheLockForAMoment(t *testing.T) {
	w := newWS(t)
	release, err := daemon.Lock(w.loc.Dir)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(200*time.Millisecond, func() { _ = release() })
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- daemon.Run(ctx, daemon.Options{Dir: w.dir, Entry: "up1x.yaml", Version: "1.0.0", Program: kerneltest.Self(), Tick: 10 * time.Millisecond, Service: true})
	}()
	select {
	case err := <-done:
		t.Fatalf("the kernel service gave up on the lock a client held for a moment: %v", err)
	case <-time.After(time.Second):
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("kernel service: %v", err)
	}
}

func TestAKernelServiceWithoutItsWorkspaceEndsWithoutAnError(t *testing.T) {
	w := newWS(t)
	k := w.start(daemon.Options{Service: true})
	away := w.dir + ".away"
	if err := os.Rename(w.dir, away); err != nil {
		t.Fatal(err)
	}
	if err := k.stopped(t); err != nil {
		t.Errorf("the kernel service whose folder went ended with %v, want no error", err)
	}
	command := func(service bool) (string, error) {
		var log bytes.Buffer
		err := daemon.Command(t.Context(), daemon.CommandOptions{
			Workspace: workspace.Query{Dir: w.dir, File: "up1x.yaml"}, Version: "1.0.0", Stdout: &log, Stderr: &log,
		}, service)
		return log.String(), err
	}
	for name, make := range map[string]func() error{
		"no folder":       func() error { return nil },
		"an empty folder": func() error { return os.Mkdir(w.dir, 0o700) }, // as that of a disk that is not mounted
	} {
		if err := make(); err != nil {
			t.Fatal(err)
		}
		if log, err := command(true); err != nil || strings.Count(log, "\n") != 1 || !strings.Contains(log, "is not there") {
			t.Errorf("%s: the kernel service ended with %v and logged %q, want no error and one line", name, err, log)
		}
		if _, err := command(false); err == nil {
			t.Errorf("%s: a kernel that is no service ended without an error", name)
		}
		if _, err := os.Stat(filepath.Join(w.dir, ".up1x")); err == nil {
			t.Errorf("%s: the kernel made a workspace of it", name)
		}
	}
}
