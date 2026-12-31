package sdk

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// The reasons with which Sudo fails a Run, beside ReasonSudoPasswordRequired.
const (
	// ReasonSudoPasswordWrong: sudo refused the password.
	ReasonSudoPasswordWrong = "SudoPasswordWrong"
	// ReasonSudoNotAllowed: no rule of sudoers lets the user run the
	// program as root.
	ReasonSudoNotAllowed = "SudoNotAllowed"
	// ReasonSudoEnvDenied: the rule of sudoers takes no environment
	// variables, as it has no tag SETENV.
	ReasonSudoEnvDenied = "SudoEnvDenied"
	// ReasonSudoNotFound: there is no sudo that only root can change in
	// SystemDirs.
	ReasonSudoNotFound = "SudoNotFound"
	// ReasonSudoFailed: sudo stopped for another reason, which the message
	// quotes.
	ReasonSudoFailed = "SudoFailed"
	// ReasonStartFailed: the program cannot be started.
	ReasonStartFailed = "StartFailed"
)

// SudoCommand is a program that Sudo runs as root.
type SudoCommand struct {
	// Argv is the program and its arguments, run without a shell.
	Argv []string
	// Dir is the folder it runs in; empty for that of the plugin.
	Dir string
	// Env are the variables the program gets beside those that the policy
	// of sudo sets or keeps. They reach it through the environment of sudo,
	// never through its arguments, which every user of the machine can
	// read. A rule of sudoers without the tag SETENV refuses them.
	Env map[string]string
	// Stdin is what the program reads on its standard input.
	Stdin string
	// Stdout, when set, gets what the program writes on its standard output, in
	// place of the log of the Run.
	Stdout io.Writer
}

// maxHeld bounds what is held back of standard error, and is more than sudo
// ever writes before it runs the program.
const maxHeld = 64 << 10

// sudoSystem is what Sudo needs of the machine: how it sees processes, and
// how long it waits.
type sudoSystem struct {
	// processes lists the processes that the plugin can see.
	processes func(context.Context) ([]process, error)
	// pollFirst and pollMax are the first and longest wait between two
	// looks at the processes of sudo.
	pollFirst, pollMax time.Duration
	// settle is how long Sudo cannot tell whether the program runs before
	// it gives up telling.
	settle time.Duration
	// stopGrace is how long a stopped program has to end.
	stopGrace time.Duration
	// stopLook is how long stop looks at the processes, each of two times.
	stopLook time.Duration
	// sudo returns the path of sudo.
	sudo func() (string, error)
}

// stopGrace keeps stop within the 10 seconds that the kernel waits after
// action/cancel before it kills the plugin, which would leave a program
// that runs as root going on: stop takes at most six times it, the two
// looks at the processes half of it each, plus the second that the kill
// of killAsRoot may take after its deadline.
const stopGrace = time.Second

func realSystem() sudoSystem {
	return sudoSystem{
		processes: processes, pollFirst: 10 * time.Millisecond, pollMax: 250 * time.Millisecond,
		settle: 15 * time.Second, stopGrace: stopGrace, stopLook: stopGrace / 2,
		sudo: func() (string, error) { return SystemProgram("sudo") },
	}
}

