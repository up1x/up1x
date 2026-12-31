package exec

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
	"os/user"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/up1x/up1x/sdk"
)

// The reasons with which a Run on a remote Host fails, beside those of
// sudo in the SDK.
const (
	ReasonSSHNotFound         = "SSHNotFound"
	ReasonHostKeyUnknown      = "HostKeyUnknown"
	ReasonHostKeyChanged      = "HostKeyChanged"
	ReasonSSHAuthFailed       = "SSHAuthFailed"
	ReasonSSHFailed           = "SSHFailed"
	ReasonLoginShellNotPOSIX  = "LoginShellNotPOSIX"
	ReasonRemoteRoot          = "RemoteRoot"
	ReasonSetprivNotFound     = "SetprivNotFound"
	ReasonRemoteToolNotFound  = "RemoteToolNotFound"
	ReasonInvalidIdentity     = "InvalidIdentity"
	ReasonWorkdirOnRemoteHost = "WorkdirOnRemoteHost"
	// ReasonCallerDirOnRemoteHost: a Command with runIn: caller names a remote
	// Host, which does not have the folder that it is called from.
	ReasonCallerDirOnRemoteHost = "CallerDirOnRemoteHost"
)

// findSSH returns the path of ssh, which gets the password of become, the
// variables and input of the Run, and the identity: never one of PATH,
// which any program of the user can change. Tests replace it.
var findSSH = func() (string, error) { return sdk.SystemProgram("ssh") }

// maxHeld bounds what is held back of standard error before the program
// runs.
const maxHeld = 64 << 10

// executeRemote runs p on the remote Host h, through ssh, for the Run r:
// as root, or as become says, for an action with privilege root, and else
// never as root and, on Linux, with no_new_privs. Variables and the input of
// p go on the standard input of ssh, and only the names of variables, for sudo,
// in arguments on the Host.
func executeRemote(ctx context.Context, r *sdk.Request, h *remote, p program) (*sdk.Result, error) {
	for _, a := range p.argv {
		if strings.ContainsRune(a, 0) {
			return nil, invalid("InvalidInput", "an argument holds a NUL byte, which no program can be given")
		}
	}
	env := forwarded(os.Environ())
	// The agent of this machine means nothing on the other one.
	delete(env, "SSH_AUTH_SOCK")
	maps.Copy(env, p.env)
	res, err := runRemote(ctx, r, h, p, env)
	if refusedMark(err, env) {
		res, err = runRemote(ctx, r, h, p, nil)
	}
	return res, err
}

// runRemote runs p once with the variables vars.
func runRemote(ctx context.Context, r *sdk.Request, h *remote, p program, vars map[string]string) (*sdk.Result, error) {
	env := map[string]string{}
	maps.Copy(env, vars)
	names := strings.Join(slices.Sorted(maps.Keys(env)), ",")
	s := newSSHRun(r, h, p.argv[0])
	s.input = p.stdin
	if p.stdout != nil {
		s.nonce, s.stdout = nonceOut+rand.Text(), p.stdout
	}
	var script string
	if r.Traits.Privilege == "root" {
		if r.Privilege == nil {
			return nil, &sdk.Error{Code: sdk.CodeDenied, Reason: "PrivilegeNotGiven", Message: "the Run does not run with privilege root, so it may not raise its privileges"}
		}
		if h.method == "doas" && len(env) > 0 {
			return nil, &sdk.Error{
				Code: sdk.CodeDenied, Reason: sdk.ReasonSudoEnvDenied,
				Message: "doas on " + h.name + " passes no variables by name, so a program that runs as root there cannot have " + strings.Join(slices.Sorted(maps.Keys(env)), ", ") + "; nothing ran",
			}
		}
		if h.method == "sudo" {
			s.prompt = "up1x-" + rand.Text() + ":"
			if _, ok := env["LANGUAGE"]; !ok {
				// sudo then says in English why it fails, which SudoError reads.
				env["LANGUAGE"] = "en"
			}
		}
		script = remoteScript(scriptBecome, append([]string{s.nonce, s.prompt, h.becomeUser, h.method, scriptBecomeRun, names}, p.argv...)...)
	} else {
		script = remoteScript(scriptUser, append([]string{s.nonce}, p.argv...)...)
	}
	var err error
	if s.env, err = envBlock(env); err != nil {
		return nil, err
	}
	code, err := s.run(ctx, script)
	if p.stdout != nil {
		// What a file the login shell reads printed comes before the nonce.
		// shortcut: that counts within maxCaptured; count from the nonce once a shell prints that much.
		_, p.stdout.b, _ = bytes.Cut(p.stdout.b, []byte(s.nonce+"\n"))
	}
	if err != nil {
		return nil, err
	}
	return exited(p, code)
}

