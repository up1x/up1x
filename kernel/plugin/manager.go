package plugin

import (
	"bufio"
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/store"
)

// Defaults of the life of an instance.
const (
	DefaultIdleTimeout    = 5 * time.Minute
	DefaultHealthInterval = 30 * time.Second
	DefaultShutdownGrace  = 10 * time.Second
	DefaultBackoff        = 10 * time.Second
	DefaultMaxBackoff     = 5 * time.Minute
	DefaultStableAfter    = 10 * time.Minute
	// healthFailures failed health checks in a row stop an instance.
	healthFailures = 3
	// stderrDrain is how long the standard error of a program that exited
	// is read before it is closed.
	stderrDrain = time.Second
)

// Spec is what the kernel knows of a plugin before it starts it.
type Spec struct {
	// Name is the name of the plugin, which is the name of its Package.
	Name string
	// Version, for a plugin that is part of up1x, is the one it has to answer in
	// initialize, that of the kernel.
	Version string
	// Digest is the digest of the content of that Package.
	Digest string
	// Program is the absolute path of the program, Args are its arguments, and
	// Dir is the folder it runs in: that of its state when empty.
	Program string
	Args    []string
	Dir     string
	// Roles are the roles the manifest of the Package declares.
	Roles kinds.Roles
	// Permissions are the permissions the plugin was granted.
	Permissions []string
}

// ManagerOptions configure a Manager.
type ManagerOptions struct {
	Launcher *Launcher
	// Store records the processes and the status of each Plugin.
	Store *store.Store
	// Kernel is the version of the kernel, sent in initialize.
	Kernel string
	// Project is the name of the Project, sent in initialize.
	Project string
	// Capabilities are those of the kernel, sent in initialize.
	Capabilities Capabilities
	// Lookup returns the Spec of the plugin named name.
	Lookup func(name string) (Spec, bool)
	// Handler answers the calls of plugins to the kernel. InstanceFrom
	// returns the instance a call comes from.
	Handler jsonrpc.Handler
	// Lost is told about an instance that stopped while it may have been
	// running actions: a crash, failed health checks or a kill. It is not
	// told about an instance that was shut down.
	Lost func(*Instance)
	// Replaced is told that a plugin was not used, for ErrReplaced.
	Replaced func()
	Now      func() time.Time
	// Logger gets what plugins write to stderr and why instances stop.
	Logger *slog.Logger

	IdleTimeout    time.Duration
	HealthInterval time.Duration
	// HealthTimeout bounds one health check; RPC timeout by default.
	HealthTimeout time.Duration
	ShutdownGrace time.Duration
	Backoff       time.Duration
	MaxBackoff    time.Duration
	StableAfter   time.Duration
	// StartTimeout bounds initialize; RPC timeout by default.
	StartTimeout time.Duration
}

// Manager keeps one instance per plugin and starts each when it is first
// needed. In a kernel that runs as root, whose Launcher drops privileges,
// a plugin may have a second instance that keeps root, for Runs with
// privilege root alone.
type Manager struct {
	opts ManagerOptions

	mu       sync.Mutex
	live     map[instanceKey]*Instance
	retired  map[*Instance]bool
	starting map[instanceKey]*pendingStart
	// retires counts the calls of Retire for each plugin, so that a start
	// under way then, of the version before, is not kept.
	retires   map[string]int
	restarts  map[string]*restart
	stopped   bool
	instances sync.WaitGroup
}

// pendingStart is the start of an instance that is under way.
type pendingStart struct {
	// done is closed once the instance has started, or has not.
	done chan struct{}
	// cancel gives the start up, for the cause it is given.
	cancel context.CancelCauseFunc
}

// restart is when a plugin that stopped for a fault may start again.
type restart struct {
	delay time.Duration
	at    time.Time
}

// ErrReplaced reports a plugin of up1x whose program is of another version than
// the kernel, as the file of up1x was replaced since the kernel started.
var ErrReplaced = errors.New("the up1x program is of another version than the running kernel, which another one takes over from")

// BackoffError reports a plugin that stopped for a fault and may not start
// again before Until.
type BackoffError struct {
	Plugin string
	Until  time.Time
	// Cause is why the last instance stopped.
	Cause string
}

func (e *BackoffError) Error() string {
	return fmt.Sprintf("plugin %s stopped (%s); it starts again after %s", e.Plugin, e.Cause, e.Until.Format(time.RFC3339))
}

