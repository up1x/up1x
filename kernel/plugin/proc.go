package plugin

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"syscall"

	"golang.org/x/sys/unix"
)

// errNoProcess is returned by processStart for a PID no process has.
var errNoProcess = errors.New("no such process")

// WrapperCommand is the hidden command of the up1x program that the
// Launcher runs plugin programs through: up1x WrapperCommand [-no-new-privs]
// -- program. See RunWrapper.
const WrapperCommand = "__plugin-exec"

// RunWrapper is the hidden command that starts a plugin program. It sets the
// resource limits of plugins, sets no_new_privs on Linux when asked, and
// replaces itself with the program, which keeps its PID, start time and
// process group. args are the arguments after WrapperCommand. It returns
// only when it fails.
func RunWrapper(args []string) int {
	noNewPrivs := false
	if len(args) > 0 && args[0] == "-no-new-privs" {
		noNewPrivs = true
		args = args[1:]
	}
	if len(args) < 2 || args[0] != "--" {
		fmt.Fprintln(os.Stderr, "usage: up1x "+WrapperCommand+" [-no-new-privs] -- program")
		return 2
	}
	program := args[1]
	// no_new_privs belongs to the thread that sets it; the same thread
	// must exec the program.
	runtime.LockOSThread()
	// A plugin may hold secrets in memory; it never writes a core dump.
	if err := unix.Setrlimit(unix.RLIMIT_CORE, &unix.Rlimit{}); err != nil {
		fmt.Fprintln(os.Stderr, "set core limit:", err)
		return 1
	}
	if noNewPrivs {
		if err := setNoNewPrivs(); err != nil {
			fmt.Fprintln(os.Stderr, "set no_new_privs:", err)
			return 1
		}
	}
	err := syscall.Exec(program, []string{program}, os.Environ()) //nolint:gosec // the program of an installed plugin
	fmt.Fprintln(os.Stderr, "start plugin:", err)
	return 1
}