// probeRemote reads the facts of the remote Host h.
func probeRemote(ctx context.Context, r *sdk.Request, h *remote) (map[string]any, error) {
	s := newSSHRun(r, h, "the probe")
	var out bytes.Buffer
	s.stdout = &out
	code, err := s.run(ctx, remoteScript(scriptProbe, s.nonce))
	if err != nil {
		return nil, err
	}
	// What a file the login shell reads printed comes first.
	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	lines = lines[max(0, len(lines)-4):]
	if code != 0 || len(lines) != 4 {
		return nil, sdk.Errorf(ReasonSSHFailed, fmt.Sprintf("the probe of %s on %s ended with exit code %d and printed %q", h.name, h.at(), code, out.String()))
	}
	return map[string]any{"os": goOS(lines[0]), "arch": goArch(lines[1]), "hostname": lines[2], "user": lines[3]}, nil
}

// goOS names the system that uname -s names as Go does.
func goOS(s string) string {
	if s == "SunOS" {
		return "solaris"
	}
	return strings.ToLower(s)
}

// goArch names the machine that uname -m names as Go does.
func goArch(m string) string {
	switch m {
	case "x86_64", "amd64":
		return "amd64"
	case "aarch64", "arm64":
		return "arm64"
	case "i386", "i486", "i586", "i686":
		return "386"
	}
	if strings.HasPrefix(m, "armv") {
		return "arm"
	}
	return m
}

// sshRun is one run of ssh.
type sshRun struct {
	r *sdk.Request
	h *remote
	// program names what runs, for messages.
	program string
	nonce   string
	// prompt is the prompt of sudo, or empty when sudo does not run.
	prompt string
	// env are the variables, which the script reads once it asks for them, and
	// input is what the program gets on standard input once it runs.
	env, input string
	// stdout takes the standard output instead of the log, if set.
	stdout io.Writer

	cmd    *exec.Cmd
	stdin  io.WriteCloser
	events chan sshEvent
	gone   chan struct{}

	// ready is set once the script asked for the variables, and running once
	// the program is about to start.
	ready    bool
	running  bool
	held     []byte
	sent     bool
	accepted bool
	fail     error
	abort    bool
}

type sshEvent struct {
	stream string
	data   []byte
	ended  bool
	err    error
}

func newSSHRun(r *sdk.Request, h *remote, program string) *sshRun {
	return &sshRun{r: r, h: h, program: program, nonce: "up1x-" + rand.Text(), events: make(chan sshEvent), gone: make(chan struct{})}
}

