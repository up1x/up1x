package plugin

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

// noNewPrivsSupported reports whether the OS has no_new_privs.
const noNewPrivsSupported = true

func setNoNewPrivs() error {
	return unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0)
}

// processStart returns when the process with pid started, in clock ticks
// since boot: field 22 of /proc/<pid>/stat.
func processStart(pid int) (int64, error) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if errors.Is(err, fs.ErrNotExist) {
		return 0, errNoProcess
	}
	if err != nil {
		return 0, fmt.Errorf("read start of process %d: %w", pid, err)
	}
	// The name of the program, field 2, is in parentheses and may hold
	// spaces; the fields after it are separated by single spaces.
	_, rest, ok := bytes.CutLast(b, []byte(")"))
	if !ok {
		return 0, fmt.Errorf("read start of process %d: malformed stat", pid)
	}
	fields := bytes.Fields(rest)
	const startField = 22 - 3 // fields after the name start at field 3
	if len(fields) <= startField {
		return 0, fmt.Errorf("read start of process %d: malformed stat", pid)
	}
	n, err := strconv.ParseInt(string(fields[startField]), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("read start of process %d: %w", pid, err)
	}
	return n, nil
}