// ErrNoSuchPlugin is returned for a plugin that is not installed.
var ErrNoSuchPlugin = errors.New("no such plugin")

// ErrStopped is returned once the Manager has been stopped.
var ErrStopped = errors.New("plugin manager stopped")

// NewManager returns a Manager.
func NewManager(opts ManagerOptions) *Manager {
	def := func(d *time.Duration, v time.Duration) {
		if *d == 0 {
			*d = v
		}
	}
	def(&opts.IdleTimeout, DefaultIdleTimeout)
	def(&opts.HealthInterval, DefaultHealthInterval)
	def(&opts.HealthTimeout, jsonrpc.DefaultTimeout)
	def(&opts.ShutdownGrace, DefaultShutdownGrace)
	def(&opts.Backoff, DefaultBackoff)
	def(&opts.MaxBackoff, DefaultMaxBackoff)
	def(&opts.StableAfter, DefaultStableAfter)
	def(&opts.StartTimeout, jsonrpc.DefaultTimeout)
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	return &Manager{
		opts:     opts,
		live:     map[instanceKey]*Instance{},
		retired:  map[*Instance]bool{},
		starting: map[instanceKey]*pendingStart{},
		retires:  map[string]int{},
		restarts: map[string]*restart{},
	}
}

// instanceKey names an instance: the plugin, and whether it is the
// instance that keeps root.
type instanceKey struct {
	name string
	root bool
}

// Instance is a running plugin program and the connection to it.
type Instance struct {
	m       *Manager
	spec    Spec
	key     instanceKey
	proc    *Process
	conn    *jsonrpc.Conn
	result  InitializeResult
	started time.Time

	mu          sync.Mutex
	active      int
	lastUsed    time.Time
	lastHealth  time.Time
	healthFails int
	checking    bool
	ending      bool   // shutdown was sent or the instance was killed
	fault       string // why the instance was killed for a fault
	lastWords   string // the last line the program wrote to its standard error
	gone        chan struct{}
	stderrDone  chan struct{}
}

type instanceCtxKey struct{}

// InstanceFrom returns the instance a call of a plugin to the kernel comes
// from, in the context its handler gets.
func InstanceFrom(ctx context.Context) *Instance {
	i, _ := ctx.Value(instanceCtxKey{}).(*Instance)
	return i
}

// Plugin returns the name of the plugin.
func (i *Instance) Plugin() string { return i.spec.Name }

// Root reports whether the instance is the one that keeps root in a kernel
// that runs as root.
func (i *Instance) Root() bool { return i.key.root }

// Spec returns the Spec the instance was started with.
func (i *Instance) Spec() Spec { return i.spec }

// Outdated reports whether the plugin is not installed any more as the
// Package the instance was started from, as after an upgrade.
func (i *Instance) Outdated() bool {
	now, ok := i.m.opts.Lookup(i.spec.Name)
	return !ok || now.Digest != i.spec.Digest
}

// Process returns the program of the instance.
func (i *Instance) Process() *Process { return i.proc }

// Initialized returns the answer of the plugin to initialize.
func (i *Instance) Initialized() InitializeResult { return i.result }

// Has reports whether both the kernel and the plugin announced the capability
// named name, so that either may use it.
func (i *Instance) Has(name string) bool {
	_, ours := i.m.opts.Capabilities[name]
	_, theirs := i.result.Capabilities[name]
	return ours && theirs
}

// Gone is closed once the program has exited and the Manager has recorded
// why.
func (i *Instance) Gone() <-chan struct{} { return i.gone }

// Hold marks the instance as busy, as for a Run that is running on it,
// until the returned function is called. A busy instance is not idle, and
// a retired one is not shut down.
func (i *Instance) Hold() (release func()) {
	i.mu.Lock()
	i.active++
	i.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			i.mu.Lock()
			i.active--
			i.lastUsed = i.m.opts.Now()
			i.mu.Unlock()
			i.m.reapRetired(i)
		})
	}
}

// touch puts off that i is idle. It is called with the lock of the Manager held,
// so that Check never shuts down an instance that Get just gave out.
func (i *Instance) touch() {
	i.mu.Lock()
	i.lastUsed = i.m.opts.Now()
	i.mu.Unlock()
}

// Call calls method on the plugin. The instance is busy during the call.
func (i *Instance) Call(ctx context.Context, method string, params, result any) error {
	release := i.Hold()
	defer release()
	return i.conn.Call(ctx, method, params, result)
}

