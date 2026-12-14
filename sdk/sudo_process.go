package sdk

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
)

// process is a process of the machine.
type process struct {
	pid, ppid int
	// args are the program and its arguments, or one string of all of them
	// joined by spaces where the system gives no more.
	args []string
}

// errNotSeen: the process of sudo is not among those the plugin can see.
var errNotSeen = errors.New("the processes of sudo cannot be seen")

// underSudo reports whether sudo, the process pid, runs argv: the process
// itself has become the program, or one below it is the program. others are
// the processes below it that are neither sudo, whose arguments hold
// marker, nor the program by their arguments: helpers of sudo, or a program
// that has replaced itself with another.
func underSudo(procs []process, pid int, marker string, argv []string) (runs bool, others []int, err error) {
	children := map[int][]process{}
	var self *process
	for i, p := range procs {
		children[p.ppid] = append(children[p.ppid], p)
		if p.pid == pid {
			self = &procs[i]
		}
	}
	if self == nil {
		return false, nil, errNotSeen
	}
	// A process that has ended shows no arguments.
	gone := func(p process) bool { return strings.Join(p.args, "") == "" }
	isSudo := func(p process) bool { return strings.Contains(strings.Join(p.args, " "), marker) }
	if !gone(*self) && !isSudo(*self) {
		return true, nil, nil
	}
	for below := children[pid]; len(below) > 0; {
		p := below[0]
		below = append(below[1:], children[p.pid]...)
		switch {
		case gone(p), isSudo(p):
		case isProgram(p.args, argv):
			return true, nil, nil
		default:
			others = append(others, p.pid)
		}
	}
	return false, others, nil
}

// isProgram reports whether a process with args runs argv. A script has
// its interpreter before the path of the script, and a program such as env
// or nice is replaced by the one its arguments name.
func isProgram(args, argv []string) bool {
	if len(args) == 1 {
		// Perhaps joined, on a system that splits no arguments.
		joined := strings.Join(argv, " ")
		if args[0] == joined || strings.HasSuffix(args[0], " "+joined) || strings.HasSuffix(joined, " "+args[0]) {
			return true
		}
	}
	return endsWith(args, argv) || endsWith(argv, args)
}

// endsWith reports whether the last of xs are ys, whose first names a
// program, perhaps by another path.
func endsWith(xs, ys []string) bool {
	if len(ys) == 0 || len(xs) < len(ys) {
		return false
	}
	tail := xs[len(xs)-len(ys):]
	return slices.Equal(tail[1:], ys[1:]) && filepath.Base(tail[0]) == filepath.Base(ys[0])
}
