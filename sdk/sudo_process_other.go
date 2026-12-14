//go:build !linux

package sdk

import (
	"context"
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
	list, err := exec.CommandContext(ctx, "/bin/ps", "-A", "-ww", "-o", "pid=", "-o", "ppid=", "-o", "args=").Output()
	if err != nil {
		return nil, fmt.Errorf("list processes: %w", err)
	}
	var out []process
	for line := range strings.Lines(string(list)) {
		id, rest, _ := strings.Cut(strings.TrimSpace(line), " ")
		parent, args, _ := strings.Cut(strings.TrimSpace(rest), " ")
		pid, err1 := strconv.Atoi(id)
		ppid, err2 := strconv.Atoi(parent)
		if err1 != nil || err2 != nil {
			continue
		}
		args = strings.TrimSpace(args)
		if strings.HasPrefix(args, "(") && strings.HasSuffix(args, ")") {
			args = "" // it has ended, and only its name is left
		}
		out = append(out, process{pid: pid, ppid: ppid, args: []string{args}})
	}
	return out, nil
}
