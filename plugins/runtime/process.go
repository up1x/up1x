package runtime

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/up1x/up1x/sdk"
)

const (
	// firstRestart and maxRestart bound the wait before a process that
	// ended is started again, which doubles each time.
	firstRestart = time.Second
	maxRestart   = time.Minute
	// stopGrace is how long a process has to end after SIGTERM, within the
	// 10s that the kernel gives the plugin to shut down.
	stopGrace = 5 * time.Second
)

// processes holds the programs of the Services with backend process, by
// the name of the object. They run in the process group of the plugin, so
// the kernel kills them with it: none ever outlives the plugin.
type processes struct {
	mu   sync.Mutex
	live map[string]*process
	// applying are the objects whose apply runs, which for a while have no
	// process.
	applying map[string]bool
}

func (ps *processes) get(name string) *process {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.live[name]
}

// apply notes that an apply of the object name runs, until done is called.
func (ps *processes) apply(name string) (done func()) {
	set := func(on bool) {
		ps.mu.Lock()
		defer ps.mu.Unlock()
		if ps.applying == nil {
			ps.applying = map[string]bool{}
		}
		ps.applying[name] = on
	}
	set(true)
	return func() { set(false) }
}

// state returns what the controller writes about the process of the object
// name. Without one, the kernel started again since, and its processes
// ended with it.
func (ps *processes) state(name string) observed {
	ps.mu.Lock()
	pr, applying := ps.live[name], ps.applying[name]
	ps.mu.Unlock()
	switch {
	case pr != nil:
		return pr.state()
	case applying:
		return observed{reason: "Starting"}
	default:
		return observed{reason: "KernelRestarted", repair: true}
	}
}

// stop stops the process of the object name, if there is one, and forgets
// it.
func (ps *processes) stop(name string) {
	ps.mu.Lock()
	old := ps.live[name]
	delete(ps.live, name)
	ps.mu.Unlock()
	if old != nil {
		old.stop()
	}
}

func (ps *processes) put(name string, pr *process) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if ps.live == nil {
		ps.live = map[string]*process{}
	}
	ps.live[name] = pr
}

// stopAll stops every process, as when the plugin shuts down.
func (ps *processes) stopAll() {
	ps.mu.Lock()
	all := slices.Collect(maps.Values(ps.live))
	ps.live = nil
	ps.mu.Unlock()
	var wg sync.WaitGroup
	for _, pr := range all {
		wg.Go(pr.stop)
	}
	wg.Wait()
}

// process is a program that is started again as its restart policy says.
type process struct {
	argv, env []string
	dir, log  string
	restart   string
	// config is a digest of what the process runs with.
	config string

	quit chan struct{} // closed to stop it
	done chan struct{} // closed once it is stopped or ended for good

	mu      sync.Mutex
	cmd     *exec.Cmd
	running bool
	// failed is set when the program ended for good with a failure.
	failed   bool
	restarts int
}

// launch starts pr and keeps it running in the background.
func (pr *process) launch() error {
	pr.quit, pr.done = make(chan struct{}), make(chan struct{})
	if err := pr.start(); err != nil {
		return &sdk.Error{Code: sdk.CodeInvalidInput, Reason: sdk.ReasonStartFailed, Message: "start " + pr.argv[0] + ": " + err.Error()}
	}
	go pr.keep()
	return nil
}

func (pr *process) start() error {
	if err := os.MkdirAll(filepath.Dir(pr.log), 0o700); err != nil {
		return err
	}
	out, err := os.OpenFile(pr.log, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }()
	// No Setpgid: it stays in the process group of the plugin.
	cmd := exec.CommandContext(context.Background(), pr.argv[0], pr.argv[1:]...) //nolint:gosec // the program the Service names, without a shell
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = pr.dir, pr.env, out, out
	pr.mu.Lock()
	defer pr.mu.Unlock()
	select {
	case <-pr.quit:
		return errors.New("stopped")
	default:
	}
	if err := start(cmd); err != nil {
		return err
	}
	if pr.cmd != nil {
		pr.restarts++
	}
	pr.cmd, pr.running = cmd, true
	return nil
}