// Notify sends a notification to the plugin.
func (i *Instance) Notify(ctx context.Context, method string, params any) error {
	return i.conn.Notify(ctx, method, params)
}

// Kill kills the process group of the instance for a fault: the plugin
// is then told Lost, restarts with a backoff and its Plugin is not Ready.
// Without a reason there is no fault, and nothing of that.
func (i *Instance) Kill(reason string) {
	i.mu.Lock()
	if i.fault == "" {
		i.fault = reason
	}
	i.ending = true
	i.mu.Unlock()
	_ = i.proc.Kill()
}

// Get returns the instance of the plugin named name, and starts it when
// none runs. It serves every call but a Run with privilege root: in a
// kernel that runs as root, it runs as the runAs user.
func (m *Manager) Get(ctx context.Context, name string) (*Instance, error) {
	return m.get(ctx, instanceKey{name: name})
}

// GetRoot returns the instance of the plugin named name that serves a Run
// with privilege root, and starts it when none runs. In a kernel that runs
// as root it is an instance of its own that keeps root; elsewhere it is
// the one instance of the plugin, which raises its privileges per Run.
func (m *Manager) GetRoot(ctx context.Context, name string) (*Instance, error) {
	return m.get(ctx, instanceKey{name: name, root: m.opts.Launcher.DropsPrivileges()})
}

// Unchecked reports whether a call of the plugin named name, with root for the
// instance of GetRoot, would start its program and only then learn whether that is
// still of the version of the kernel.
func (m *Manager) Unchecked(name string, root bool) bool {
	spec, ok := m.opts.Lookup(name)
	if !ok || spec.Version == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.live[instanceKey{name: name, root: root && m.opts.Launcher.DropsPrivileges()}] == nil
}

