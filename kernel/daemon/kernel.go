package daemon

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/check"
	"github.com/up1x/up1x/kernel/events"
	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/packages"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/rbac"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/storeloc"
	"github.com/up1x/up1x/kernel/tools"
	"github.com/up1x/up1x/kernel/userconfig"
	"github.com/up1x/up1x/kernel/value"
)

// DefaultIdle is how long a kernel with no client and no Run that keeps it
// alive waits before it stops.
const DefaultIdle = 10 * time.Minute

// Methods of the kernel itself, apart from the API.
const (
	// MethodStatus returns a Status.
	MethodStatus = "kernel/status"
	// MethodToolProblems checks the tools of the installed Packages and
	// returns a ToolProblems. Only up1x doctor asks: a check may run
	// programs.
	MethodToolProblems = "kernel/toolProblems"
	// MethodSecretProblems returns a SecretProblems. Only up1x doctor asks:
	// it reads every Secret.
	MethodSecretProblems = "kernel/secretProblems"
	// MethodShutdown asks the kernel to stop once no Run is Running.
	MethodShutdown = "kernel/shutdown"
)

// StatusParams are the params of MethodStatus.
type StatusParams struct {
	// Reconciled asks that the kernel has reconciled the objects of its controllers
	// once since it started, as run.Invoker.AwaitReconciled waits for, so that NotReady
	// is not what the last kernel saw. A client that connects does not ask it.
	Reconciled bool `json:"reconciled,omitzero"`
}

// ShutdownParams are the params of MethodShutdown.
type ShutdownParams struct {
	// Successor is the version of the kernel that the caller wants to go on after this
	// one. When it is another version, a kernel service ends with ErrReplaced, so that its
	// manager starts the next kernel also when the caller no longer waits for that.
	Successor string `json:"successor,omitzero"`
}

// Status is the result of MethodStatus.
type Status struct {
	Version string `json:"version"`
	PID     int    `json:"pid"`
	// Workspace is the real path of the workspace.
	Workspace string `json:"workspace"`
	// NotLoaded says why the kernel has nothing installed, when it has not.
	NotLoaded string `json:"notLoaded,omitzero"`
	// LoginShell is false when the PATH of the user's login shell could not
	// be read and the kernel's own PATH stands in for it.
	LoginShell bool `json:"loginShell"`
	// ShortSecrets names the values of Secrets, as <secret>/<key>, that
	// are too short to be masked inside other text.
	ShortSecrets []string `json:"shortSecrets,omitzero"`
	// Service is true for a kernel that a kernel service runs, and Server for
	// that of a server. A server tells someone who is no owner only this and its
	// Version.
	Service bool `json:"service,omitzero"`
	Server  bool `json:"server,omitzero"`
	// NotReady are the objects whose condition Ready is False.
	NotReady []NotReady `json:"notReady,omitzero"`
}

// SecretProblems is the result of MethodSecretProblems.
type SecretProblems struct {
	// Missing names the keys of Secrets kept in the store, as
	// <secret>/<key>, that have no value.
	Missing []string `json:"missing,omitzero"`
	// KeyNotBackedUp is true when the store has a key that no backup
	// holds.
	KeyNotBackedUp bool `json:"keyNotBackedUp,omitzero"`
}

// ToolProblems is the result of MethodToolProblems.
type ToolProblems struct {
	// Problems are the tools of installed Packages that fail their check,
	// each with its Package.
	Problems []string `json:"problems,omitzero"`
}

// NotReady is an object whose condition Ready is False, such as a Host
// whose probe failed: as <kind>/<name>, with the reason and message of the
// condition.
type NotReady struct {
	Object  string `json:"object"`
	Reason  string `json:"reason,omitzero"`
	Message string `json:"message,omitzero"`
}

