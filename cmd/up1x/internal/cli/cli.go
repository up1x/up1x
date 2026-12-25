// Package cli is the command line client of up1x: a thin client of the
// API of the kernel of a workspace, which it starts when it does not run.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/term"

	"go.yaml.in/yaml/v4"

	"github.com/up1x/up1x/cmd/up1x/internal/rules"
	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/storeloc"
	"github.com/up1x/up1x/kernel/userconfig"
	"github.com/up1x/up1x/kernel/value"
	"github.com/up1x/up1x/kernel/workspace"
)

// Exit codes of up1x.
const (
	ExitSucceeded = 0
	ExitFailed    = 1
	ExitUsage     = 2
	ExitDenied    = 3
	ExitAwaiting  = 4
	ExitUnknown   = 5
	ExitEnded     = 6 // Stale, Expired or Cancelled
)

// exitPriority orders the exit codes of a command that makes many Runs:
// the first that one of them gives is the code of the command.
var exitPriority = []int{ExitUsage, ExitFailed, ExitUnknown, ExitDenied, ExitEnded, ExitAwaiting, ExitSucceeded}

// worst returns the code of a command whose Runs gave codes.
func worst(codes []int) int {
	best := len(exitPriority) - 1
	for _, c := range codes {
		if i := slices.Index(exitPriority, c); i >= 0 && i < best {
			best = i
		}
	}
	return exitPriority[best]
}

// Env is what a command runs with.
type Env struct {
	Args    []string
	Stdin   io.Reader
	Stdout  io.Writer
	Stderr  io.Writer
	Environ []string
	// Version is the version of up1x.
	Version string
	// Commit is the commit that up1x was built from, or "" when that is not
	// known.
	Commit string
	// Program is the path of the up1x program, which starts kernels.
	Program string
	// Terminal reports whether stdin and stdout are both a terminal. Nil
	// asks the operating system.
	Terminal func() bool
	// StdinTerminal reports whether stdin is a terminal. Nil asks the
	// operating system.
	StdinTerminal func() bool
	// Keyring is where a kernel started with up1x kernel keeps the key of
	// its store. Nil means the keyring of the system.
	Keyring secret.Keyring
	// ReadHidden reads a line from the terminal without showing it. Nil
	// reads stdin with echo turned off.
	ReadHidden func() ([]byte, error)
	// Sudo returns the path of the sudo that doctor asks for the rules of the
	// user. Nil means the one of the system.
	Sudo func() (string, error)
}

func (e *Env) getenv(name string) string {
	for _, kv := range slices.Backward(e.Environ) {
		if k, v, ok := strings.Cut(kv, "="); ok && k == name {
			return v
		}
	}
	return ""
}

func (e *Env) terminal() bool {
	if e.Terminal != nil {
		return e.Terminal()
	}
	in, ok1 := e.Stdin.(*os.File)
	out, ok2 := e.Stdout.(*os.File)
	return ok1 && ok2 && term.IsTerminal(int(in.Fd())) && term.IsTerminal(int(out.Fd()))
}

func (e *Env) stdinTerminal() bool {
	if e.StdinTerminal != nil {
		return e.StdinTerminal()
	}
	in, ok := e.Stdin.(*os.File)
	return ok && term.IsTerminal(int(in.Fd()))
}

func (e *Env) readHidden() ([]byte, error) {
	if e.ReadHidden != nil {
		return e.ReadHidden()
	}
	in, ok := e.Stdin.(*os.File)
	if !ok {
		return nil, errors.New("standard input is not a terminal")
	}
	return term.ReadPassword(int(in.Fd()))
}

// usageError is a mistake in how up1x was called: exit code 2.
type usageError struct{ msg string }

func (e *usageError) Error() string { return e.msg }

func usage(format string, args ...any) error { return &usageError{msg: fmt.Sprintf(format, args...)} }

// exitError ends a command with a code, after the command has said why.
type exitError struct{ code int }