// Sudo runs c as root, for an action that runs with privilege root, and
// returns the exit code of the program. Its output goes to the log of the
// Run, that on standard output to c.Stdout when that is set.
//
// It runs the sudo of SystemProgram, never one of PATH, once, with -k, so
// that sudo neither uses nor fills its own cache of credentials: the one
// cache of passwords is that of the kernel.
// When sudo asks for a password, which a random prompt shows, Sudo takes it
// from the kernel and writes it to the standard input of sudo, never to
// arguments or the environment, and reports to the kernel that sudo
// accepted it. Stdin follows only once the program runs, so that sudo never
// reads it as a password, nor the program a password as its input. A
// password the Run was not given fails it with ReasonSudoPasswordRequired,
// and the program does not run.
//
// Sudo learns that the program runs from the processes under sudo, and
// before it writes a password it looks there, as the program could print
// the prompt: once the program runs, no password is sent. When it cannot
// tell, as where the processes of others are hidden, it never guesses: it
// holds the password until it gives up telling, and then a command with Stdin,
// or one for which sudo asked for a password, fails with ReasonSudoFailed. One
// without either goes on. A password that sudo got while it could be seen is then
// reported as accepted only when the program succeeds.
//
// In a plugin that runs as root already, the program runs without sudo,
// with HOME, USER and PATH as sudo would set them: the home of root, root,
// and SystemPath, where a program without a path is looked for. It has no
// TMPDIR, as with sudo.
//
// When ctx ends, the program is stopped. Only root can kill a program that
// runs as root: sudo passes SIGTERM on, and what still runs then is killed
// through sudo with the password the Run was given. Without one, or when
// what is left is not surely of this Run, it goes on, which the log of the
// Run says. The error is that of Ended when the program surely ended: sudo
// waited for it after the SIGTERM, and left nothing. It is ctx.Err() otherwise,
// also when the program had to be killed, as sudo may run it out of its reach.
func Sudo(ctx context.Context, r *Request, c SudoCommand) (int, error) {
	return runSudo(ctx, r, c, realSystem())
}

func runSudo(ctx context.Context, r *Request, c SudoCommand, sys sudoSystem) (int, error) {
	if r.Privilege == nil {
		return 0, &Error{Code: CodeDenied, Reason: "PrivilegeNotGiven", Message: "the Run does not run with privilege root, so it may not use sudo"}
	}
	if len(c.Argv) == 0 {
		return 0, &Error{Code: CodeInvalidInput, Reason: "NoProgram", Message: "no program to run"}
	}
	for name := range c.Env {
		if name == "" || strings.ContainsAny(name, ",=\x00") {
			return 0, &Error{Code: CodeInvalidInput, Reason: "InvalidEnvName", Message: fmt.Sprintf("%q cannot name an environment variable", name)}
		}
	}
	s := &sudoRun{sys: sys, r: r, argv: c.Argv, input: c.Stdin, stdout: c.Stdout, events: make(chan sudoEvent), gone: make(chan struct{}), seen: map[int]time.Time{}}
	defer close(s.gone)
	if err := s.start(ctx, c); err != nil {
		return 0, err
	}
	return s.wait(ctx)
}

// sudoState is how far sudo has come.
type sudoState int

const (
	// sudoPending: sudo has not started the program, as far as is known.
	sudoPending sudoState = iota
	// sudoUnknown: whether the program runs cannot be told. It has no
	// input, so its standard input is closed; sudo can no longer be given a
	// password.
	sudoUnknown
	// sudoRuns: the program runs, or has run.
	sudoRuns
)

// sudoRun is one run of sudo.
type sudoRun struct {
	sys   sudoSystem
	r     *Request
	argv  []string
	input string
	// stdout is SudoCommand.Stdout.
	stdout io.Writer

	// path is the program sudo, or empty when the program runs without it.
	path   string
	marker string
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	output []io.Closer
	events chan sudoEvent
	// gone is closed when nobody reads events any more.
	gone chan struct{}

	state sudoState
	// held is what came on standard error before the program ran: it may
	// hold the marker, and says why sudo failed.
	held []byte
	// text is what sudo itself wrote, kept to say why it failed.
	text     []byte
	password string
	sent     bool
	accepted bool
	// fail is why the Run fails, once known. The standard input of sudo is
	// closed then, which ends sudo, or with abort all is stopped.
	fail  error
	abort bool
	// quiet is when sudo last did something, blind since when its processes
	// cannot be seen, and seen when each process under it was first seen.
	quiet time.Time
	blind time.Time
	seen  map[int]time.Time
}

// sudoEvent is output of sudo or of the program, or the end of both.
type sudoEvent struct {
	stream string
	data   []byte
	ended  bool
	err    error
}