// keep waits for the program to end and starts it again as restart says,
// until stop.
func (pr *process) keep() {
	defer close(pr.done)
	wait := firstRestart
	for {
		began := time.Now()
		err := pr.cmd.Wait()
		ended := pr.restart != "always" && (pr.restart != "on-failure" || err == nil)
		pr.mu.Lock()
		pr.running, pr.failed = false, ended && err != nil
		pr.mu.Unlock()
		if ended {
			return
		}
		if time.Since(began) > maxRestart {
			wait = firstRestart
		}
		for started := false; !started; started = pr.start() == nil {
			select {
			case <-pr.quit:
				return
			case <-time.After(wait):
			}
			wait = min(wait*2, maxRestart)
		}
	}
}

// stop ends the program, and kills it when it does not end in stopGrace.
//
// shortcut: programs that the program started itself go on until the plugin
// stops, as they share its process group; a shell should exec the program.
func (pr *process) stop() {
	close(pr.quit)
	pr.signal(syscall.SIGTERM)
	select {
	case <-pr.done:
		return
	case <-time.After(stopGrace):
	}
	pr.signal(syscall.SIGKILL)
	<-pr.done
}

func (pr *process) signal(sig syscall.Signal) {
	pr.mu.Lock()
	defer pr.mu.Unlock()
	if pr.running {
		_ = pr.cmd.Process.Signal(sig)
	}
}

func (pr *process) state() observed {
	pr.mu.Lock()
	defer pr.mu.Unlock()
	o := observed{restarts: pr.restarts}
	if pr.running {
		o.ready, o.reason, o.pid = true, "Running", pr.cmd.Process.Pid
		return o
	}
	select {
	case <-pr.done:
		o.reason = "Exited"
		if pr.failed {
			o.reason = "Failed"
		}
	default:
		o.reason = "Restarting"
	}
	return o
}

// processApply runs the program of r.Object in the process group of the
// plugin, or runs it again when its spec changed or it ended.
func (p *plugin) processApply(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	if r.Workspace == "" {
		return nil, sdk.Errorf("NoWorkspace", "the plugin was not given the workspace, where a process runs")
	}
	name := r.Object.Name()
	defer p.procs.apply(name)()
	dir, err := stateFolder(name)
	if err != nil {
		return nil, err
	}
	file, err := p.readConfig(ctx, r)
	if err != nil {
		return nil, err
	}
	path, sum := "", ""
	if file != nil {
		path, sum = filepath.Join(dir, "config", file.name), file.digest
	}
	secrets, err := p.secretEnv(ctx, r)
	if err != nil {
		return nil, err
	}
	argv, env := command(&r.Object, path)
	env = append(env, secrets...)
	restart, _ := r.Object.Spec["restart"].(string)
	pr := &process{
		argv: argv, dir: r.Workspace, log: filepath.Join(dir, "output.log"), restart: restart,
		env: slices.Concat(os.Environ(), env), config: digest(argv, env, []string{r.Workspace, restart, sum}),
	}
	if r.FromAgent {
		pr.env = ofAgent(pr.env)
	}
	out := &sdk.Result{Outputs: map[string]any{"log": pr.log}}
	if old := p.procs.get(name); old != nil && old.config == pr.config {
		select {
		case <-old.done:
		default:
			return out, nil
		}
	}
	p.procs.stop(name)
	if file != nil {
		if err := writeFile(path, file.data); err != nil {
			return nil, err
		}
	}
	if err := pr.launch(); err != nil {
		return nil, err
	}
	p.procs.put(name, pr)
	return out, nil
}

// stateFolder returns the folder of the Service name in the folder of state
// that the kernel keeps for the plugin, whose tmp is its TMPDIR.
func stateFolder(name string) (string, error) {
	tmp := os.Getenv("TMPDIR")
	if dir := filepath.Dir(tmp); filepath.Base(tmp) == "tmp" && filepath.Base(dir) == "runtime" {
		return filepath.Join(dir, "services", name), nil
	}
	return "", sdk.Errorf("NoStateFolder", fmt.Sprintf("the plugin has no folder of state that lasts, as its TMPDIR is %s: a kernel that runs as root gives it none, so there only backend docker and scope system work; otherwise take TMPDIR out of env.allow in the configuration of the user", tmp))
}

// writeFile writes a file that only the user can read, and its folder.
func writeFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil { //nolint:gosec // a path the plugin makes itself
		return err
	}
	tmp := path + ".new"
	err := os.WriteFile(tmp, data, 0o600) //nolint:gosec // a path the plugin makes itself
	if err == nil {
		err = os.Rename(tmp, path) //nolint:gosec // a path the plugin makes itself
	}
	if err != nil {
		_ = os.Remove(tmp) //nolint:gosec // a path the plugin makes itself
	}
	return err
}