// answers reports whether i can be called. When it cannot, answers returns once
// watch has recorded why, so that the plugin starts again or waits out its
// backoff.
func (i *Instance) answers(ctx context.Context) (bool, error) {
	select {
	case <-i.proc.Done():
	case <-i.conn.Done():
		// A call would end with an outcome that nobody knows, though the plugin
		// never got it. The program exits with its connection, or is made to.
		select {
		case <-i.proc.Done():
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(stderrDrain):
			i.Kill("plugin closed its connection")
		}
	default:
		return true, nil
	}
	select {
	case <-i.gone:
		return false, nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

func (m *Manager) get(ctx context.Context, key instanceKey) (*Instance, error) {
	name := key.name
	for {
		m.mu.Lock()
		if m.stopped {
			m.mu.Unlock()
			return nil, ErrStopped
		}
		if i := m.live[key]; i != nil {
			i.touch()
			m.mu.Unlock()
			if answers, err := i.answers(ctx); err != nil {
				return nil, err
			} else if answers {
				return i, nil
			}
			m.forget(i)
			continue
		}
		if s := m.starting[key]; s != nil {
			m.mu.Unlock()
			select {
			case <-s.done:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if r := m.restarts[name]; r != nil && m.opts.Now().Before(r.at) {
			m.mu.Unlock()
			return nil, &BackoffError{Plugin: name, Until: r.at, Cause: m.lastError(ctx, name)}
		}
		sctx, cancel := context.WithCancelCause(ctx)
		s := &pendingStart{done: make(chan struct{}), cancel: cancel}
		m.starting[key] = s
		retires := m.retires[name]
		m.mu.Unlock()

		i, err := m.start(sctx, key)
		cancel(nil)
		m.mu.Lock()
		delete(m.starting, key)
		old := m.retires[name] != retires
		switch {
		case err != nil:
		case old:
			m.retired[i] = true
		default:
			i.touch()
			m.live[key] = i
		}
		m.mu.Unlock()
		close(s.done)
		if old && ctx.Err() == nil {
			if i != nil {
				m.reapRetired(i)
			}
			continue
		}
		return i, err
	}
}

func (m *Manager) lastError(ctx context.Context, name string) string {
	rec, err := m.opts.Store.Get(ctx, Key(name))
	if err != nil {
		return "fault"
	}
	if s, _ := rec.Object.Status["lastError"].(string); s != "" {
		return s
	}
	return "fault"
}

// start starts the instance key of a plugin and makes the handshake. The end of
// ctx gives that up, which is no fault of the plugin.
func (m *Manager) start(ctx context.Context, key instanceKey) (*Instance, error) {
	name := key.name
	spec, ok := m.opts.Lookup(name)
	if !ok {
		return nil, fmt.Errorf("start plugin %s: %w", name, ErrNoSuchPlugin)
	}
	proc, err := m.opts.Launcher.Start(ctx, Program{Plugin: name, Path: spec.Program, Args: spec.Args, Dir: spec.Dir, Permissions: spec.Permissions, Root: key.root})
	if notStartable(err) {
		// The runAs user, the program and the permissions are the kernel's
		// and the user's to fix, not a fault of the plugin: the next call
		// tries again at once.
		return nil, err
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("start plugin %s: %w", name, context.Cause(ctx))
		}
		m.fault(ctx, name, err.Error(), time.Time{})
		return nil, err
	}
	now := m.opts.Now()
	if err := m.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		return tx.RecordProcess(ctx, store.Process{PID: proc.PID, Start: proc.Start, Plugin: name, Started: now})
	}); err != nil {
		_ = proc.Kill()
		<-proc.Done()
		_ = proc.Stderr.Close()
		return nil, fmt.Errorf("start plugin %s: %w", name, err)
	}
	i := &Instance{
		m: m, spec: spec, key: key, proc: proc, started: now, lastUsed: now, lastHealth: now,
		gone: make(chan struct{}), stderrDone: make(chan struct{}),
	}
	i.conn = jsonrpc.New(proc.Stdout, proc.Stdin, jsonrpc.Options{
		Handler: jsonrpc.HandlerFunc(func(ctx context.Context, method string, params jsontext.Value) (any, error) {
			if m.opts.Handler == nil {
				return nil, jsonrpc.NewError(jsonrpc.CodeMethodNotFound, "", "method not found: "+method)
			}
			return m.opts.Handler.Handle(context.WithValue(ctx, instanceCtxKey{}, i), method, params)
		}),
		Closer: proc.Stdin,
		Logger: m.opts.Logger,
	})
	m.instances.Add(2)
	go func() {
		defer m.instances.Done()
		_ = i.conn.Serve(context.WithoutCancel(ctx))
	}()
	go func() {
		defer m.instances.Done()
		m.logStderr(i)
	}()
	go m.watch(context.WithoutCancel(ctx), i)

	if err := m.handshake(ctx, i); err != nil {
		fault := ""
		switch {
		case errors.Is(err, ErrReplaced):
			// No fault of the plugin: the kernel is what is out of date.
		case ctx.Err() != nil:
			err = context.Cause(ctx)
		default:
			err = i.ended(ctx, err)
			fault = err.Error()
		}
		i.Kill(fault)
		<-i.gone
		if errors.Is(err, ErrReplaced) && m.opts.Replaced != nil {
			m.opts.Replaced()
		}
		if why := proc.dropFailed(); why != "" {
			return nil, &DropError{Plugin: name, RunAs: m.opts.Launcher.opts.RunAs, Err: errors.New(why)}
		}
		return nil, fmt.Errorf("start plugin %s: %w", name, err)
	}
	if err := updateStatus(ctx, m.opts.Store, name, func(st *kinds.PluginStatus) {
		st.Conditions = setCondition(st.Conditions, object.Condition{Type: kinds.ConditionReady, Status: object.ConditionTrue, Reason: "Started"}, now)
		st.ProtocolVersion = i.result.ProtocolVersion
		st.GrantedPermissions = slices.Clone(spec.Permissions)
		roles := i.result.Roles
		st.Roles = &roles
	}); err != nil {
		m.opts.Logger.WarnContext(ctx, "write plugin status", "plugin", name, "error", err)
	}
	return i, nil
}

// ended adds to err, with which the handshake failed, how the program ended and
// what it last wrote to its standard error, if it ended by itself.
func (i *Instance) ended(ctx context.Context, err error) error {
	select {
	case <-i.proc.Done():
	case <-ctx.Done():
		return err
	case <-time.After(stderrDrain):
		return err
	}
	how := "exit status 0"
	if e := i.proc.Err(); e != nil {
		how = e.Error()
	}
	select {
	case <-i.stderrDone:
	case <-time.After(stderrDrain):
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.lastWords == "" {
		return fmt.Errorf("%w: the program ended with %s", err, how)
	}
	return fmt.Errorf("%w: the program ended with %s, and last wrote %.500q", err, how, i.lastWords)
}

// handshake sends initialize and initialized and checks the answer.
func (m *Manager) handshake(ctx context.Context, i *Instance) error {
	ctx, cancel := context.WithTimeout(ctx, m.opts.StartTimeout)
	defer cancel()
	params := InitializeParams{
		ProtocolVersions:   []string{ProtocolVersion},
		Kernel:             m.opts.Kernel,
		Capabilities:       m.opts.Capabilities,
		GrantedPermissions: slices.Clone(i.spec.Permissions),
		Project:            m.opts.Project,
	}
	if params.GrantedPermissions == nil {
		params.GrantedPermissions = []string{}
	}
	if err := i.conn.Call(ctx, MethodInitialize, params, &i.result); err != nil {
		return fmt.Errorf("initialize: %w", err)
	}
	if v := i.result.Plugin.Version; i.spec.Version != "" && v != i.spec.Version {
		return fmt.Errorf("initialize: the plugin is of up1x %s, the kernel of %s: %w", v, i.spec.Version, ErrReplaced)
	}
	if i.result.ProtocolVersion != ProtocolVersion {
		return fmt.Errorf("initialize: plugin chose protocol version %q, the kernel speaks %q", i.result.ProtocolVersion, ProtocolVersion)
	}
	if err := checkRoles(i.result.Roles, i.spec.Roles); err != nil {
		return err
	}
	if err := i.conn.Notify(ctx, MethodInitialized, Empty{}); err != nil {
		return fmt.Errorf("initialized: %w", err)
	}
	return nil
}

// checkRoles refuses roles that go beyond those of the manifest.
func checkRoles(got, manifest kinds.Roles) error {
	var extra []string
	for _, k := range got.Kinds {
		if !hasKind(manifest.Kinds, k) {
			extra = append(extra, "kind "+k)
		}
	}
	for _, k := range got.Controllers {
		if !hasKind(manifest.Controllers, k) {
			extra = append(extra, "controller of "+k)
		}
	}
	for _, s := range got.Sources {
		if !hasKind(manifest.Sources, s) {
			extra = append(extra, "source "+s)
		}
	}
	if got.Actions && !manifest.Actions {
		extra = append(extra, "actions")
	}
	if len(extra) > 0 {
		return fmt.Errorf("plugin announces roles its Package does not declare: %s", strings.Join(extra, ", "))
	}
	return nil
}

// hasKind reports whether names holds kind, written as Kind or group/Kind
// on either side.
func hasKind(names []string, kind string) bool {
	return slices.ContainsFunc(names, func(n string) bool {
		return n == kind || strings.HasSuffix(kind, "/"+n) || strings.HasSuffix(n, "/"+kind)
	})
}

func (m *Manager) logStderr(i *Instance) {
	defer close(i.stderrDone)
	sc := bufio.NewScanner(i.proc.Stderr)
	sc.Buffer(make([]byte, 4096), 64<<10)
	for sc.Scan() {
		m.opts.Logger.InfoContext(context.Background(), "plugin stderr", "plugin", i.spec.Name, "pid", i.proc.PID, "line", sc.Text())
		if line := strings.TrimSpace(sc.Text()); line != "" {
			i.mu.Lock()
			i.lastWords = line
			i.mu.Unlock()
		}
	}
	// A line too long to log still must not stop the program, which would
	// block once the pipe is full.
	_, _ = io.Copy(io.Discard, i.proc.Stderr)
	_ = i.proc.Stderr.Close()
}

// watch waits for the program of i to exit and forgets the instance.
func (m *Manager) watch(ctx context.Context, i *Instance) {
	<-i.proc.Done()
	// The program may leave children in its group; they go with it.
	_ = i.proc.Kill()
	if err := m.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		return tx.ForgetProcess(ctx, i.proc.PID, i.proc.Start)
	}); err != nil {
		m.opts.Logger.WarnContext(ctx, "forget plugin process", "plugin", i.spec.Name, "pid", i.proc.PID, "error", err)
	}
	i.mu.Lock()
	fault, ending := i.fault, i.ending
	i.mu.Unlock()
	if !ending {
		fault = "plugin exited"
		if err := i.proc.Err(); err != nil {
			fault = "plugin exited: " + err.Error()
		}
	}
	if why := i.proc.dropFailed(); why != "" {
		// The wrapper could not drop root, so the program never ran: the
		// kernel's to fix, not a fault of the plugin.
		m.opts.Logger.WarnContext(ctx, "plugin not started: root could not be dropped", "plugin", i.spec.Name, "pid", i.proc.PID, "reason", why)
		fault = ""
	}
	if fault != "" {
		m.opts.Logger.WarnContext(ctx, "plugin stopped", "plugin", i.spec.Name, "pid", i.proc.PID, "reason", fault)
		m.fault(ctx, i.spec.Name, fault, i.started)
	}
	// Only now may another instance start: the backoff is known.
	m.forget(i)
	close(i.gone)
	if fault != "" && m.opts.Lost != nil {
		m.opts.Lost(i)
	}
	// What the program wrote last is read to its end, unless something
	// that left its group still holds its standard error. Nothing but the
	// log waits for it.
	select {
	case <-i.stderrDone:
	case <-time.After(stderrDrain):
		_ = i.proc.Stderr.Close()
	}
}