func (s *sudoRun) start(ctx context.Context, c SudoCommand) error {
	argv := c.Argv
	env := map[string]string{}
	maps.Copy(env, c.Env)
	base := os.Environ()
	if os.Geteuid() == 0 {
		path, err := lookSystem(argv[0])
		if err != nil {
			return &Error{Code: CodeInvalidInput, Reason: ReasonStartFailed, Message: "start " + argv[0] + ": " + err.Error()}
		}
		argv = append([]string{path}, argv[1:]...)
		// sudo keeps no TMPDIR either, so the program uses that of the
		// system. The last of a name counts, and the variables of the Run
		// follow.
		base = append(slices.DeleteFunc(base, func(kv string) bool { return strings.HasPrefix(kv, "TMPDIR=") }), rootEnv()...)
	} else {
		path, err := s.sys.sudo()
		if err != nil {
			return &Error{Code: CodeNotFound, Reason: ReasonSudoNotFound, Message: "the action needs root, and " + err.Error()}
		}
		s.path = path
		s.marker = "up1x-" + rand.Text() + ":"
		argv = sudoArgv(path, s.marker, slices.Sorted(maps.Keys(c.Env)), c.Argv)
		if _, ok := env["LANGUAGE"]; !ok {
			// sudo then says in English why it fails, which SudoError reads.
			env["LANGUAGE"] = "en"
		}
	}
	// The program is stopped by stop, as only sudo can stop what runs as
	// root.
	cmd := exec.CommandContext(context.WithoutCancel(ctx), argv[0], argv[1:]...) //nolint:gosec // the program the Run names, without a shell
	cmd.Dir = c.Dir
	cmd.Env = base
	for _, name := range slices.Sorted(maps.Keys(env)) {
		cmd.Env = append(cmd.Env, name+"="+env[name]) // the last of a name counts
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var err error
	if s.stdin, err = cmd.StdinPipe(); err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return &Error{Code: CodeInvalidInput, Reason: ReasonStartFailed, Message: "start " + argv[0] + ": " + err.Error()}
	}
	s.cmd, s.output, s.quiet = cmd, []io.Closer{stdout, stderr}, time.Now()
	var readers sync.WaitGroup
	readers.Go(func() { s.read("stdout", stdout) })
	readers.Go(func() { s.read("stderr", stderr) })
	// It ends with the program, or once stop has closed the output.
	go func() {
		readers.Wait()
		s.send(sudoEvent{ended: true, err: cmd.Wait()})
	}()
	if s.path == "" {
		s.runs(ctx)
	}
	return nil
}

// sudoArgv returns the arguments that run argv through sudo, keeping the
// variables names. The marker is the prompt for the password.
func sudoArgv(sudo, marker string, names, argv []string) []string {
	out := []string{sudo, "-k", "-S", "-p", marker}
	if len(names) > 0 {
		out = append(out, "--preserve-env="+strings.Join(names, ","))
	}
	return append(append(out, "--"), argv...)
}

func (s *sudoRun) send(e sudoEvent) {
	select {
	case s.events <- e:
	case <-s.gone:
	}
}

func (s *sudoRun) read(stream string, r io.Reader) {
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			s.send(sudoEvent{stream: stream, data: bytes.Clone(buf[:n])})
		}
		if err != nil {
			return
		}
	}
}

// wait follows sudo until it has ended or ctx is done.
func (s *sudoRun) wait(ctx context.Context) (int, error) {
	every := s.sys.pollFirst
	poll := time.NewTimer(every)
	defer poll.Stop()
	for {
		if s.abort {
			s.stop(ctx)
			return 0, s.fail
		}
		select {
		case <-ctx.Done():
			if s.stop(ctx) {
				return 0, Ended(ctx)
			}
			return 0, ctx.Err()
		case e := <-s.events:
			switch {
			case e.ended:
				return s.finish(ctx, e.err)
			case e.stream == "stdout":
				s.out(e.data)
			default:
				s.stderr(ctx, e.data)
			}
		case <-poll.C:
			if s.state == sudoRuns || s.fail != nil {
				continue
			}
			if s.look(ctx); s.heldAsk() {
				// The processes can be seen again.
				s.answer(ctx)
			}
			every = min(2*every, s.sys.pollMax)
			poll.Reset(every)
		}
	}
}

