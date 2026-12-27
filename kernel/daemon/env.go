package daemon

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/userconfig"
)

// LoginShellTimeout bounds reading the PATH of the user's login shell.
const LoginShellTimeout = 5 * time.Second

// baseEnv are the variables that a command passes on to the kernel it
// starts, whatever env.allow says: those that locate the user and the
// user's folders, PATH, which the kernel uses only when the login shell
// cannot give one, and the leave to run as root. Of the folders of XDG, up1x
// itself reads only the runtime one; the login shell and git read the others.
var baseEnv = []string{
	"HOME", "USER", "LOGNAME", "SHELL", "LANG", "PATH", "TMPDIR", userconfig.EnvHome,
	"XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "XDG_RUNTIME_DIR",
	principal.EnvAllowRoot,
}

// KernelEnv returns the environment a command starts the kernel with:
// from environ, the base variables and those that allow names.
func KernelEnv(environ, allow []string) []string {
	var out []string
	for _, kv := range environ {
		name, _, ok := strings.Cut(kv, "=")
		if ok && (slices.Contains(baseEnv, name) || slices.Contains(allow, name)) {
			out = append(out, kv)
		}
	}
	return out
}

// LoginPath returns the PATH of the login shell of the user, $SHELL, run as
// $SHELL -l -c 'printf %s "$PATH"' within LoginShellTimeout. What the
// shell's profile prints before is dropped: the PATH is the text after the
// last line end. ok is false when the shell is not set, fails, or prints
// no PATH.
func LoginPath(ctx context.Context) (path string, ok bool) {
	shell := os.Getenv("SHELL")
	if !filepath.IsAbs(shell) {
		return "", false
	}
	ctx, cancel := context.WithTimeout(ctx, LoginShellTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, shell, "-l", "-c", `printf %s "$PATH"`) //nolint:gosec // the user's own shell
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return "", false
	}
	if i := bytes.LastIndexByte(out, '\n'); i >= 0 {
		out = out[i+1:]
	}
	path = strings.TrimSpace(string(out))
	return path, path != ""
}

// hostEnv returns the environment of the user that the kernel records for
// plugins with the host-env permission: from its own environment, and the
// PATH of the login shell, or its own PATH when that fails. The leave to
// run as root is never passed on, even when env.allow names it, so that
// no program a plugin runs inherits it.
//
// A kernel service gets the values of env.allow from kept, which the
// install recorded, as its service file holds none.
func hostEnv(ctx context.Context, allow []string, kept map[string]string) (env plugin.HostEnv, loginShell bool) {
	env = plugin.HostEnv{Home: os.Getenv("HOME"), User: os.Getenv("USER"), Lang: os.Getenv("LANG")}
	env.Path, loginShell = LoginPath(ctx)
	if !loginShell {
		env.Path = os.Getenv("PATH")
	}
	for _, name := range allow {
		if name == principal.EnvAllowRoot {
			continue
		}
		v, ok := os.LookupEnv(name)
		if !ok {
			v, ok = kept[name]
		}
		if ok {
			if env.Allowed == nil {
				env.Allowed = map[string]string{}
			}
			env.Allowed[name] = v
		}
	}
	return env, loginShell
}
