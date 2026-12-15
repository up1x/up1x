package main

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
	"sync"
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
		self, err := os.Executable()
		if err != nil {
			return nil, fmt.Errorf("find own program: %w", err)
		}
		name, args = self, append([]string{noNewPrivsCommand, "--"}, p.argv...)
	}
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // the program the Run names, without a shell
	cmd.Dir = p.dir
	cmd.Env = withEnv(os.Environ(), p.env)
	cmd.Stdin = strings.NewReader(p.stdin)
	// The program and its children are stopped together.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, &sdk.Error{Code: sdk.CodeInvalidInput, Reason: "StartFailed", Message: "start " + p.argv[0] + ": " + err.Error()}
	}
	var wg sync.WaitGroup
	wg.Go(func() { forward(r, "stdout", stdout) })
	wg.Go(func() { forward(r, "stderr", stderr) })
	wg.Wait()
	err = cmd.Wait()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	code := 0
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		code = exitErr.ExitCode()
	} else if err != nil {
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
	argv := append([]string{programPath(p.argv[0], p.dir)}, p.argv[1:]...)
	code, err := sdk.Sudo(ctx, r, sdk.SudoCommand{Argv: argv, Dir: p.dir, Env: env, Stdin: p.stdin})
	if err != nil {
		return nil, err
	}
	return exited(p, code)
}

// programPath returns the absolute path of the program name, found in the
// PATH of the user, or under dir when name is a relative path. A program
// that is not in the PATH of the user, such as one of /usr/sbin, keeps its
// name: sudo looks for it in its own PATH. A plugin that runs as root keeps
// the name too, which the SDK looks for as sudo would, never in the PATH of
// the user.
func programPath(name, dir string) string {
	if strings.ContainsRune(name, filepath.Separator) {
		if filepath.IsAbs(name) {
			return name
		}
		return filepath.Join(dir, name)
	}
	if os.Geteuid() == 0 {
		return name
	}
	path, err := exec.LookPath(name)
	if err != nil || !filepath.IsAbs(path) {
		return name
	}
	return path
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

// forward sends what r reads to the log of the Run, as it comes.
func forward(req *sdk.Request, stream string, r io.Reader) {
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			_ = req.Log(stream, string(buf[:n]))
		}
		if err != nil {
			return
		}
	}
}