// out takes what the program wrote on standard output.
func (s *sudoRun) out(data []byte) {
	if s.stdout != nil {
		_, _ = s.stdout.Write(data)
		return
	}
	_ = s.r.Log("stdout", string(data))
}

// stderr takes what came on standard error: what sudo asks and says until
// the program runs, and the output of the program from then on.
func (s *sudoRun) stderr(ctx context.Context, data []byte) {
	if s.state == sudoRuns {
		_ = s.r.Log("stderr", string(data))
		return
	}
	s.quiet = time.Now()
	s.held = append(s.held, data...)
	if s.answer(ctx); s.state == sudoRuns {
		return
	}
	if s.state == sudoUnknown {
		s.flush()
		return
	}
	if len(s.held) > maxHeld && s.fail == nil {
		// It is the program that writes this much, or something is wrong.
		if s.look(ctx); s.state == sudoPending {
			s.giveUp("sudo writes more than it ever should before it runs a program")
		}
	}
}

// answer answers each time sudo asked for a password in what is held.
// The marker is an argument of sudo, which the program can read and
// print: a password goes only to a sudo that is seen not to
// run the program yet. When it is seen to run, what was held is the
// program's output; when the processes cannot be seen, the marker is held
// until they can, or until look gives up telling.
func (s *sudoRun) answer(ctx context.Context) {
	for s.fail == nil && s.state != sudoRuns {
		before, after, ok := bytes.Cut(s.held, []byte(s.marker))
		if !ok {
			return
		}
		if s.state == sudoPending {
			if s.look(ctx); s.state == sudoRuns || s.fail != nil {
				return
			}
			if !s.blind.IsZero() && s.state == sudoPending {
				return
			}
		}
		s.held = append(bytes.Clone(before), after...)
		if err := s.asked(ctx); err != nil {
			s.fail = err
			// sudo reads the end of its input instead of a password, and
			// ends without running the program.
			_ = s.stdin.Close()
		}
	}
}

// heldAsk reports whether sudo asked for a password in what is held and was
// not answered yet.
func (s *sudoRun) heldAsk() bool {
	return s.marker != "" && bytes.Contains(s.held, []byte(s.marker))
}

// giveUp stops sudo and what it may run, and fails the Run.
func (s *sudoRun) giveUp(why string) {
	s.fail, s.abort = &Error{Code: CodeInternalError, Reason: ReasonSudoFailed, Message: why}, true
}

// asked answers sudo, which asks for a password.
func (s *sudoRun) asked(ctx context.Context) error {
	switch {
	case !s.r.Privilege.Password:
		return &Error{
			Code: CodeDenied, Reason: ReasonSudoPasswordRequired,
			Message: "sudo asks for a password, and the place where the Run raises its privileges is declared to take none",
		}
	case s.sent:
		return passwordWrong()
	case s.state == sudoUnknown:
		return &Error{Code: CodeInternalError, Reason: ReasonSudoFailed, Message: "sudo asked for a password so late that its input was closed"}
	}
	pw, err := s.r.ResolvePrivilege(ctx)
	if err != nil {
		return err
	}
	if strings.ContainsAny(pw, "\n\x00") {
		// sudo would read one line of it, and the program the rest.
		return &Error{Code: CodeDenied, Reason: ReasonSudoPasswordWrong, Message: "the password holds a line break, which sudo cannot read"}
	}
	s.password, s.sent, s.quiet = pw, true, time.Now()
	// An error here means that sudo has ended, which says why itself.
	_, _ = io.WriteString(s.stdin, pw+"\n")
	return nil
}