// Options configure Run.
type Options struct {
	// Dir is the root of the workspace and Entry its entry file, relative
	// to Dir.
	Dir, Entry string
	// Version is the version of this kernel, and Build what tells apart two
	// builds of one version: Version when empty.
	Version, Build string
	// Bundles are the Packages that are part of the up1x program, whose plugins
	// it runs itself.
	Bundles []packages.Bundle
	// Program is the absolute path of the up1x program, which plugin
	// programs start through.
	Program string
	// Idle defaults to DefaultIdle; Tick, how often the kernel checks it,
	// to a second.
	Idle, Tick time.Duration
	// Service is true for a kernel that a service manager runs, which
	// never stops for being idle, lest the manager start it again and
	// again.
	Service bool
	Logger  *slog.Logger
	// Keyring keeps the key of the store; nil means the keyring of the
	// system.
	Keyring secret.Keyring
	// Rules are those of apply.Workspace.
	Rules []check.Rule
	// Releases is that of packages.Options, for tests.
	Releases http.RoundTripper
	// ShutdownGrace, HealthInterval and HealthTimeout are those of
	// plugin.ManagerOptions, and PluginIdle its IdleTimeout, for tests.
	ShutdownGrace, HealthInterval, HealthTimeout, PluginIdle time.Duration
	// FirstReconcile is that of run.InvokerOptions, for tests.
	FirstReconcile time.Duration
	// Serve is true for the kernel of a server, which many users share, and
	// so judges the rights of each caller. It never stops for being idle.
	Serve bool
	// Listen, with Serve, is where it listens on the network; nil listens on
	// the socket alone.
	Listen *ListenOptions
}

// Kernel is a running kernel.
type Kernel struct {
	opts      Options
	loc       *storeloc.Location
	store     *store.Store
	ws        *apply.Workspace
	plugins   *plugin.Manager
	invoker   *run.Invoker
	executor  *run.Executor
	secrets   *secret.Values
	tools     *tools.Checker
	owner     string
	host      bool
	installed atomic.Pointer[apply.Installed]
	api       *api.Server
	// netLn is where a server listens, and remotes who came in there.
	netLn   net.Listener
	remotes remotes
	// summaryRV is the resource version of the store when the summary was
	// last written, and summaryOf what was installed then, as an apply that
	// changes no object may come from another entry file; only watch touches them.
	summaryRV int64
	summaryOf *apply.Installed
	// summaryWhy is the notLoaded of the summary.
	summaryWhy string

	mu        sync.Mutex
	notLoaded string
	// replaced is set once the kernel makes way for that of another up1x, whose
	// program took the place of its own or whose command asked for that.
	replaced bool
	clients  int
	lastSeen time.Time
	stop     chan struct{}
	stopOnce sync.Once
}