// run runs script on the Host and returns the exit code of the program,
// once it ran.
func (s *sshRun) run(ctx context.Context, script string) (int, error) {
	defer close(s.gone)
	path, err := findSSH()
	if err != nil {
		return 0, &sdk.Error{Code: sdk.CodeNotFound, Reason: ReasonSSHNotFound, Message: "install the OpenSSH client of the system to reach " + s.h.name + ": " + err.Error()}
	}
	var agent *identityAgent
	if s.h.identity != nil {
		key, err := s.r.ResolveSecret(ctx, *s.h.identity)
		if err != nil {
			return 0, err
		}
		if agent, err = serveIdentity(ctx, key); err != nil {
			return 0, invalid(ReasonInvalidIdentity, s.h.name+": ssh.identity: "+err.Error())
		}
		defer agent.Stop()
	}
	// The connection is closed by stop, so that ssh can be told first.
	cmd := exec.CommandContext(context.WithoutCancel(ctx), path, s.h.sshArgs(agent, remoteCommand)...) //nolint:gosec // ssh, with options of the plugin and a checked address
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if s.stdin, err = cmd.StdinPipe(); err != nil {
		return 0, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return 0, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return 0, err
	}
	if err := cmd.Start(); err != nil {
		return 0, &sdk.Error{Code: sdk.CodeInvalidInput, Reason: sdk.ReasonStartFailed, Message: "start ssh: " + err.Error()}
	}
	s.cmd = cmd
	stdin := s.stdin
	// It ends once sh has read it, or ssh has ended.
	go func() { _, _ = io.WriteString(stdin, script) }()
	var readers sync.WaitGroup
	readers.Go(func() { s.read("stdout", stdout) })
	readers.Go(func() { s.read("stderr", stderr) })
	go func() {
		readers.Wait()
		s.send(sshEvent{ended: true, err: cmd.Wait()})
	}()
	return s.wait(ctx)
}

func (s *sshRun) send(e sshEvent) {
	select {
	case s.events <- e:
	case <-s.gone:
	}
}

func (s *sshRun) read(stream string, r io.Reader) {
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			s.send(sshEvent{stream: stream, data: bytes.Clone(buf[:n])})
		}
		if err != nil {
			return
		}
	}
}

func (s *sshRun) wait(ctx context.Context) (int, error) {
	for {
		if s.abort {
			s.stop(false)
			return 0, s.fail
		}
		select {
		case <-ctx.Done():
			s.stop(s.running)
			return 0, ctx.Err()
		case e := <-s.events:
			switch {
			case e.ended:
				return s.finish(e.err)
			case e.stream == "stdout" && s.stdout != nil:
				_, _ = s.stdout.Write(e.data)
			case e.stream == "stdout":
				_ = s.r.Log("stdout", string(e.data))
			default:
				s.stderr(ctx, e.data)
			}
		}
	}
}

// stderr takes what came on standard error: what ssh, the login shell,
// the script and sudo say until the program runs, and the output of the
// program from then on. The prompt of sudo is looked for only once the script
// was given the variables, as sudo runs after that, and neither it nor a report
// of the script once the program runs, which could print them.
func (s *sshRun) stderr(ctx context.Context, data []byte) {
	if s.running {
		_ = s.r.Log("stderr", string(data))
		return
	}
	s.held = append(s.held, data...)
	tag := []byte(s.nonce + " ")
	for {
		i := bytes.Index(s.held, tag)
		if s.prompt != "" && s.fail == nil && s.ready {
			// What follows a report may be of the program.
			said, rest := s.held, []byte(nil)
			if i >= 0 {
				said, rest = s.held[:i], s.held[i:]
			}
			if before, after, ok := bytes.Cut(said, []byte(s.prompt)); ok {
				s.held = slices.Concat(before, after, rest)
				if err := s.asked(ctx); err != nil {
					s.fail = err
					// sudo reads the end of its input instead of a password, and
					// ends without running the program.
					_ = s.stdin.Close()
				}
				continue
			}
		}
		if i < 0 {
			break
		}
		j := bytes.IndexByte(s.held[i:], '\n')
		if j < 0 {
			break
		}
		word := string(s.held[i+len(tag) : i+j])
		before, rest := bytes.Clone(s.held[:i]), bytes.Clone(s.held[i+j+1:])
		if s.sent && !s.accepted {
			// What sudo runs reports, so sudo took the password. Without it the
			// kernel only asks for the password again next time.
			s.accepted = true
			_ = s.r.PrivilegeAccepted(ctx)
		}
		switch {
		case word == reportRun:
			s.started(before, rest)
			return
		case word == reportEnv && !s.ready:
			s.ready = true
			s.write(s.env, false)
		case s.fail == nil:
			s.fail = s.report(word)
		}
		s.held = slices.Concat(before, rest)
	}
	s.held = s.held[max(0, len(s.held)-maxHeld):]
}