func passwordWrong() *Error {
	return &Error{Code: CodeDenied, Reason: ReasonSudoPasswordWrong, Message: "sudo refused the password"}
}

// look finds out from the processes under sudo whether the program runs.
// Another process there may be a helper that checks the password, and where
// none can be seen sudo may be slow to ask: neither says that the program
// runs, however long it lasts.
func (s *sudoRun) look(ctx context.Context) {
	procs, err := s.sys.processes(ctx)
	now := time.Now()
	runs, others := false, []int(nil)
	if err == nil {
		runs, others, err = underSudo(procs, s.cmd.Process.Pid, s.marker, s.argv)
	}
	if runs {
		s.runs(ctx)
		return
	}
	lasts := func(since time.Time) bool {
		return now.Sub(since) >= s.sys.settle && now.Sub(s.quiet) >= s.sys.settle
	}
	if err != nil {
		if s.blind.IsZero() {
			s.blind = now
		}
		if lasts(s.blind) {
			s.unknown("the processes of sudo cannot be seen, as where /proc is mounted with hidepid and no gid of the user")
		}
		return
	}
	s.blind = time.Time{}
	for _, pid := range others {
		if _, ok := s.seen[pid]; !ok {
			s.seen[pid] = now
		}
		if lasts(s.seen[pid]) {
			s.unknown("sudo runs a process that is not known to be the program")
		}
	}
}

// unknown gives up telling whether the program runs. Input is never sent
// then, as sudo could read it as a password, nor a password that something asked
// for, as that could be the program; without either, the end of the input harms
// nobody.
func (s *sudoRun) unknown(why string) {
	if s.state != sudoPending || s.abort {
		return
	}
	switch {
	case s.input != "":
		s.giveUp(why + ", so the program cannot safely be given its input")
		return
	case s.heldAsk():
		s.giveUp(why + ", so the password was not sent, as it could be the program that asks for it; let the user see them, or give the program a rule of sudoers with NOPASSWD")
		return
	}
	s.state = sudoUnknown
	_ = s.stdin.Close()
	s.flush()
}

// runs notes that sudo runs the program, and so that it accepted the
// password.
func (s *sudoRun) runs(ctx context.Context) {
	if s.state == sudoPending {
		s.give()
	}
	s.state = sudoRuns
	s.accept(ctx)
	s.flush()
}

func (s *sudoRun) give() {
	stdin, input := s.stdin, s.input
	// It ends when the program has read it all, or has ended.
	go func() {
		_, _ = io.WriteString(stdin, input)
		_ = stdin.Close()
	}()
}

func (s *sudoRun) accept(ctx context.Context) {
	if !s.sent || s.accepted {
		return
	}
	s.accepted = true
	// Without it the kernel only asks for the password again next time.
	_ = s.r.PrivilegeAccepted(ctx)
}

// flush writes what was held back of standard error to the log.
func (s *sudoRun) flush() {
	if text := bytes.TrimLeft(s.held, "\n"); len(text) > 0 {
		_ = s.r.Log("stderr", string(text))
	}
	s.text = append(s.text, s.held...)
	s.text, s.held = s.text[max(0, len(s.text)-maxHeld):], nil
}

// finish returns how the Run ended, once sudo and the program have.
func (s *sudoRun) finish(ctx context.Context, err error) (int, error) {
	// The program, if it still waits for input, is gone.
	_ = s.stdin.Close()
	unseen := s.state != sudoRuns
	if unseen {
		s.flush()
	}
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	if s.fail != nil {
		return 0, s.fail
	}
	code := 0
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		code = exit.ExitCode()
	} else if err != nil {
		return 0, fmt.Errorf("run %s: %w", s.argv[0], err)
	}
	if unseen && code == 1 {
		// It ended before the program was seen to run: sudo refused, or the
		// program was quick.
		if e := SudoError(string(s.text), s.argv[0]); e != nil {
			return 0, e
		}
	}
	// An exit code other than 0 may be that of sudo, which says nothing of
	// the password. A program that was seen had it reported already.
	if code == 0 {
		s.accept(ctx)
	}
	return code, nil
}

