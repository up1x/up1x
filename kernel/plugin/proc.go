package plugin

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"slices"
	"syscall"

	"golang.org/x/sys/unix"
)

// errNoProcess is returned by processStart for a PID no process has.
var errNoProcess = errors.New("no such process")

// WrapperCommand is the hidden command of the up1x program that the
// Launcher runs plugin programs through: up1x WrapperCommand
// [-no-new-privs] [-run-as uid:gid] -- program [args]. See RunWrapper.
const WrapperCommand = "__plugin-exec"

// reportFD is the descriptor on which the wrapper, with -run-as, says why
// it could not drop root for the program, or why the program could not use
// its HOME or TMPDIR as the user it runs as. It closes when the program
// starts, so that nothing the program does can pass for such a failure.
const reportFD = 3

const wrapperUsage = "usage: up1x " + WrapperCommand + " [-no-new-privs] [-run-as uid:gid] -- program [args]"

// RunWrapper is the hidden command that starts a plugin program. It sets the
// resource limits of plugins; with -run-as, which a kernel running as root
// gives, it clears the supplementary groups and sets the group and user,
// and writes to reportFD why when it cannot;
// it sets no_new_privs on Linux when asked; and it replaces itself with the
// program, which keeps its PID, start time and process group. args are the
// arguments after WrapperCommand. It returns only when it fails.
func RunWrapper(args []string) int {
	noNewPrivs, uid, gid := false, 0, 0
	for len(args) > 0 && args[0] != "--" {
		switch {
		case args[0] == "-no-new-privs":
			noNewPrivs = true
			args = args[1:]
		case args[0] == "-run-as" && len(args) > 1:
			var err error
			if uid, gid, err = parseCredential(args[1]); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 2
			}
			args = args[2:]
		default:
			fmt.Fprintln(os.Stderr, wrapperUsage)
			return 2
		}
	}
	if len(args) < 2 {
		fmt.Fprintln(os.Stderr, wrapperUsage)
		return 2
	}
	program, argv := args[1], args[1:]
	if uid != 0 {
		unix.CloseOnExec(reportFD)
	}
	// no_new_privs and the user belong to the thread that sets them; the
	// same thread must exec the program.
	runtime.LockOSThread()
	// A plugin may hold secrets in memory; it never writes a core dump.
	if err := unix.Setrlimit(unix.RLIMIT_CORE, &unix.Rlimit{}); err != nil {
		fmt.Fprintln(os.Stderr, "set core limit:", err)
		return 1
	}
	if uid != 0 {
		if err := dropRoot(uid, gid); err != nil {
			return reportDrop("drop root: " + err.Error())
		}
	}
	if noNewPrivs {
		if err := setNoNewPrivs(); err != nil {
			if uid != 0 {
				// no_new_privs is part of dropping root.
				return reportDrop("set no_new_privs: " + err.Error())
			}
			fmt.Fprintln(os.Stderr, "set no_new_privs:", err)
			return 1
		}
	}
	if uid != 0 {
		for _, name := range []string{"HOME", "TMPDIR"} {
			if err := unix.Access(os.Getenv(name), unix.W_OK|unix.X_OK); err != nil {
				return reportDrop(fmt.Sprintf("the plugin cannot use its %s %s: %v", name, os.Getenv(name), err))
			}
		}
	}
	err := syscall.Exec(program, argv, os.Environ()) //nolint:gosec // the program of an installed plugin, or a tool of its Package
	fmt.Fprintln(os.Stderr, "start plugin:", err)
	return 1
}

// reportDrop tells the kernel, on reportFD, why the wrapper could not drop
// root, and returns the exit code of the wrapper.
func reportDrop(why string) int {
	fmt.Fprintln(os.Stderr, why)
	_, _ = unix.Write(reportFD, []byte(why))
	return 1
}

// dropRoot clears the supplementary groups, then sets the group and the
// user of the process to gid and uid. Once the user is no longer root,
// the permitted, effective and ambient capabilities are gone, and the
// process cannot become root again, which it checks.
func dropRoot(uid, gid int) error {
	// The calls of package syscall change every thread of the process.
	if err := syscall.Setgroups([]int{}); err != nil {
		return fmt.Errorf("clear supplementary groups: %w", err)
	}
	if err := syscall.Setgid(gid); err != nil {
		return fmt.Errorf("set group %d: %w", gid, err)
	}
	if err := syscall.Setuid(uid); err != nil {
		return fmt.Errorf("set user %d: %w", uid, err)
	}
	if syscall.Setuid(0) == nil || os.Getuid() != uid || os.Geteuid() != uid || os.Getgid() != gid || os.Getegid() != gid {
		return errors.New("the process can still become root")
	}
	groups, err := os.Getgroups()
	if err != nil {
		return fmt.Errorf("read supplementary groups: %w", err)
	}
	if len(groups) > 0 && !slices.Equal(groups, []int{gid}) {
		return fmt.Errorf("supplementary groups %v remain", groups)
	}
	return nil
}