// forget drops i, whose program has exited.
func (m *Manager) forget(i *Instance) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.live[i.key] == i {
		delete(m.live, i.key)
	}
	delete(m.retired, i)
}

// fault records that an instance of name stopped for a fault, and when the
// plugin may start again. started is when the instance started, if it
// did.
func (m *Manager) fault(ctx context.Context, name, reason string, started time.Time) {
	now := m.opts.Now()
	m.mu.Lock()
	r := m.restarts[name]
	switch {
	case r == nil || (!started.IsZero() && now.Sub(started) >= m.opts.StableAfter):
		r = &restart{delay: m.opts.Backoff}
	default:
		r.delay = min(r.delay*2, m.opts.MaxBackoff)
	}
	r.at = now.Add(r.delay)
	m.restarts[name] = r
	m.mu.Unlock()
	if err := updateStatus(ctx, m.opts.Store, name, func(st *kinds.PluginStatus) {
		st.Conditions = setCondition(st.Conditions, object.Condition{Type: kinds.ConditionReady, Status: object.ConditionFalse, Reason: "Stopped", Message: reason}, now)
		st.RestartCount++
		st.LastError = reason
	}); err != nil {
		m.opts.Logger.WarnContext(ctx, "write plugin status", "plugin", name, "error", err)
	}
}

