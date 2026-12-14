package sdk

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

// process is a process of the machine.
type process struct {
	// pgid is the id of its process group.
	pid, ppid, pgid int
	// start is when it started, in a form only the system knows.
	start string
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

// isProgram reports whether a process with args runs argv: it has the very
// arguments, or it is the interpreter of the script that argv[0] names,
// whose path and arguments then end its own. For env, the program that env
// runs counts too, as it takes the place of env.
func isProgram(args, argv []string) bool {
	// One argument may be all of them, on a system that splits none.
	if runsArgv(args, argv) || len(args) == 1 && runsJoined(args[0], argv) {
		return true
	}
	if rest := afterEnv(argv); len(rest) > 0 {
		return isProgram(args, rest)
	}
	return false
}

// runsArgv compares args with argv. Before the path of a script stand its
// interpreter and at most one argument.
func runsArgv(args, argv []string) bool {
	if slices.Equal(args, argv) {
		return true
	}
	before := len(args) - len(argv)
	if before < 0 || before > 2 || !slices.Equal(args[before+1:], argv[1:]) {
		return false
	}
	return samePath(args[before], argv[0])
}

// samePath reports whether path is where sudo found name: name itself, or
// a file of that name when name has no path.
func samePath(path, name string) bool {
	return path == name && filepath.IsAbs(name) ||
		filepath.IsAbs(path) && !strings.Contains(name, "/") && filepath.Base(path) == name
}

// runsJoined is runsArgv for arguments as ps shows them: joined by spaces,
// with control characters as octal escapes.
func runsJoined(args string, argv []string) bool {
	var shown strings.Builder
	for _, c := range []byte(strings.Join(argv, " ")) {
		if c < ' ' || c == 0x7f {
			fmt.Fprintf(&shown, "\\%03o", c)
		} else {
			shown.WriteByte(c)
		}
	}
	joined := strings.TrimRight(shown.String(), " ")
	if args == joined {
		return true
	}
	before, ok := strings.CutSuffix(args, joined)
	if !ok {
		return false
	}
	if i := strings.LastIndexByte(before, ' '); !strings.Contains(argv[0], "/") {
		// The rest of the path is before the name.
		if dir := before[i+1:]; !strings.HasPrefix(dir, "/") || !strings.HasSuffix(dir, "/") {
			return false
		}
		before = before[:i+1]
	} else if !filepath.IsAbs(argv[0]) || !strings.HasSuffix(before, " ") {
		return false
	}
	return len(strings.Fields(before)) <= 2
}

// afterEnv returns the program and arguments that argv, when it runs env,
// makes env run, or nil. Options of env that take a value are not read:
// such a program is then not recognized.
func afterEnv(argv []string) []string {
	if filepath.Base(argv[0]) != "env" {
		return nil
	}
	for i, a := range argv[1:] {
		if !strings.HasPrefix(a, "-") && !strings.Contains(a, "=") {
			return argv[i+1:]
		}
	}
	return nil
}
