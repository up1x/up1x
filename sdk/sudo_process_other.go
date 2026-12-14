//go:build !linux

package sdk

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// processes returns the processes of the machine, with their arguments
// joined by spaces.
func processes(ctx context.Context) ([]process, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/ps", "-A", "-ww", "-o", "pid=,ppid=,pgid=,stat=,lstart=,args=")
	// Dates in one form, and letters as they are.
	cmd.Env = []string{"LANG=C", "LC_CTYPE=UTF-8"}
	list, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("list processes: %w", err)
	}
	var out []process
	for line := range strings.Lines(string(list)) {
		// Four fields, and five of the date.
		var f [9]string
		rest := line
		for i := range f {
			f[i], rest, _ = strings.Cut(strings.TrimLeft(rest, " "), " ")
		}
		var ids [3]int
		var bad error
		for i := range ids {
			id, err := strconv.Atoi(f[i])
			ids[i], bad = id, errors.Join(bad, err)
		}
		if bad != nil {
			continue
		}
		args := strings.TrimSpace(rest)
		if strings.HasPrefix(f[3], "Z") || strings.HasPrefix(args, "(") && strings.HasSuffix(args, ")") {
			args = "" // it has ended, and only its name is left
		}
		out = append(out, process{pid: ids[0], ppid: ids[1], pgid: ids[2], start: strings.Join(f[4:], " "), args: []string{args}})
	}
	return out, nil
}