// Check shuts down instances that are idle and checks the health of the
// others, as due at the Manager's clock, and returns once that is done. Run calls
// it on a timer.
func (m *Manager) Check(ctx context.Context) {
	now := m.opts.Now()
	var wg sync.WaitGroup
	m.mu.Lock()
	for key, i := range m.live {
		i.mu.Lock()
		idle := i.active == 0 && now.Sub(i.lastUsed) >= m.opts.IdleTimeout
		health := !idle && !i.checking && !i.ending && now.Sub(i.lastHealth) >= m.opts.HealthInterval
		if health {
			i.checking = true
		}
		i.mu.Unlock()
		switch {
		case idle:
			delete(m.live, key)
			m.retired[i] = true
			// The end of ctx does not cut short the time it has to stop.
			wg.Go(func() { m.shutdown(context.WithoutCancel(ctx), i) })
		case health:
			wg.Go(func() { m.checkHealth(ctx, i) })
		}
	}
	m.mu.Unlock()
	wg.Wait()
}

func (m *Manager) checkHealth(ctx context.Context, i *Instance) {
	hctx, cancel := context.WithTimeout(ctx, m.opts.HealthTimeout)
	err := i.conn.Call(hctx, MethodHealth, Empty{}, nil)
	cancel()
	i.mu.Lock()
	i.checking = false
	i.lastHealth = m.opts.Now()
	if err == nil {
		i.healthFails = 0
		i.mu.Unlock()
		return
	}
	if i.ending || ctx.Err() != nil {
		// It is stopping, or the check was given up: no fault of the plugin.
		i.mu.Unlock()
		return
	}
	i.healthFails++
	fails := i.healthFails
	i.mu.Unlock()
	m.opts.Logger.WarnContext(ctx, "plugin health check failed", "plugin", i.spec.Name, "failures", fails, "error", err)
	if fails >= healthFailures {
		i.Kill(fmt.Sprintf("%d health checks failed in a row: %v", fails, err))
	}
}