func (e *exitError) Error() string { return fmt.Sprintf("exit %d", e.code) }

// Run runs up1x with env and returns its exit code.
func Run(ctx context.Context, env *Env) int { return report(env, run(ctx, env)) }

// report tells why err, if any, ended the command, and returns its exit code.
func report(env *Env, err error) int {
	if err == nil {
		return ExitSucceeded
	}
	if ee, ok := errors.AsType[*exitError](err); ok {
		return ee.code
	}
	say(env.Stderr, "up1x: %v\n", err)
	// What the kernel tells about the error, such as the objects that keep
	// another in use, follows as YAML.
	if je, ok := errors.AsType[*jsonrpc.Error](err); ok && je.Data != nil && je.Data.Details != nil {
		if b, merr := jcs.Marshal(je.Data.Details); merr == nil {
			if v, derr := value.Decode(b); derr == nil {
				var n yaml.Node
				toNode(&n, v)
				if out, yerr := yaml.Marshal(&n); yerr == nil {
					say(env.Stderr, "%s", out)
				}
			}
		}
	}
	return errorCode(err)
}

// errorCode returns the exit code of a command that err ended.
func errorCode(err error) int {
	if _, ok := errors.AsType[*usageError](err); ok {
		return ExitUsage
	}
	if je, ok := errors.AsType[*jsonrpc.Error](err); ok {
		switch je.Code {
		case jsonrpc.CodeDenied:
			return ExitDenied
		case jsonrpc.CodeInvalidParams, jsonrpc.CodeInvalidInput, jsonrpc.CodeNotFound, jsonrpc.CodeConflict:
			return ExitUsage
		default:
		}
	}
	return ExitFailed
}

func run(ctx context.Context, env *Env) error {
	if len(env.Args) == 0 {
		return usage("usage: up1x <command> [flags]; commands: apply, get, history, revert, expand, check, explain, api-resources, schema, delete, adopt, run, logs, audit, approve, cancel, trust, lock, package, secret, store, workspace, kernel, serve, login, doctor, mcp, version")
	}
	cmd, args := env.Args[0], env.Args[1:]
	if cmd == "version" || cmd == "--version" {
		return cmdVersion(env, args)
	}
	if cmd == "kernel" {
		return daemon.Command(ctx, args, env.Version, env.Keyring, rules.Official(), env.Stdout, env.Stderr)
	}
	if cmd == "serve" {
		if len(args) > 0 && args[0] == "token" {
			return cmdServeToken(ctx, env, args[1:])
		}
		return daemon.ServeCommand(ctx, args, env.Version, env.Keyring, rules.Official(), env.Stderr)
	}
	if cmd == "login" {
		return cmdLogin(ctx, env, args)
	}
	if cmd == "workspace" {
		// The list reads the summaries in the state folder, and needs no
		// workspace and no kernel.
		return cmdWorkspace(env, args)
	}
	if cmd == "package" {
		// The author of a Package needs no workspace and no kernel.
		return cmdPackage(ctx, env, args)
	}
	commands := map[string]func(context.Context, *session, *flags) error{
		"apply": cmdApply, "get": cmdGet, "delete": cmdDelete, "adopt": cmdAdopt, "run": cmdRun, "logs": cmdLogs,
		"approve": cmdApprove, "cancel": cmdCancel, "trust": cmdTrust, "lock": cmdLock, "doctor": cmdDoctor,
		"secret": cmdSecret, "mcp": cmdMCP, "store": cmdStore,
		"history": cmdHistory, "revert": cmdRevert, "audit": cmdAudit,
		"expand": cmdExpand, "check": cmdCheck, "explain": cmdExplain, "api-resources": cmdAPIResources, "schema": cmdSchema,
	}
	fn, ok := commands[cmd]
	if !ok {
		return usage("unknown command %q", cmd)
	}
	f, err := parseFlags(cmd, args)
	if err != nil {
		return err
	}
	// relink and fork replace the pointers to the store, so they do not
	// look for one first, which would make a new one. restore looks for it
	// itself, as its folder may be missing.
	pointing := cmd == "store" && len(f.args) > 0 && slices.Contains([]string{"relink", "fork", "restore"}, f.args[0])
	s, err := open(env, f, !pointing)
	if err != nil {
		return err
	}
	defer s.close()
	if s.remote != nil && slices.Contains(localCommands, cmd) {
		return usage("%s works on this machine alone, not on the server of the context %s", cmd, s.remote.Name)
	}
	return fn(ctx, s, f)
}