// write sends text, which the script or the program reads, and then the end of
// the input when last is set.
func (s *sshRun) write(text string, last bool) {
	stdin := s.stdin
	// It ends when it was all read, or ssh has ended.
	go func() {
		_, _ = io.WriteString(stdin, text)
		if last {
			_ = stdin.Close()
		}
	}()
}

// started notes that the program is about to run, and sends its input: before is
// what came on standard error until then, rest what came after.
func (s *sshRun) started(before, rest []byte) {
	s.running, s.held = true, nil
	if s.fail != nil {
		s.abort = true
		return
	}
	s.write(s.input, true)
	if text := bytes.TrimLeft(before, "\n"); len(text) > 0 {
		_ = s.r.Log("stderr", string(text))
	}
	if len(rest) > 0 {
		_ = s.r.Log("stderr", string(rest))
	}
}

// asked answers sudo, which asks for a password.
func (s *sshRun) asked(ctx context.Context) error {
	switch {
	case !s.r.Privilege.Password:
		return &sdk.Error{
			Code: sdk.CodeDenied, Reason: sdk.ReasonSudoPasswordRequired,
			Message: "sudo on " + s.h.name + " asks for a password, and the Host says it takes none; nothing ran",
		}
	case s.sent:
		return &sdk.Error{Code: sdk.CodeDenied, Reason: sdk.ReasonSudoPasswordWrong, Message: "sudo on " + s.h.name + " refused the password"}
	}
	pw, err := s.r.ResolvePrivilege(ctx)
	if err != nil {
		return err
	}
	if strings.ContainsAny(pw, "\n\x00") {
		return &sdk.Error{Code: sdk.CodeDenied, Reason: sdk.ReasonSudoPasswordWrong, Message: "the password holds a line break, which sudo cannot read"}
	}
	s.sent = true
	// An error here means that ssh has ended, which says why itself.
	_, _ = io.WriteString(s.stdin, pw+"\n")
	return nil
}

// report returns the error that a report of the script stands for.
func (s *sshRun) report(word string) error {
	at := s.h.at()
	switch word {
	case reportShell:
		return invalid(ReasonLoginShellNotPOSIX, "the login shell of "+at+" is not a POSIX shell, so arguments would not reach the program as they are; make it sh, bash, dash, ksh, zsh or another POSIX shell")
	case reportRoot:
		return &sdk.Error{Code: sdk.CodeDenied, Reason: ReasonRemoteRoot, Message: at + " is root (user id 0), and the action runs with privilege user, so nothing ran; log in as another user, or use exec-root"}
	case reportNoID:
		return sdk.Errorf(ReasonSSHFailed, "id -u did not tell the user id of "+at+", so nothing ran")
	case reportNoSetpriv:
		return &sdk.Error{Code: sdk.CodeDenied, Reason: ReasonSetprivNotFound, Message: "setpriv (util-linux) is in no folder of " + at + " where up1x looks for it (" + toolDirs + "), and without it a program could gain privileges there, so nothing ran; install util-linux, use exec-root, or give the action privilege root"}
	case reportNotFound:
		return invalid(sdk.ReasonStartFailed, "start "+s.program+" on "+s.h.name+": not found")
	case reportNoBecome:
		return &sdk.Error{Code: sdk.CodeNotFound, Reason: sdk.ReasonSudoNotFound, Message: s.h.method + " is in no folder of " + at + " where up1x looks for it: " + toolDirs}
	}
	if tool, ok := strings.CutPrefix(word, reportNoTool); ok {
		return &sdk.Error{Code: sdk.CodeNotFound, Reason: ReasonRemoteToolNotFound, Message: tool + " is in no folder of " + at + " where up1x looks for it (" + toolDirs + "), so nothing ran"}
	}
	return sdk.Errorf(ReasonSSHFailed, "the command of up1x on "+at+" reported "+word)
}