// SudoError returns why sudo ended without running program, as text, what
// it wrote on its standard error in English, says, or nil when text is not
// from sudo. A plugin that runs sudo itself, such as on another machine,
// reads its failures with it.
func SudoError(text, program string) *Error {
	has := func(parts ...string) bool {
		return slices.ContainsFunc(parts, func(p string) bool { return strings.Contains(text, p) })
	}
	switch {
	case has("not allowed to set the following environment variables", "not allowed to preserve the environment"):
		return &Error{
			Code: CodeDenied, Reason: ReasonSudoEnvDenied,
			Message: "the rule of sudoers for " + program + " takes no environment variables, as it has no tag SETENV; run it without inputs and env, or under a rule that takes a password",
		}
	case has("is not in the sudoers file", "is not allowed to execute", "may not run sudo", "is not allowed to run sudo"):
		return &Error{Code: CodeDenied, Reason: ReasonSudoNotAllowed, Message: "sudoers does not let the user run " + program + " as root"}
	case has("incorrect password attempt", "incorrect authentication attempt"):
		return passwordWrong()
	}
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		said, ok := strings.CutPrefix(line, "sudo: ")
		switch {
		case !ok, strings.HasPrefix(said, "unable to resolve host"), strings.HasPrefix(said, "setrlimit("):
			// The last two are warnings; sudo goes on after them.
			continue
		case strings.HasSuffix(said, ": command not found"), strings.HasPrefix(said, "unable to execute "):
			return &Error{Code: CodeInvalidInput, Reason: ReasonStartFailed, Message: "start " + program + ": " + said}
		}
		return &Error{Code: CodeInternalError, Reason: ReasonSudoFailed, Message: line}
	}
	return nil
}

// stop stops sudo and the program, and returns once they have ended or
// cannot be stopped. It reports whether the program surely ended: sudo itself
// did, which waits for it, and nothing is left of their group.
func (s *sudoRun) stop(ctx context.Context) bool {
	ctx = context.WithoutCancel(ctx)
	pid := s.cmd.Process.Pid
	members := s.members(ctx)
	signal := syscall.SIGTERM // which sudo passes on to the program
	if s.path == "" {
		signal = syscall.SIGKILL
	}
	_ = syscall.Kill(-pid, signal)
	ended := s.drain(s.sys.stopGrace)
	// What is left of the group runs as root.
	wait := s.sys.stopGrace
	if !ended {
		wait = 0 // it has had its time
	}
	left := !groupEnds(pid, wait)
	gone := !left
	if left && !s.sameGroup(ctx, members) {
		_ = s.r.Log("stderr", fmt.Sprintf("\nprocess group %d is not surely that of %s any more, so it was not killed as root; see whether the program still runs\n", pid, s.argv[0]))
		left = false
	}
	// why says, when the group is left, why it was not killed as root.
	why := "sudo asked for no password, which kill through sudo would need, so it was not tried"
	if left && s.password != "" {
		why = s.killAsRoot(ctx, pid)
	}
	if !ended {
		// sudo was not waited for, so its id is not another's.
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		s.drain(s.sys.stopGrace)
	}
	if left {
		gone = groupEnds(pid, s.sys.stopGrace)
	}
	if left && !gone {
		msg := fmt.Sprintf("\n%s runs as root and did not end when it was stopped; its process group is %d", s.argv[0], pid)
		if why != "" {
			msg += "; " + why
		}
		_ = s.r.Log("stderr", msg+"\n")
	}
	if s.state != sudoRuns {
		// What sudo said last, without its prompt.
		if s.marker != "" {
			s.held = bytes.ReplaceAll(s.held, []byte(s.marker), nil)
		}
		s.flush()
	}
	for _, c := range s.output {
		_ = c.Close()
	}
	_ = s.stdin.Close()
	return ended && gone
}