// Run runs the kernel of the workspace until ctx ends, it has been idle for
// opts.Idle, or a client asks it to stop. It returns ErrRunning, having
// touched nothing in the store, when another kernel holds the store.
func Run(ctx context.Context, opts Options) (err error) {
	if opts.Idle == 0 {
		opts.Idle = DefaultIdle
	}
	opts.Build = cmp.Or(opts.Build, opts.Version)
	bundled, err := packages.LoadBundled(ctx, opts.Bundles, opts.Version, opts.Build)
	if err != nil {
		return err
	}
	if opts.Tick == 0 {
		opts.Tick = time.Second
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	// Whether the kernel may run as root is the user's to say, through
	// the configuration or the environment, never the workspace's.
	folder, cfg, err := openConfig()
	if err != nil {
		return err
	}
	owner, err := principal.Owner(cfg.AllowRoot || principal.AllowRoot(os.Getenv(principal.EnvAllowRoot)))
	if err != nil {
		return err
	}
	runAs, err := rootSettings(ctx, &opts, cfg)
	if err != nil {
		return err
	}
	loc, err := storeloc.Find(opts.Dir)
	if err != nil {
		return err
	}
	// A server that cannot listen never touches the store.
	var netLn net.Listener
	if opts.Listen != nil {
		if netLn, err = opts.Listen.listen(ctx); err != nil {
			return err
		}
		defer func() { _ = netLn.Close() }()
	}
	lock, err := takeLock(ctx, loc.Dir, opts.Service)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()

	s, err := openStore(ctx, loc, opts.Serve)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	k := &Kernel{opts: opts, loc: loc, store: s, owner: owner, netLn: netLn, stop: make(chan struct{}), lastSeen: time.Now()}
	host, err := k.hostEnv(ctx, cfg.EnvAllow)
	if err != nil {
		return err
	}
	launcher := plugin.NewLauncher(plugin.LauncherOptions{
		Wrapper: opts.Program, StateDir: filepath.Join(loc.Dir, "plugins"), Host: host, RunAs: runAs,
	})
	k.tools = tools.New(tools.Options{Path: host.Path, Home: host.Home, Command: launcher.Command})
	k.ws = &apply.Workspace{Store: s, Config: folder, Dir: loc.Workspace, Entry: opts.Entry, Bundled: bundled, Build: opts.Build, Tools: k.tools, GitEnv: host.Allowed, Releases: opts.Releases, Rules: opts.Rules, Serve: opts.Serve, Owner: owner}
	k.ws.AlwaysOn = func() bool { return opts.Service || NewService(loc.ID, ServiceOptions{}).Installed() }
	in, project, err := k.load(ctx)
	if err != nil {
		return err
	}
	k.plugins = plugin.NewManager(plugin.ManagerOptions{
		Launcher: launcher, Capabilities: capabilities(opts.Serve),
		Store: s, Kernel: opts.Version, Project: project, Lookup: k.lookup, Replaced: k.makeWay,
		Handler: jsonrpc.HandlerFunc(func(ctx context.Context, method string, params jsontext.Value) (any, error) {
			return k.invoker.Handle(ctx, method, params)
		}),
		Logger: opts.Logger, ShutdownGrace: opts.ShutdownGrace,
		HealthInterval: opts.HealthInterval, HealthTimeout: opts.HealthTimeout, IdleTimeout: opts.PluginIdle,
	})
	secrets := secret.New(secret.Options{Store: s, Dir: loc.Dir, Keyring: opts.Keyring, Logger: opts.Logger})
	k.secrets = secrets
	followed := run.NewFollowed(nil)
	k.invoker = run.NewInvoker(run.InvokerOptions{
		Store: s, Plugins: k.plugins, Workspace: loc.Workspace, Secrets: secrets, Env: k.env, Serve: opts.Serve,
		OutsideRun: k.outputsChanged, Submit: func(name string) { k.executor.Submit(name) },
		Privilege: k.privilege(cfg), Tools: k.tools, Follow: followed.Add, FirstReconcile: opts.FirstReconcile,
	})
	k.ws.Validate, k.ws.Stored = k.invoker.Validate, k.install
	k.executor = run.NewExecutor(run.ExecutorOptions{
		Store: s, Invoker: k.invoker, Env: k.env, Settle: k.settle, Logger: opts.Logger, Followed: followed,
	})
	k.api = &api.Server{
		Store: s, Workspace: k.ws, Executor: k.executor, Owner: owner,
		Installed: k.current, Install: k.Applied, Reload: k.reload,
		Secrets: secrets, Passwords: k.invoker.Passwords(), Validate: k.invoker.Validate, Followed: followed,
		Reconciled: k.invoker.AwaitReconciled,
		Serve:      opts.Serve, OpenMethods: []string{MethodStatus},
	}
	return k.recoverAndServe(ctx, in)
}

// load returns what the store has installed, with the name of its Project, or nil when
// there is nothing, or nothing that the files of the workspace still give.
func (k *Kernel) load(ctx context.Context) (in *apply.Installed, project string, err error) {
	in, err = k.ws.Installed(ctx)
	if nie, ok := errors.AsType[*apply.NotInstalledError](err); ok {
		k.setNotLoaded(nie)
		k.opts.Logger.WarnContext(ctx, "nothing installed", "reason", nie.Message, "err", nie.Cause)
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	return in, in.Project.Name, nil
}

// ErrReplaced reports a kernel that stopped for another up1x to go on, whose program
// took the place of its own.
var ErrReplaced = errors.New("the up1x program was replaced by another version; the kernel stopped for one of that version to go on")

// makeWay makes the kernel stop once no Run is Running, as its program is that of
// another up1x now.
func (k *Kernel) makeWay() {
	k.mu.Lock()
	told := k.replaced
	k.replaced = true
	k.mu.Unlock()
	if !told {
		k.opts.Logger.InfoContext(context.Background(), "stopping once no Run is Running, as the up1x program is of another version now")
	}
	k.executor.Drain()
}

// capabilities returns what the kernel announces to plugins: that of a server
// takes requests for webhooks.
func capabilities(serve bool) plugin.Capabilities {
	if !serve {
		return nil
	}
	return plugin.Capabilities{plugin.CapabilityWebhook: struct{}{}}
}

// ErrServerStore refuses a local kernel the store of a server.
var ErrServerStore = errors.New("up1x serve opened the store of this workspace, and a local kernel, which judges no rights, never does after that: " +
	"run up1x serve, or reach the server with --context")

// openStore opens the store at loc for the kernel of a server, with serve, or a
// local one.
func openStore(ctx context.Context, loc *storeloc.Location, serve bool) (*store.Store, error) {
	s, err := store.Open(ctx, loc.Database(), store.Options{Workspace: loc.Workspace})
	if err != nil {
		return nil, sayRemake(loc, err)
	}
	// The store is bound before anything else reads or writes it, so a
	// copied workspace never runs on the store of the original.
	if err = loc.Bind(ctx, s); err == nil {
		err = claim(ctx, s, serve)
	}
	if err != nil {
		return nil, errors.Join(err, s.Close())
	}
	return s, nil
}

// sayRemake adds to err, of opening the store of the workspace at loc, how to go on when
// another up1x wrote that store.
func sayRemake(loc *storeloc.Location, err error) error {
	if _, ok := errors.AsType[*store.SchemaVersionError](err); !ok {
		return err
	}
	return fmt.Errorf("%w; to give up its Runs, logs and values of Secrets for a new store, run up1x workspace remove --force in %s, then up1x apply; "+
		"to keep them, install the up1x that wrote it again", err, loc.Workspace)
}

// claim marks s as the store of a server, for one, and refuses it to a local
// kernel once it is.
func claim(ctx context.Context, s *store.Store, serve bool) error {
	marked, err := s.OfServer(ctx)
	switch {
	case err != nil:
		return err
	case serve && !marked:
		return s.MarkServer(ctx)
	case !serve && marked:
		return ErrServerStore
	}
	return nil
}

// rootSettings returns, in a kernel that runs as root, the runAs of cfg,
// once it has checked that only root may change the up1x program and put
// its real path in opts, as every plugin program starts through it, as
// root, before it drops root. Elsewhere it returns "" and changes nothing.
func rootSettings(ctx context.Context, opts *Options, cfg *userconfig.Config) (runAs string, err error) {
	if os.Getuid() != 0 {
		return "", nil
	}
	if opts.Program != "" {
		p, err := plugin.RootOnlyProgram(opts.Program)
		if err != nil {
			return "", fmt.Errorf("the kernel runs as root, and so does up1x to start each plugin, yet someone other than root may change it: %w; "+
				"install up1x in a folder that root owns and that only root may change, with every folder above it, such as /usr/bin or /opt/up1x/bin", err)
		}
		opts.Program = p
	}
	runAs = cfg.RunAsUser()
	opts.Logger.WarnContext(ctx, "the kernel runs as root; plugins and actions with privilege user run as runAs", "runAs", runAs)
	return runAs, nil
}

// privilege returns the settings the kernel handles the passwords of
// privileges with: the Project installed now, and nopasswd from the
// configuration of the user.
func (k *Kernel) privilege(cfg *userconfig.Config) func() run.PrivilegeSettings {
	for _, w := range cfg.Warnings {
		k.opts.Logger.Warn("user configuration", "warning", w)
	}
	nopasswd := cfg.SudoNopasswd
	local := userconfig.LocalPlaces()
	// A kernel that runs as root raises privileges on this machine without
	// sudo, so no password is ever asked for here. local and host/local are
	// both this machine, so naming one names the other.
	if os.Getuid() == 0 || slices.ContainsFunc(nopasswd, func(p string) bool { return slices.Contains(local, p) }) {
		nopasswd = append(slices.Clone(nopasswd), local...)
	}
	return func() run.PrivilegeSettings {
		ps := run.PrivilegeSettings{Owner: k.owner, Cache: kinds.DefaultPrivilegeCache, Nopasswd: nopasswd}
		if k.opts.Serve {
			ps.Owner = ""
		}
		if in := k.installed.Load(); in != nil {
			ps.Project, ps.Cache = in.Project.Name, in.PrivilegeCache
		}
		if k.opts.Serve {
			// What one person types never serves the Run of another.
			ps.Cache = 0
		}
		return ps
	}
}

// notReady names the objects whose condition Ready is False, such as a
// Host whose probe failed, with why.
func (k *Kernel) notReady(ctx context.Context) ([]NotReady, error) {
	var out []NotReady
	err := k.store.Tx(ctx, func(tx *store.Tx) error {
		opts := store.ListOptions{}
		for {
			page, err := tx.List(ctx, opts)
			if err != nil {
				return err
			}
			for _, rec := range page.Items {
				conds, _ := rec.Object.Status["conditions"].([]any)
				for _, c := range conds {
					m, _ := c.(map[string]any)
					if m["type"] == "Ready" && m["status"] == "False" {
						reason, _ := m["reason"].(string)
						msg, _ := m["message"].(string)
						out = append(out, NotReady{Object: strings.ToLower(rec.Object.Kind) + "/" + rec.Object.Metadata.Name, Reason: reason, Message: msg})
					}
				}
			}
			if page.Continue == "" {
				return nil
			}
			opts.Continue = page.Continue
		}
	})
	if err != nil {
		return nil, fmt.Errorf("list objects that are not ready: %w", err)
	}
	return out, nil
}

// recoverAndServe recovers what the previous kernel left, before a client, a
// controller or a source can start a plugin, and then serves.
func (k *Kernel) recoverAndServe(ctx context.Context, in *apply.Installed) error {
	if in != nil {
		k.install(in)
	}
	if err := k.executor.Recover(ctx); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	if err := k.serve(ctx); err != nil || ctx.Err() != nil {
		return err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.replaced {
		return ErrReplaced
	}
	return nil
}

// serve runs the Executor and the socket until the kernel stops.
func (k *Kernel) serve(ctx context.Context) error {
	sock, err := SocketPath(k.loc.ID)
	if err != nil {
		return err
	}
	// The lock is held, so a socket left there is from a kernel of this
	// store that did not stop cleanly.
	if err := os.Remove(sock); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove the old socket: %w", err)
	}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "unix", sock)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", sock, err)
	}
	defer func() { _ = os.Remove(sock) }()

	runCtx, cancelRun := context.WithCancel(context.WithoutCancel(ctx))
	executorDone := make(chan error, 1)
	go func() {
		executorDone <- k.executor.Run(runCtx)
		// It has drained, or failed: without it the kernel can do nothing.
		k.halt()
	}()

	// end stops all that runs. The plugins go first, as an invoke of the Executor
	// waits for one of them to answer or end.
	end := func() error {
		cancelRun()
		k.plugins.Stop(context.WithoutCancel(ctx))
		return <-executorDone
	}

	eventsDone := make(chan struct{})
	go func() {
		defer close(eventsDone)
		events.Record(runCtx, k.store, time.Now, k.opts.Logger)
	}()
	defer func() { <-eventsDone }()

	info := Info{Socket: sock, PID: os.Getpid(), Version: k.opts.Version, Server: k.opts.Serve}
	if k.netLn != nil {
		info.Address = k.netLn.Addr().String()
	}
	if err := writeInfo(k.loc.Dir, info); err != nil {
		_ = ln.Close()
		return errors.Join(err, end())
	}
	defer func() { _ = os.Remove(filepath.Join(k.loc.Dir, InfoFile)) }()
	// Sources and controllers run only while the kernel does; they never
	// keep it alive. Nor do the checks of the plugins.
	loopsDone := make(chan struct{})
	go func() {
		defer close(loopsDone)
		var loops sync.WaitGroup
		loops.Go(func() { k.plugins.Run(runCtx, k.opts.Tick) })
		loops.Go(func() { k.invoker.KeepSources(runCtx, run.DefaultSourcesEvery, k.opts.Logger) })
		loops.Go(func() { k.invoker.KeepControllers(runCtx, run.DefaultSourcesEvery, k.opts.Logger) })
		loops.Wait()
	}()
	// The idle time counts from when clients can reach the kernel.
	k.mu.Lock()
	k.lastSeen = time.Now()
	k.mu.Unlock()

	var conns sync.WaitGroup
	connCtx, cancelConns := context.WithCancel(context.WithoutCancel(ctx))
	accepting := k.accept(connCtx, ln, &conns)
	if k.netLn != nil {
		k.opts.Logger.InfoContext(ctx, "serving", "address", info.Address, "tls", k.opts.Listen.CertFile != "", "workspace", k.loc.Workspace)
		conns.Go(func() { k.serveNetwork(connCtx, k.netLn) })
	}

	k.watch(ctx)
	// Whatever stops the kernel, a Run that started now would be cut off.
	k.executor.Drain()
	_ = ln.Close()
	// No connection is added once the accept loop has returned.
	<-accepting
	cancelConns()
	conns.Wait()
	err = end()
	<-loopsDone
	return err
}