// finish returns how the run ended, once ssh has.
func (s *sshRun) finish(err error) (int, error) {
	_ = s.stdin.Close()
	code := 0
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		code = exit.ExitCode()
	} else if err != nil {
		return 0, fmt.Errorf("run ssh: %w", err)
	}
	switch {
	case s.running:
		return code, nil
	case s.fail != nil:
		return 0, s.fail
	}
	return 0, s.failure(code)
}

// failure returns why ssh ended with code before the program ran, as what
// came on standard error says.
func (s *sshRun) failure(code int) error {
	text := string(s.held)
	has := func(parts ...string) bool {
		return slices.ContainsFunc(parts, func(p string) bool { return strings.Contains(text, p) })
	}
	switch {
	case has("REMOTE HOST IDENTIFICATION HAS CHANGED", "Host key for "):
		return &sdk.Error{Code: sdk.CodeDenied, Reason: ReasonHostKeyChanged, Message: "the host key of " + s.h.address + " is not the one known_hosts holds for it, so nothing ran; if the machine changed its key, replace the line in known_hosts yourself"}
	case has("host key is known for", "Host key verification failed"):
		return &sdk.Error{Code: sdk.CodeDenied, Reason: ReasonHostKeyUnknown, Message: "the host key of " + s.h.address + " is in no known_hosts of " + whoAmI() + ", so nothing ran; up1x never adds one: add it yourself, for example by logging in with ssh once as that user"}
	case has("Permission denied ("):
		return &sdk.Error{Code: sdk.CodeDenied, Reason: ReasonSSHAuthFailed, Message: "ssh could not log in as " + s.h.at() + ": " + lastLine(text)}
	}
	if s.h.method == "doas" && s.prompt == "" && has("doas: ") {
		if has("Authentication required", "Authentication failed") {
			return &sdk.Error{Code: sdk.CodeDenied, Reason: sdk.ReasonSudoPasswordRequired, Message: "doas on " + s.h.name + " asks for a password, which it cannot read from up1x; add nopass to its rule in doas.conf"}
		}
		return &sdk.Error{Code: sdk.CodeDenied, Reason: sdk.ReasonSudoNotAllowed, Message: "doas on " + s.h.name + " does not run " + s.program + ": " + lastLine(text)}
	}
	if s.prompt != "" {
		if e := sdk.SudoError(text, s.program); e != nil {
			e.Message = "on " + s.h.name + ": " + e.Message
			return e
		}
	}
	if code == 255 {
		return sdk.Errorf(ReasonSSHFailed, "ssh to "+s.h.at()+" failed: "+lastLine(text))
	}
	return invalid(ReasonLoginShellNotPOSIX, fmt.Sprintf("the login shell of %s did not run the command of up1x (exit code %d: %s); it must be a POSIX shell", s.h.at(), code, lastLine(text)))
}

// stop closes the connection: ssh is asked to end, and killed 2s later.
// A program on the Host that ignores the end of its connection may go on,
// which the log says when it ran.
func (s *sshRun) stop(ran bool) {
	pid := s.cmd.Process.Pid
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	if !s.drain(2 * time.Second) {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		s.drain(2 * time.Second)
	}
	_ = s.stdin.Close()
	if ran {
		_ = s.r.Log("stderr", "\nthe connection to "+s.h.name+" was closed; a program there that ignores that may still run\n")
	}
}

// drain throws away the output until ssh has ended, for at most d, and
// reports whether it has.
func (s *sshRun) drain(d time.Duration) bool {
	deadline := time.NewTimer(d)
	defer deadline.Stop()
	for {
		select {
		case e := <-s.events:
			if e.ended {
				return true
			}
		case <-deadline.C:
			return false
		}
	}
}

// lastLine returns the last line of text that is not empty.
func lastLine(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// whoAmI names the user the plugin runs as, whose known_hosts ssh reads.
func whoAmI() string {
	u, err := user.Current()
	if err != nil {
		return fmt.Sprintf("the user with id %d", os.Getuid())
	}
	return fmt.Sprintf("%s (home %s)", u.Username, u.HomeDir)
}
