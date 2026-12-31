package exec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/up1x/up1x/sdk"
)

// program is a program to run.
type program struct {
	argv []string
	dir  string
	// env are the variables added to those of the user.
	env   map[string]string
	stdin string
	// stdout, when set, takes what the program writes on standard output, in place of
	// the log.
	stdout *captured
}

// maxCaptured is the most that captured keeps, 1 MiB.
const maxCaptured = 1 << 20

// captured keeps the start of what a program writes, however much that is.
type captured struct {
	b []byte
	// more reports that the program wrote more than b holds.
	more bool
}

func (c *captured) Write(b []byte) (int, error) {
	n := min(len(b), maxCaptured-len(c.b))
	c.b = append(c.b, b[:n]...)
	c.more = c.more || n < len(b)
	return len(b), nil
}

// runOn runs p for the Run r on the remote Host h, or on this machine without one. A
// program that comes from an agent is marked last, so that up1x knows it for one whatever
// the spec sets. The name of a variable of the spec may hold a =, which ends it.
func runOn(ctx context.Context, r *sdk.Request, h *remote, p program) (*sdk.Result, error) {
	if r.FromAgent {
		maps.DeleteFunc(p.env, func(k, _ string) bool { return strings.HasPrefix(k, sdk.AgentEnv+"=") })
		p.env[sdk.AgentEnv] = "1"
	}
	if h != nil {
		return executeRemote(ctx, r, h, p)
	}
	return execute(ctx, r, p)
}

// refusedMark reports whether err says that what raises the privileges of a program takes
// no variables, when env holds none but the mark of an agent. Nothing ran then, and it runs
// again without the mark, rather than never under such a rule: as root it could take the
// mark off by itself, and a person let it run as root.
func refusedMark(err error, env map[string]string) bool {
	e, ok := errors.AsType[*sdk.Error](err)
	_, marked := env[sdk.AgentEnv]
	return ok && e.Reason == sdk.ReasonSudoEnvDenied && marked && len(env) == 1
}

// execute runs p for the Run r: its output goes to the log of the Run, and
// an exit code other than 0 fails the Run with the reason ExitCode. An
// action with privilege root runs p as root, through sudo.
func execute(ctx context.Context, r *sdk.Request, p program) (*sdk.Result, error) {
	if r.Traits.Privilege == "root" {
		return executeRoot(ctx, r, p)
	}
	name, args := p.argv[0], p.argv[1:]
	if noNewPrivsSupported {
		// Not its path, which is that of another up1x, or of nothing, once up1x was updated.
		name, args = "/proc/self/exe", slices.Concat(ownArgs, []string{noNewPrivsCommand, "--"}, p.argv)
	}
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // the program the Run names, without a shell
	cmd.Dir = p.dir
	cmd.Env = withEnv(os.Environ(), p.env)
	cmd.Stdin = strings.NewReader(p.stdin)
	// The program and its children are stopped together.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	// A process that the program left behind may hold its output open for good.
	cmd.WaitDelay = time.Second
	stdout, stderr := &output{req: r, stream: "stdout", to: p.stdout}, &output{req: r, stream: "stderr"}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := cmd.Start(); err != nil {
		return nil, &sdk.Error{Code: sdk.CodeInvalidInput, Reason: "StartFailed", Message: "start " + p.argv[0] + ": " + err.Error()}
	}
	err := cmd.Wait()
	left := stdout.cut || stderr.cut
	if left {
		_ = r.Log("stderr", "up1x: a process that "+p.argv[0]+" started still runs; what it writes from now on is not in this log, and may end it, so send its output to a file\n")
	}
	// One that succeeded just before it was to be stopped has done its work.
	if ctx.Err() != nil && !cmd.ProcessState.Success() {
		if left {
			// It was not killed with the program, such as one in a process group of its own.
			return nil, ctx.Err()
		}
		return nil, sdk.Ended(ctx)
	}
	code := 0
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		code = exitErr.ExitCode()
	} else if err != nil && !errors.Is(err, exec.ErrWaitDelay) && ctx.Err() == nil {
		return nil, fmt.Errorf("run %s: %w", p.argv[0], err)
	}
	return exited(p, code)
}