// accept serves, in conns, each connection that comes in on the socket ln until
// that closes, and then closes the channel it returns.
func (k *Kernel) accept(ctx context.Context, ln net.Listener, conns *sync.WaitGroup) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			conns.Go(func() { k.serveConn(ctx, c) })
		}
	}()
	return done
}

// hostEnv records the environment of the user for plugins with the
// host-env permission, with the values the install of a kernel service
// kept.
func (k *Kernel) hostEnv(ctx context.Context, allow []string) (plugin.HostEnv, error) {
	var kept map[string]string
	if k.opts.Service {
		var err error
		if kept, err = readServiceEnv(k.loc.Dir); err != nil {
			return plugin.HostEnv{}, err
		}
	}
	host, loginShell := hostEnv(ctx, allow, kept)
	k.host = loginShell
	if !loginShell {
		k.opts.Logger.WarnContext(ctx, "the PATH of the login shell could not be read; plugins get the PATH of the kernel")
	}
	return host, nil
}

// watch returns once ctx ends, or the Executor has drained, as it is told to when
// the kernel has been idle for its limit or a client asks it to stop: no Run is
// Running then. The end of ctx asks a server the same: whoever stops it may not
// know of the Runs of others.
func (k *Kernel) watch(ctx context.Context) {
	ended := ctx.Done()
	if k.opts.Serve {
		ctx = context.WithoutCancel(ctx)
	}
	t := time.NewTicker(k.opts.Tick)
	defer t.Stop()
	k.summaryRV = -1
	k.keepSummary(ctx)
	// What changed in the last tick before the kernel stops is kept too.
	defer k.keepSummary(context.WithoutCancel(ctx))
	for {
		select {
		case <-ended:
			if !k.opts.Serve {
				return
			}
			ended = nil
			k.opts.Logger.InfoContext(ctx, "stopping once no Run is Running")
			k.executor.Drain()
		case <-k.stop:
			return
		case <-t.C:
		}
		k.keepSummary(ctx)
		if k.opts.Service && !k.executor.Draining() {
			// It would go on with what the folder declared, also for another workspace that
			// takes its place.
			if _, err := os.Stat(k.loc.Workspace); errors.Is(err, os.ErrNotExist) {
				k.opts.Logger.ErrorContext(ctx, serviceGone, "err", err)
				k.executor.Drain()
			}
		}
		now := time.Now()
		k.mu.Lock()
		if k.clients > 0 || k.executor.Busy() {
			k.lastSeen = now
		}
		idle := now.Sub(k.lastSeen)
		k.mu.Unlock()
		if !k.executor.Draining() && !k.opts.Service && !k.opts.Serve && idle >= k.opts.Idle {
			k.opts.Logger.InfoContext(ctx, "stopping after idle", "idle", idle)
			k.executor.Drain()
		}
	}
}

