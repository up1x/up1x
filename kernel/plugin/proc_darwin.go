package plugin

import (
	"errors"
	"fmt"

	"golang.org/x/sys/unix"
)

// noNewPrivsSupported reports whether the OS has no_new_privs.
const noNewPrivsSupported = false

func setNoNewPrivs() error { return errors.ErrUnsupported }

// processStart returns when the process with pid started, in microseconds
// since the Unix epoch.
func processStart(pid int) (int64, error) {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	// For a PID no process has, sysctl returns no record, which
	// SysctlKinfoProc reports as EIO.
	if errors.Is(err, unix.EIO) {
		return 0, errNoProcess
	}
	if err != nil {
		return 0, fmt.Errorf("read start of process %d: %w", pid, err)
	}
	if kp.Proc.P_pid != int32(pid) { //nolint:gosec // PIDs fit in 32 bits
		return 0, errNoProcess
	}
	t := kp.Proc.P_starttime
	return t.Sec*1_000_000 + int64(t.Usec), nil
}
