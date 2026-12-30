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

	"github.com/up1x/up1x/cmd/up1x/internal/steps"
	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/packages"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/storeloc"
	"github.com/up1x/up1x/kernel/sudoers"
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
	// ExitReplaced is that of a kernel service or a server that stopped for another
	// up1x to go on, whose program took the place of its own: a failure, so that the
	// service manager starts it again.
	ExitReplaced = 7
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
	// Build and Bundles are those of daemon.Options.
	Build   string
	Bundles []packages.Bundle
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

// isTerminal reports whether w, the stdout or the stderr of e, is a terminal, whatever
// the other and stdin are.
func (e *Env) isTerminal(w io.Writer) bool {
	if e.Terminal != nil {
		return e.Terminal()
	}
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

// writingTo returns e with stdout and stderr in place of its own, which is as
// much a terminal as e is.
func (e *Env) writingTo(stdout, stderr io.Writer) *Env {
	terminal := e.terminal()
	c := *e
	c.Stdout, c.Stderr, c.Terminal = stdout, stderr, func() bool { return terminal }
	return &c
}

func (e *Env) stdinTerminal() bool {
	if e.StdinTerminal != nil {
		return e.StdinTerminal()
	}
	in, ok := e.Stdin.(*os.File)
	return ok && term.IsTerminal(int(in.Fd()))
}

// errInterrupted ends a command that the user stopped while it waited for their answer.
var errInterrupted = errors.New("interrupted")

// errLater is the answer of a person who leaves a question for later, so that it still waits.
var errLater = errors.New("left for later")

// typed returns what read reads from the terminal, or errInterrupted as soon as ctx ends.
// Nothing ends a read of a terminal, so that one goes on until the program ends.
func typed[T any](ctx context.Context, read func() (T, error)) (T, error) {
	type answer struct {
		value T
		err   error
	}
	got := make(chan answer, 1)
	go func() {
		v, err := read()
		got <- answer{v, err}
	}()
	select {
	case a := <-got:
		if ctx.Err() == nil {
			return a.value, a.err
		}
	case <-ctx.Done():
	}
	var none T
	return none, errInterrupted
}

func (e *Env) readHidden(ctx context.Context) ([]byte, error) {
	if e.ReadHidden != nil {
		return typed(ctx, e.ReadHidden)
	}
	in, ok := e.Stdin.(*os.File)
	if !ok {
		return nil, errors.New("standard input is not a terminal")
	}
	fd := int(in.Fd())
	before, err := term.GetState(fd)
	if err != nil {
		return nil, err
	}
	b, err := typed(ctx, func() ([]byte, error) { return term.ReadPassword(fd) })
	if errors.Is(err, errInterrupted) {
		// ReadPassword still waits, so it does not turn echo on again. It may not even have
		// turned it off yet, and would after the Restore.
		for range 10 {
			if now, serr := term.GetState(fd); serr != nil || *now != *before {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		return nil, errors.Join(err, term.Restore(fd, before))
	}
	return b, err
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
	say(env.Stderr, "up1x: %s\n", errorText(err))
	// What the kernel tells about the error, such as the objects that keep
	// another in use, follows as YAML.
	if je, ok := errors.AsType[*jsonrpc.Error](err); ok && je.Data != nil && je.Data.Details != nil {
		if b, merr := jcs.Marshal(je.Data.Details); merr == nil {
			if v, derr := value.Decode(b); derr == nil && !tellsProblems(je.Message, v) {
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

// tellsProblems reports whether text, the message of an error, holds all that details
// tell: the problems that they list, and nothing else than what each is about.
func tellsProblems(text string, details any) bool {
	d, _ := details.(map[string]any)
	list, _ := d["problems"].([]any)
	return len(list) > 0 && !slices.ContainsFunc(list, func(p any) bool {
		m, _ := p.(map[string]any)
		msg, ok := m["message"].(string)
		return !ok || !strings.Contains(text, msg)
	})
}

// errorText returns the text of err. One of the kernel may quote an object, so
// nothing in its lines controls the terminal.
func errorText(err error) string {
	if _, ok := errors.AsType[*jsonrpc.Error](err); !ok {
		return err.Error()
	}
	return printableLines(err.Error())
}

// printableLines is sudoers.Printable of each line of text.
func printableLines(text string) string {
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		lines[i] = sudoers.Printable(l)
	}
	return strings.Join(lines, "\n")
}

// errorCode returns the exit code of a command that err ended.
func errorCode(err error) int {
	if _, ok := errors.AsType[*usageError](err); ok {
		return ExitUsage
	}
	if errors.Is(err, daemon.ErrReplaced) {
		return ExitReplaced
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

// session is a command bound to its workspace.
type session struct {
	env   *Env
	entry workspace.Entry
	loc   *storeloc.Location
	cfg   *userconfig.Config
	agent bool
	// styled reports that what goes to standard output may hold escapes, and
	// screen is set while the command tells there how Runs go.
	styled bool
	screen *screen
	// program is where the standard output of a Run goes while up1x run waits for
	// it, and nil in any other command.
	program io.Writer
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
	// notLoaded is why the kernel has nothing installed, as it said when it last told
	// its kinds.
	notLoaded string

	// typed are the objects that the arguments of the command name.
	typed []api.Ref

	// asked holds the Inputs that the command asked about or answered, and
	// shown the Runs whose approval it has shown.
	asked, shown map[string]bool
	// confirmed are the Runs that the person approved at once, with the yes to a
	// delete, by name.
	confirmed map[string]confirmedRun
	// answered counts the answers that counted, and refused is the first
	// refusal of one that a server did not count.
	answered int
	refused  error
	// postponed are the Runs of which the person left a question for later.
	postponed map[string]bool

	// ended gives the steps of the Runs waited for once they ended, and passed is how far
	// the logs of these had come before the command asked anything.
	ended  steps.Ended
	passed map[string]int64
	// tellsSteps makes the command tell how each step ended, as up1x run does, also when it
	// waits for many Runs.
	tellsSteps bool
	// follows is set while up1x approve waits for a step whose whole it waits for next, and
	// failed is that step, or the one below it, that failed.
	follows bool
	failed  *runObject

	// patience is how long a call goes on while the kernel is away. It is zero until the
	// command waits for a Run, as a call before that is not made twice.
	patience time.Duration
	// missed is when the kernel was first missed, zero while it answers, and told is set
	// once the user knows of it.
	missed time.Time
	told   bool
	// unsure holds the answers of which it is not known whether they count, as the kernel
	// went away, by the Input and the version of it that they are to.
	unsure map[api.AnswerParams]string
}

// begin returns a session without a workspace yet, whose remote is the server that --context
// or the environment names, if any.
func begin(env *Env, f *flags) (*session, error) {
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
	s.agent = len(s.markers) > 0
	s.styled = f.output == "" && env.styles(s.agent)
	s.remote, err = namedContext(env, f, cfg)
	return s, err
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
	if file == "" && !f.global && f.project == "" {
		file = env.getenv(workspace.EnvFile)
	}
	s, err := begin(env, f)
	if err != nil {
		return nil, err
	}
	cfg := s.cfg
	if s.remote == nil {
		if s.entry, err = workspace.Find(workspace.Query{Dir: dir, File: file, Global: f.global, Project: f.project}); err != nil {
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
	warnConfig(env, cfg)
	return s, nil
}

// userFolder returns the up1x folder of the user.
func userFolder() (*userconfig.Folder, error) {
	dir, err := userconfig.Dir()
	if err != nil {
		return nil, err
	}
	return userconfig.Open(dir)
}

// readConfig reads the configuration of the user.
func readConfig() (*userconfig.Config, error) {
	folder, err := userFolder()
	if err != nil {
		return nil, err
	}
	return folder.Config()
}

// warnConfig warns of what every command tells of the configuration.
func warnConfig(env *Env, cfg *userconfig.Config) {
	if len(cfg.OfficialSources) > 0 {
		say(env.Stderr, "warning: %s\n", msg(msgDevMode, strings.Join(cfg.OfficialSources, ", ")))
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
			// The command waits for Runs: the kernel it had went away, perhaps for a newer up1x.
			AnyVersion: s.patience != 0,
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

// call calls method of the API. Once the command waits for a Run, what a kernel that went
// away did not answer goes to the next one: a local kernel starts as the call is made
// again, once, and a server has the patience of s to come back.
func (s *session) call(ctx context.Context, method string, params, result any) error {
	for {
		again := !s.missed.IsZero()
		err := s.callOnce(ctx, method, params, result)
		// The error of a try says more than one of a try that has no time left.
		if s.missed.IsZero() || again && s.remote == nil || sleep(ctx, pollInterval) != nil || time.Since(s.missed) >= s.patience {
			return err
		}
	}
}

// callOnce is call that is not made again once a kernel went away. While a server is
// missed, the patience of s bounds all of it, the connection included.
func (s *session) callOnce(ctx context.Context, method string, params, result any) error {
	if s.patience == 0 {
		return s.send(ctx, method, params, result)
	}
	if s.missed.IsZero() && s.client != nil {
		select {
		case <-s.client.Done():
			s.missed = time.Now()
		default:
		}
	}
	bounded := ctx
	if s.remote != nil && !s.missed.IsZero() {
		var cancel context.CancelFunc
		bounded, cancel = context.WithDeadline(ctx, s.missed.Add(s.patience))
		defer cancel()
	}
	err := s.send(bounded, method, params, result)
	if ctx.Err() != nil {
		return err // The user ended the command.
	}
	if !s.away(err) {
		s.missed, s.told = time.Time{}, false
		return err
	}
	if s.missed.IsZero() {
		s.missed = time.Now()
	}
	if s.remote != nil && !s.told {
		say(s.env.Stderr, "%s\n", msg(msgServerGone, s.remote.Name, s.remote.URL, s.patience))
		s.told = true
	}
	return err
}

// away reports whether err says that the kernel went away before it answered a call, or
// that a server is not there: no answer came, and not that the kernel refused.
func (s *session) away(err error) bool {
	if je, ok := errors.AsType[*jsonrpc.Error](err); ok {
		// What a kernel that stops was still answering ends as a timeout.
		return je.Code == jsonrpc.CodeTimeout || s.remote != nil && je.Reason() == api.ReasonStopping
	}
	_, ok := errors.AsType[*daemon.AwayError](err)
	return ok || errors.Is(err, jsonrpc.ErrClosed)
}

// send makes one call of method. What a kernel that is stopping does not take any more
// goes to the next one.
func (s *session) send(ctx context.Context, method string, params, result any) error {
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
