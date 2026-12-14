package sdk

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// processes returns the processes of the machine that the plugin can see.
func processes(context.Context) ([]process, error) {
	dirs, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var out []process
	for _, d := range dirs {
		pid, err := strconv.Atoi(d.Name())
		if err != nil {
			continue
		}
		dir := filepath.Join("/proc", d.Name())
		// A process may end while it is read.
		stat, err := os.ReadFile(filepath.Join(dir, "stat")) //nolint:gosec // a process of this machine
		if err != nil {
			continue
		}
		// The name, in parentheses, may hold any character; the state, the
		// parent, the group and, as the 20th, the start time follow it.
		_, rest, _ := strings.Cut(string(stat[max(0, bytes.LastIndexByte(stat, ')')):]), " ")
		fields := strings.Fields(rest)
		if len(fields) < 20 {
			continue
		}
		ppid, err := strconv.Atoi(fields[1])
		pgid, err2 := strconv.Atoi(fields[2])
		if err != nil || err2 != nil {
			continue
		}
		cmdline, err := os.ReadFile(filepath.Join(dir, "cmdline")) //nolint:gosec // a process of this machine
		if err != nil {
			continue
		}
		var args []string
		if len(cmdline) > 0 {
			args = strings.Split(strings.TrimSuffix(string(cmdline), "\x00"), "\x00")
		}
		out = append(out, process{pid: pid, ppid: ppid, pgid: pgid, start: fields[19], args: args})
	}
	return out, nil
}