// session is a command bound to its workspace.
type session struct {
	env   *Env
	entry workspace.Entry
	loc   *storeloc.Location
	cfg   *userconfig.Config
	agent bool
	// markers are the agent markers in the environment.
	markers []string
	// remote is the server that the calls go to, or nil for the kernel of the
	// workspace on this machine.
	remote *userconfig.Context
	// surface is how the calls of the session reach the kernel; empty is the
	// command line.
	surface principal.Surface

	// mu guards client and principal, as calls may come at the same time.
	mu     sync.Mutex
	client *daemon.Client
	// principal is who the kernel says the caller is, and server reports that it
	// is the kernel of a server.
	principal string
	server    bool

	// asked holds the Inputs that the command asked about or answered, and
	// shown the Runs whose approval it has shown.
	asked, shown map[string]bool
	// answered counts the answers that counted, and refused is the first
	// refusal of one that a server did not count.
	answered int
	refused  error
}

// open opens the session of the workspace, and finds its store when
// locate is set.
func open(env *Env, f *flags, locate bool) (*session, error) {
	dir := f.dir
	if dir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		dir = wd
	}
	file := f.file
	if file == "" {
		file = env.getenv(workspace.EnvFile)
	}
	cfg, err := readConfig()
	if err != nil {
		return nil, err
	}
	// Root is refused before the workspace is looked for, so that sudo up1x
	// says what to do rather than that the workspace is another user's.
	if os.Getuid() == 0 && !cfg.AllowRoot && !principal.AllowRoot(env.getenv(principal.EnvAllowRoot)) {
		return nil, principal.ErrRoot
	}
	s := &session{env: env, cfg: cfg, markers: principal.Markers(env.Environ), asked: map[string]bool{}, shown: map[string]bool{}}
	if s.remote, err = namedContext(env, f, cfg); err != nil {
		return nil, err
	}
	if s.remote == nil {
		if s.entry, err = workspace.Find(workspace.Query{Dir: dir, File: file, Global: f.global}); err != nil {
			return nil, usage("%v", err)
		}
		folder := s.entry.Dir
		if len(cfg.Workspaces) > 0 {
			// The configuration has each folder without the links to it.
			if folder, err = filepath.EvalSymlinks(folder); err != nil {
				return nil, err
			}
		}
		if name, ok := cfg.Workspaces[folder]; ok {
			if f.file != "" {
				return nil, usage("the workspace %s uses the server of the context %s, which reads its own files, so -f cannot be given", s.entry.Dir, name)
			}
			x, err := cfg.ContextNamed(name)
			if err != nil {
				return nil, err
			}
			// The server reads the entry file that it was started with.
			s.remote, s.entry = &x, workspace.Entry{}
		}
	}
	if locate && s.remote == nil {
		if s.loc, err = storeloc.Find(s.entry.Dir); err != nil {
			return nil, err
		}
	}
	s.agent = len(s.markers) > 0
	warnConfig(env, cfg)
	return s, nil
}

// readConfig reads the configuration of the user.
func readConfig() (*userconfig.Config, error) {
	dir, err := userconfig.Dir()
	if err != nil {
		return nil, err
	}
	folder, err := userconfig.Open(dir)
	if err != nil {
		return nil, err
	}
	return folder.Config()
}

