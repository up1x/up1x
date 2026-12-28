package exec

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"syscall"
)

// noNewPrivsCommand is what the plugin gives itself to set no_new_privs and
// replace itself with a program: noNewPrivsCommand -- program args...
const noNewPrivsCommand = "__no-new-privs"

// ownArgs are the arguments with which the program that holds the plugin starts it.
var ownArgs = []string{"__plugin", "exec"}

func runNoNewPrivs(args []string) int {
	if len(args) < 2 || args[0] != "--" {
		fmt.Fprintln(os.Stderr, "usage: "+noNewPrivsCommand+" -- program [args]")
		return 2
	}
	argv := args[1:]
	path, err := exec.LookPath(argv[0])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 127
	}
	// no_new_privs belongs to the thread that sets it; the same thread
	// execs the program.
	runtime.LockOSThread()
	if err := setNoNewPrivs(); err != nil {
		fmt.Fprintln(os.Stderr, "set no_new_privs:", err)
		return 126
	}
	err = syscall.Exec(path, argv, os.Environ()) //nolint:gosec // the program the Run names
	fmt.Fprintln(os.Stderr, "run "+argv[0]+":", err)
	return 126
}