func (k *Kernel) serveConn(ctx context.Context, c net.Conn) {
	defer k.client()()
	conn, err := k.api.Accept(c, k.owner, jsonrpc.HandlerFunc(k.handle), jsonrpc.Options{Logger: k.opts.Logger})
	if err != nil {
		k.opts.Logger.WarnContext(ctx, "connection refused", "err", err)
		_ = c.Close()
		return
	}
	if err := conn.Serve(ctx); err != nil {
		k.opts.Logger.DebugContext(ctx, "client connection ended", "err", err)
	}
}

func (k *Kernel) handle(ctx context.Context, method string, params jsontext.Value) (any, error) {
	switch method {
	case MethodCreateToken, MethodTokens, MethodRevokeToken:
		return k.manageTokens(ctx, method, params)
	case MethodStatus:
		if c, ok := api.CallerOf(ctx); ok {
			if owner, err := k.api.IsOwner(ctx, c); err != nil || !owner {
				return Status{Version: k.opts.Version, Server: k.opts.Serve, LoginShell: true}, err
			}
		}
		var p StatusParams
		if len(params) > 0 {
			if err := value.Unmarshal(params, &p); err != nil {
				return nil, jsonrpc.NewError(jsonrpc.CodeInvalidParams, "InvalidParams", err.Error())
			}
		}
		if p.Reconciled {
			if err := k.api.Load(ctx); err != nil {
				return nil, err
			}
			k.invoker.AwaitReconciled(ctx, "", "")
		}
		short, err := k.secrets.ShortValues(ctx)
		if err != nil {
			return nil, err
		}
		notReady, err := k.notReady(ctx)
		if err != nil {
			return nil, err
		}
		k.mu.Lock()
		defer k.mu.Unlock()
		return Status{
			Version: k.opts.Version, PID: os.Getpid(), Workspace: k.loc.Workspace,
			NotLoaded: k.notLoaded, LoginShell: k.host, ShortSecrets: short, NotReady: notReady,
			Service: k.opts.Service, Server: k.opts.Serve,
		}, nil
	case MethodToolProblems:
		return k.toolProblems(ctx)
	case MethodSecretProblems:
		return k.secretProblems(ctx)
	case MethodShutdown:
		var p ShutdownParams
		if len(params) > 0 {
			if err := value.Unmarshal(params, &p); err != nil {
				return nil, jsonrpc.NewError(jsonrpc.CodeInvalidParams, "InvalidParams", err.Error())
			}
		}
		if p.Successor != "" && p.Successor != k.opts.Version {
			k.makeWay()
			return struct{}{}, nil
		}
		k.executor.Drain()
		return struct{}{}, nil
	default:
		return nil, jsonrpc.NewError(jsonrpc.CodeMethodNotFound, "", "method "+method+" not found")
	}
}