// exited returns the result of the program p that exited with code.
func exited(p program, code int) (*sdk.Result, error) {
	if code != 0 {
		return nil, &sdk.Error{
			Code: sdk.CodeInternalError, Reason: "ExitCode",
			Message: fmt.Sprintf("%s exited with exit code %d", p.argv[0], code),
			Details: map[string]any{"exitCode": json.Number(fmt.Sprint(code))},
		}
	}
	return &sdk.Result{Outputs: map[string]any{"exitCode": json.Number("0")}}, nil
}

// executeRoot runs p as root.
func executeRoot(ctx context.Context, r *sdk.Request, p program) (*sdk.Result, error) {
	env := forwarded(os.Environ())
	maps.Copy(env, p.env)
	path, err := programPath(p.argv[0], p.dir)
	if err != nil {
		return nil, err
	}
	cmd := sdk.SudoCommand{Argv: append([]string{path}, p.argv[1:]...), Dir: p.dir, Env: env, Stdin: p.stdin}
	if p.stdout != nil {
		cmd.Stdout = p.stdout
	}
	code, err := sdk.Sudo(ctx, r, cmd)
	if refusedMark(err, env) {
		cmd.Env = nil
		code, err = sdk.Sudo(ctx, r, cmd)
	}
	if err != nil {
		return nil, err
	}
	return exited(p, code)
}

// programPath returns the absolute path of the program name that runs as
// root, or under dir when name is a relative path. A name without a path is
// looked for in the PATH of the user, in its order, passing over each file
// of that name that the user can change, as sdk.CheckProgram says, since the
// user's own programs could have put it there: what runs as root would be
// theirs. One that is not in the PATH of the user, such as one of
// /usr/sbin, keeps its name: sudo looks for it in its own PATH. When each
// one found was passed over, the Run fails with StartFailed, which says why
// for each. A plugin that runs as root keeps the name too, which the SDK
// looks for as sudo would, never in the PATH of the user.
func programPath(name, dir string) (string, error) {
	if strings.ContainsRune(name, filepath.Separator) {
		if filepath.IsAbs(name) {
			return name, nil
		}
		return filepath.Join(dir, name), nil
	}
	if os.Geteuid() == 0 {
		return name, nil
	}
	var passed []string
	for _, d := range filepath.SplitList(os.Getenv("PATH")) {
		p := filepath.Join(d, name)
		if !filepath.IsAbs(p) {
			continue
		}
		if _, err := os.Lstat(p); err != nil { //nolint:gosec // only tells whether PATH has one of that name
			continue
		}
		err := sdk.CheckProgram(p)
		if err == nil {
			return p, nil
		}
		passed = append(passed, p+" ("+err.Error()+")")
	}
	if len(passed) == 0 {
		return name, nil
	}
	return "", &sdk.Error{
		Code: sdk.CodeInvalidInput, Reason: sdk.ReasonStartFailed,
		Message: name + " is in the PATH of the user only where the user can change what would run as root: " + strings.Join(passed, "; ") +
			"; write the absolute path of the program, or install it in a folder that only root can change",
	}
}

// ownEnv are the variables that every plugin with the permission host-env
// gets. A program that runs as root has them as the policy of sudo says.
var ownEnv = []string{"HOME", "LANG", "PATH", "TMPDIR", "USER"}

// forwarded returns the variables of env, the environment of the plugin,
// that env.allow in the configuration of the user names.
func forwarded(env []string) map[string]string {
	out := map[string]string{}
	for _, kv := range env {
		name, v, _ := strings.Cut(kv, "=")
		if name != "" && !slices.Contains(ownEnv, name) {
			out[name] = v
		}
	}
	return out
}

// output sends what a program writes to the log of its Run, as it comes, or to to when
// that is set.
type output struct {
	req    *sdk.Request
	stream string
	to     *captured
	// cut reports that a process still held the output when it was closed.
	cut bool
}

func (o *output) Write(b []byte) (int, error) {
	if o.to != nil {
		return o.to.Write(b)
	}
	_ = o.req.Log(o.stream, string(b))
	return len(b), nil
}

// ReadFrom is how exec.Cmd copies the output. It alone sees that the output was closed
// before its end: Cmd.Wait does not say so of a program that failed.
func (o *output) ReadFrom(r io.Reader) (int64, error) {
	n, err := io.Copy(struct{ io.Writer }{o}, r)
	o.cut = errors.Is(err, os.ErrClosed)
	return n, err
}
