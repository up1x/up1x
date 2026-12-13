package main

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"syscall"
)

// noNewPrivsCommand is the hidden command of up1x-exec that sets
// no_new_privs and replaces itself with a program:
// up1x-exec noNewPrivsCommand -- program args...
const noNewPrivsCommand = "__no-new-privs"

func runNoNewPrivs(args []string) int {
	if len(args) < 2 || args[0] != "--" {
		fmt.Fprintln(os.Stderr, "usage: up1x-exec "+noNewPrivsCommand+" -- program [args]")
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