// secretProblems lists the keys of Secrets without a value, and whether
// the store has a key that no backup holds.
func (k *Kernel) secretProblems(ctx context.Context) (SecretProblems, error) {
	var out SecretProblems
	var err error
	if out.Missing, err = k.secrets.Missing(ctx); err != nil {
		return out, err
	}
	place, err := k.store.SecretKeyPlace(ctx)
	if err != nil || place == "" {
		return out, err
	}
	backedUp, err := k.store.KeyBackedUp(ctx)
	out.KeyNotBackedUp = !backedUp
	return out, err
}

// toolProblems checks the tools of the installed Packages.
func (k *Kernel) toolProblems(ctx context.Context) (ToolProblems, error) {
	var out ToolProblems
	in := k.installed.Load()
	if in == nil {
		return out, nil
	}
	for _, p := range in.Packages {
		problems, err := k.tools.Problems(ctx, p.Spec.Tools)
		if err != nil {
			return ToolProblems{}, err
		}
		for _, e := range problems {
			out.Problems = append(out.Problems, "Package "+p.Name()+": "+e.Msg)
		}
	}
	return out, nil
}

// halt makes the kernel stop at once.
func (k *Kernel) halt() { k.stopOnce.Do(func() { close(k.stop) }) }

// Applied makes in what the kernel has installed, after an apply stored
// it, and checks the Runs that waited.
func (k *Kernel) Applied(ctx context.Context, in *apply.Installed) error {
	k.install(in)
	return k.executor.Recheck(ctx)
}