// drain logs the output that is left until sudo has ended, for at most d,
// and reports whether it has. What may still be from sudo is held.
func (s *sudoRun) drain(d time.Duration) bool {
	deadline := time.NewTimer(d)
	defer deadline.Stop()
	for {
		select {
		case e := <-s.events:
			switch {
			case e.ended:
				return true
			case e.stream == "stderr" && s.state != sudoRuns:
				s.held = append(s.held, e.data...)
				s.held = s.held[max(0, len(s.held)-2*maxHeld):]
			case e.stream == "stdout":
				s.out(e.data)
			default:
				_ = s.r.Log(e.stream, string(e.data))
			}
		case <-deadline.C:
			return false
		}
	}
}

// groupEnds waits until no process is left in the process group pgid, for
// at most d, and reports whether none is. A process that was killed stays
// for a moment, until the system has taken note of its end.
func groupEnds(pgid int, d time.Duration) bool {
	for end := time.Now().Add(d); ; time.Sleep(10 * time.Millisecond) {
		if errors.Is(syscall.Kill(-pgid, 0), syscall.ESRCH) {
			return true
		}
		if time.Now().After(end) {
			return false
		}
	}
}

// members returns the start times of the processes in the group of sudo, by
// PID. It is called while sudo is still a child of the plugin, which makes
// the group that of this Run.
func (s *sudoRun) members(ctx context.Context) map[int]string {
	procs, err := s.processesWithin(ctx, s.sys.stopLook)
	pid := s.cmd.Process.Pid
	if err != nil || !slices.ContainsFunc(procs, func(p process) bool { return p.pid == pid && p.ppid == os.Getpid() }) {
		return nil
	}
	out := map[int]string{}
	for _, p := range procs {
		if p.pgid == pid {
			out[p.pid] = p.start
		}
	}
	return out
}

// sameGroup reports whether one of members is still in the group of sudo.
// The id of a group is taken as long as a process is in it, so the group is
// then the one that members were found in.
func (s *sudoRun) sameGroup(ctx context.Context, members map[int]string) bool {
	procs, err := s.processesWithin(ctx, s.sys.stopLook)
	return err == nil && slices.ContainsFunc(procs, func(p process) bool {
		start, ok := members[p.pid]
		return ok && p.start == start && p.pgid == s.cmd.Process.Pid
	})
}

// processesWithin returns the processes as s.sys.processes lists them, or
// an error when that takes longer than d, so that stop keeps its time
// even where listing them is slow.
func (s *sudoRun) processesWithin(ctx context.Context, d time.Duration) ([]process, error) {
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	type listed struct {
		procs []process
		err   error
	}
	done := make(chan listed, 1)
	go func() {
		procs, err := s.sys.processes(ctx)
		done <- listed{procs, err}
	}()
	select {
	case l := <-done:
		return l.procs, l.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// killAsRoot kills the process group pgid through sudo, with the password
// the Run was given, and returns why sudo did not run kill, or "" when it
// did. What is left afterwards is reported by stop.
func (s *sudoRun) killAsRoot(ctx context.Context, pgid int) string {
	ctx, cancel := context.WithTimeout(ctx, 2*s.sys.stopGrace)
	defer cancel()
	const kill = "/bin/kill"
	argv := sudoArgv(s.path, " ", nil, []string{kill, "-KILL", "--", fmt.Sprint(-pgid)})
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // sudo, to kill the program it ran
	// kill reads no input, so it does not matter whether sudo asks.
	cmd.Stdin = strings.NewReader(s.password + "\n")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	if err == nil {
		return ""
	}
	e := SudoError(stderr.String(), kill)
	switch {
	case e == nil:
		return "kill through sudo failed: " + err.Error()
	case e.Reason == ReasonSudoNotAllowed:
		return "sudoers does not let the user run " + kill + " as root, so it could not be killed"
	}
	return "kill through sudo failed: " + e.Message
}