// warnConfig warns of what every command tells of the configuration.
func warnConfig(env *Env, cfg *userconfig.Config) {
	if len(cfg.OfficialSources) > 0 {
		say(env.Stderr, "%s\n", msg(msgDevMode, strings.Join(cfg.OfficialSources, ", ")))
	}
	for _, w := range cfg.Warnings {
		say(env.Stderr, "warning: %s\n", w)
	}
}

func (s *session) close() {
	if s.client != nil {
		_ = s.client.Close()
	}
}

// connect returns the connection to the kernel, starting it when it does
// not run, and says hello. A connection that ended, as when another version
// of up1x replaced the kernel, is made again.
func (s *session) connect(ctx context.Context) (*daemon.Client, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.client != nil {
		select {
		case <-s.client.Done():
			_ = s.client.Close()
			s.client = nil
		default:
			return s.client, nil
		}
	}
	c, err := s.dial(ctx, nil)
	if err != nil {
		return nil, err
	}
	s.client = c
	return c, nil
}

// dial makes a connection to the kernel, on which handler gets what the kernel
// sends, and says hello.
func (s *session) dial(ctx context.Context, handler jsonrpc.Handler) (*daemon.Client, error) {
	var c *daemon.Client
	var err error
	if s.remote != nil {
		c, err = s.dialRemote(ctx, handler)
	} else {
		c, err = daemon.Connect(ctx, s.loc, daemon.ConnectOptions{
			Version: s.env.Version, Program: s.env.Program, Entry: s.entry.Name, Allow: s.cfg.EnvAllow, Handler: handler,
		})
	}
	if err != nil {
		return nil, err
	}
	if err := s.hello(ctx, c); err != nil {
		_ = c.Close()
		return nil, err
	}
	return c, nil
}

// hello says on c who the caller is.
func (s *session) hello(ctx context.Context, c *daemon.Client) error {
	surface := s.surface
	if surface == "" {
		surface = principal.CLI
	}
	var h api.Hello
	if err := c.Call(ctx, api.MethodHello, api.HelloParams{Surface: string(surface), Markers: s.markers}, &h); err != nil {
		return err
	}
	s.principal, s.server = h.Principal, h.Server
	return nil
}

// callLimit returns how long a call of method may take. The kernel bounds what
// it fetches for an apply or a trust itself, for each Package, and a client
// that gives up would end the fetch, so those get a limit out of reach.
func callLimit(method string) time.Duration {
	if method == api.MethodApplyWorkspace || method == api.MethodUpdateLock || method == api.MethodTrust {
		return 24 * time.Hour
	}
	return 10 * time.Minute
}

// call calls method of the API. What a kernel that is stopping does not take any
// more goes to the next one.
func (s *session) call(ctx context.Context, method string, params, result any) error {
	for {
		c, err := s.connect(ctx)
		if err != nil {
			return err
		}
		cctx, cancel := context.WithTimeout(ctx, callLimit(method))
		err = c.Call(cctx, method, params, result)
		cancel()
		if !s.awaitStop(ctx, c, err) {
			return err
		}
	}
}

// awaitStop waits, when err says that the kernel of c takes no more as it is
// stopping, until it has closed c, and reports whether it did in time. A server
// is not waited for: no command starts another one.
func (s *session) awaitStop(ctx context.Context, c *daemon.Client, err error) bool {
	je, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok || je.Reason() != api.ReasonStopping || s.remote != nil || c.Status.Server {
		return false
	}
	select {
	case <-c.Done():
		return true
	case <-time.After(daemon.StartTimeout):
	case <-ctx.Done():
	}
	return false
}

// interactive reports whether the command may ask the user: on a terminal,
// and never for an agent.
func (s *session) interactive() bool { return !s.agent && s.env.terminal() }

func say(w io.Writer, format string, args ...any) { _, _ = fmt.Fprintf(w, format, args...) }

func sprintf(format string, args ...any) string { return fmt.Sprintf(format, args...) }