// install makes in what the kernel has installed. The plugin of a Package
// that changed or is gone is taken out of use: what calls it next gets the
// new version, and the old one stops once no Run uses it. An apply calls it while its
// transaction ends, so it must not use the store.
func (k *Kernel) install(in *apply.Installed) {
	old := k.installed.Swap(in)
	if old != nil {
		for _, p := range old.Packages {
			if p.Spec.Plugin != nil && !slices.ContainsFunc(in.Packages, func(q *packages.Package) bool {
				return q.Name() == p.Name() && q.Digest == p.Digest && q.Dir == p.Dir
			}) {
				k.plugins.Retire(p.Name())
			}
		}
	}
	k.ws.Current = in
	k.invoker.SetCatalog(in.Catalog)
	k.mu.Lock()
	k.notLoaded = ""
	k.mu.Unlock()
}

// reload installs what the store has installed, when the files of the workspace load
// by now, or notes why they do not.
func (k *Kernel) reload(ctx context.Context) error {
	in, err := k.ws.Installed(ctx)
	if nie, ok := errors.AsType[*apply.NotInstalledError](err); ok {
		k.setNotLoaded(nie)
		return nil
	}
	if err != nil {
		return err
	}
	return k.Applied(ctx, in)
}

// setNotLoaded notes why nothing is installed, with what failed, such as a Policy
// that does not load.
func (k *Kernel) setNotLoaded(nie *apply.NotInstalledError) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.notLoaded = nie.Message
	if nie.Cause != nil {
		k.notLoaded += ": " + nie.Cause.Error()
	}
}

// notLoadedError returns the error the Env gives while nothing is
// installed.
func (k *Kernel) notLoadedError() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	return fmt.Errorf("%w: %s", run.ErrWorkspaceNotLoaded, k.notLoaded)
}