// retire takes i out of use: the next Get starts a new instance.
func (m *Manager) retire(i *Instance) {
	m.mu.Lock()
	if m.live[i.key] == i {
		delete(m.live, i.key)
	}
	m.retired[i] = true
	m.mu.Unlock()
}

// Retire takes the instances of the plugin named name out of use, as after
// an upgrade of its Package: the next Get starts the new version, and the
// old instances are shut down once nothing holds them.
func (m *Manager) Retire(name string) {
	m.mu.Lock()
	m.retires[name]++
	m.mu.Unlock()
	for _, root := range []bool{false, true} {
		m.mu.Lock()
		i := m.live[instanceKey{name: name, root: root}]
		m.mu.Unlock()
		if i == nil {
			continue
		}
		m.retire(i)
		m.reapRetired(i)
	}
}

// reapRetired shuts i down if it is retired and nothing holds it.
func (m *Manager) reapRetired(i *Instance) {
	m.mu.Lock()
	retired := m.retired[i]
	m.mu.Unlock()
	i.mu.Lock()
	idle := i.active == 0
	i.mu.Unlock()
	if retired && idle {
		go m.shutdown(context.Background(), i)
	}
}

// shutdown asks i to stop, and kills it if it is still there after the
// grace period.
func (m *Manager) shutdown(ctx context.Context, i *Instance) {
	i.mu.Lock()
	if i.ending {
		i.mu.Unlock()
		<-i.gone
		return
	}
	i.ending = true
	i.mu.Unlock()
	cctx, cancel := context.WithTimeout(ctx, m.opts.ShutdownGrace)
	defer cancel()
	_ = i.conn.Call(cctx, MethodShutdown, Empty{}, nil)
	select {
	case <-i.gone:
		return
	case <-cctx.Done():
	}
	m.opts.Logger.WarnContext(ctx, "plugin ignored shutdown", "plugin", i.spec.Name, "pid", i.proc.PID)
	_ = i.proc.Kill()
	<-i.gone
}

// Run calls Check every interval until ctx is done, and then returns once the
// checks under way have ended. None waits for the one before, so an instance that
// does not answer holds up the checks of no other.
func (m *Manager) Run(ctx context.Context, interval time.Duration) {
	var checks sync.WaitGroup
	defer checks.Wait()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			checks.Go(func() { m.Check(ctx) })
		}
	}
}

// Stop shuts down every instance, as when the kernel stops, and gives up those
// that are starting. Get fails afterwards.
func (m *Manager) Stop(ctx context.Context) {
	m.mu.Lock()
	m.stopped = true
	starting := slices.Collect(maps.Values(m.starting))
	m.mu.Unlock()
	for _, s := range starting {
		s.cancel(ErrStopped)
		// One that started all the same is shut down with the others below.
		<-s.done
	}
	m.mu.Lock()
	all := make([]*Instance, 0, len(m.live)+len(m.retired))
	for _, i := range m.live {
		all = append(all, i)
	}
	for i := range m.retired {
		all = append(all, i)
	}
	m.live = map[instanceKey]*Instance{}
	m.mu.Unlock()
	var wg sync.WaitGroup
	for _, i := range all {
		wg.Go(func() { m.shutdown(ctx, i) })
	}
	wg.Wait()
	m.instances.Wait()
}

// KillLeftovers kills the plugin processes that a previous kernel of the
// Store recorded and that still run, and forgets them all. The kernel calls
// it when it starts, before it looks at Runs whose outcome is unknown.
func KillLeftovers(ctx context.Context, s *store.Store, wait time.Duration) (killed []store.Process, err error) {
	ps, err := s.Processes(ctx)
	if err != nil {
		return nil, err
	}
	for _, p := range ps {
		ok, err := KillLeftover(Leftover{PID: p.PID, Start: p.Start}, wait)
		if err != nil {
			return killed, err
		}
		if ok {
			killed = append(killed, p)
		}
		if err := s.Tx(ctx, func(tx *store.Tx) error { return tx.ForgetProcess(ctx, p.PID, p.Start) }); err != nil {
			return killed, err
		}
	}
	return killed, nil
}

// notStartable reports whether err, from Launcher.Start, says that the
// plugin cannot be started as the kernel is set up, or not as root, which
// is no fault of the plugin.
func notStartable(err error) bool {
	_, drop := errors.AsType[*DropError](err)
	_, unsafe := errors.AsType[*UnsafeProgramError](err)
	return drop || unsafe || errors.Is(err, ErrNotPrivileged)
}