func (k *Kernel) env(ctx context.Context, tx *store.Tx) (run.Env, error) {
	in := k.installed.Load()
	if in == nil {
		return run.Env{}, k.notLoadedError()
	}
	r, err := apply.NewRenderer(ctx, tx, in.Catalog, in.Project)
	if err != nil {
		return run.Env{}, err
	}
	env := r.Env(run.Env{Policies: in.Policies, Owner: k.owner, Catalog: in.Catalog})
	env.TrustAgents = !k.opts.Serve && in.Project.Profile != string(kinds.ProfileServe) && k.ws.TrustsAgents()
	if k.opts.Serve {
		if env.Rights, err = rbac.Load(ctx, tx, in.Catalog, k.owner, expr.Options{}); err != nil {
			return run.Env{}, err
		}
	}
	return env, nil
}

// current returns what the kernel has installed, or nil and why not.
func (k *Kernel) current() (*apply.Installed, error) {
	if in := k.installed.Load(); in != nil {
		return in, nil
	}
	return nil, k.notLoadedError()
}

// outputsChanged makes the Runs that the outputs of key, written by a
// plugin outside a Run, call for: the objects that refer to them render
// again.
func (k *Kernel) outputsChanged(ctx context.Context, tx *store.Tx, key object.Key) ([]string, error) {
	in := k.installed.Load()
	if in == nil {
		return nil, nil
	}
	s := &apply.Settler{Catalog: in.Catalog, Project: in.Project, Policies: in.Policies, Serve: k.opts.Serve, Owner: k.owner}
	return s.OutputsChanged(ctx, tx, key)
}

func (k *Kernel) settle(ctx context.Context, tx *store.Tx, c run.Created) ([]string, error) {
	in := k.installed.Load()
	if in == nil {
		return nil, k.notLoadedError()
	}
	s := &apply.Settler{Catalog: in.Catalog, Project: in.Project, Policies: in.Policies, Serve: k.opts.Serve, Owner: k.owner}
	return s.Settle(ctx, tx, c)
}

// lookup returns the plugin named name of what is installed.
func (k *Kernel) lookup(name string) (plugin.Spec, bool) {
	in := k.installed.Load()
	if in == nil {
		return plugin.Spec{}, false
	}
	for _, p := range in.Packages {
		if pl := p.Spec.Plugin; pl != nil && p.Name() == name {
			s := plugin.Spec{
				Name: name, Digest: p.Digest, Program: p.Program, Args: p.Args,
				Roles: pl.Roles, Permissions: pl.Permissions,
			}
			if p.Source.Kind == packages.Bundled {
				s.Program, s.Version = k.opts.Program, k.opts.Build
			} else {
				s.Dir = filepath.Dir(p.Program)
			}
			return s, true
		}
	}
	return plugin.Spec{}, false
}

// keepSummary writes the summary of the workspace into the store folder
// when the store has changed since it was last written, for up1x
// workspace list.
func (k *Kernel) keepSummary(ctx context.Context) {
	rv, err := k.store.ResourceVersion(ctx)
	installed := k.installed.Load()
	k.mu.Lock()
	why := k.notLoaded
	k.mu.Unlock()
	if err != nil || rv == k.summaryRV && installed == k.summaryOf && why == k.summaryWhy {
		return
	}
	// A failure is not tried again until the store changes, so it is
	// logged once per change rather than every tick.
	k.summaryRV, k.summaryOf, k.summaryWhy = rv, installed, why
	sum := storeloc.Summary{Workspace: k.loc.Workspace, Scope: k.store.ID(), LastActive: time.Now().UTC(), NotLoaded: why}
	if err := k.store.Tx(ctx, func(tx *store.Tx) error {
		// Also when it is not loaded, by what the latest apply stored.
		page, err := tx.List(ctx, store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Project})
		if err != nil {
			return err
		}
		for _, rec := range page.Items {
			sum.Project = rec.Object.Metadata.Name
		}
		sum.Entry, err = tx.InstalledEntry(ctx)
		return err
	}); err != nil {
		k.opts.Logger.WarnContext(ctx, "the Project of the workspace could not be read", "err", err)
		return
	}
	if sum.PendingInputs, sum.ActiveRuns, err = run.Active(ctx, k.store); err != nil {
		k.opts.Logger.WarnContext(ctx, "the summary of the workspace could not be counted", "err", err)
		return
	}
	if err := storeloc.WriteSummary(k.loc.Dir, sum); err != nil {
		k.opts.Logger.WarnContext(ctx, "the summary of the workspace could not be written", "err", err)
	}
}
