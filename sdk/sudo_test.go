package sdk

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// fakeSudo stands in for sudo: it writes its arguments, one a line, to the
// file args in its folder, and takes the password "right", up to three
// times. With the file nopasswd it takes none, and with the file fork it
// runs the program as a child, as sudo mostly does, not in its place.
//
// Before it asks, it writes a lot with the file noisy, and with the file
// helper it waits for a child that is not the program, as for a slow check
// of who the user is. With the file die it is killed once it has read the
// password. With the file nokill it refuses /bin/kill, as sudoers does
// that lets the user run only some programs.
const fakeSudo = `#!/bin/sh
dir=${0%/*}
printf '%s\n' "$@" >>"$dir/args"
[ -e "$dir/noisy" ] && head -c 100000 /dev/zero | tr '\0' x >&2
while [ $# -gt 0 ]; do
	case $1 in
	-p) prompt=$2; shift 2 ;;
	--) shift; break ;;
	*) shift ;;
	esac
done
case $1 in /bin/kill)
	[ -e "$dir/nokill" ] && { echo "Sorry, user $(id -un) is not allowed to execute '$*' as root on host." >&2; exit 1; }
	exec "$@" ;;
esac
[ -e "$dir/helper" ] && sleep 4
tries=0
while [ ! -e "$dir/nopasswd" ]; do
	[ $tries -lt 3 ] || { echo "sudo: 3 incorrect password attempts" >&2; exit 1; }
	printf '%s' "$prompt" >&2
	IFS= read -r pw || { printf '\nsudo: no password was provided\n' >&2; exit 1; }
	printf '%s\n' "$pw" >>"$dir/typed"
	[ -e "$dir/die" ] && kill -9 $$
	[ "$pw" = right ] && break
	echo "Sorry, try again." >&2
	tries=$((tries + 1))
done
if [ -e "$dir/fork" ]; then
	"$@"
	exit $?
fi
exec "$@"
`

// sudoWorld is a folder with a fake sudo, which Sudo runs in place of the
// one of the system, and the kernel end of a plugin
// whose one action runs a program through Sudo.
type sudoWorld struct {
	t   *testing.T
	dir string
	k   *kernel
	// password is the answer to secret/resolve, and given what the invoke
	// says of it.
	password string
	given    bool
	// onAccepted runs when the plugin reports privilege/accepted.
	onAccepted func()
}

func newSudoWorld(t *testing.T, c SudoCommand, files ...string) *sudoWorld {
	t.Helper()
	return newSudoWorldOn(t, realSystem(), c, files...)
}

func newSudoWorldOn(t *testing.T, sys sudoSystem, c SudoCommand, files ...string) *sudoWorld {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root runs programs without sudo")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "sudo"), []byte(fakeSudo), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fake := filepath.Join(dir, "sudo")
	sys.sudo = func() (string, error) { return fake, nil }
	s := NewServer(Info{Name: "test", Kinds: []string{"Widget"}})
	s.Action("Widget", "root", func(ctx context.Context, r *Request) (*Result, error) {
		code, err := runSudo(ctx, r, c, sys)
		if err != nil {
			return nil, err
		}
		return &Result{Outputs: map[string]any{"exitCode": json.Number(itoa(code))}}, nil
	})
	return &sudoWorld{t: t, dir: dir, k: start(t, s), password: "right", given: true}
}

// sudoOutcome is what one invoke of the action did.
type sudoOutcome struct {
	code, reason string
	// asked and accepted count the calls for the password.
	asked, accepted int
	stdout, stderr  string
}

func (w *sudoWorld) invoke() sudoOutcome {
	w.t.Helper()
	line := invoke(1, "tok", "root", `{}`)
	const user = `"privilege":"user"`
	if strings.Count(line, user) != 1 || !strings.HasSuffix(line, "}}") {
		w.t.Fatalf("invoke = %s, want one %s in it", line, user)
	}
	line = strings.Replace(line, user, `"privilege":"root"`, 1)
	w.k.send(line[:len(line)-2] + fmt.Sprintf(`,"privilege":{"password":%t}}}`, w.given))
	var o sudoOutcome
	for {
		m := w.k.recv()
		p, _ := m["params"].(map[string]any)
		switch m["method"] {
		case "run/log":
			if p["stream"] == "stdout" {
				o.stdout += p["data"].(string)
			} else {
				o.stderr += p["data"].(string)
			}
		case "secret/resolve":
			o.asked++
			if p["privilege"] != true {
				w.t.Errorf("secret/resolve params = %v, want privilege", p)
			}
			v, _ := jsonv2.Marshal(w.password)
			w.k.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%v,"result":{"value":%s}}`, m["id"], v))
		case "privilege/accepted":
			o.accepted++
			if w.onAccepted != nil {
				w.onAccepted()
			}
			w.k.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%v,"result":{}}`, m["id"]))
		default:
			if e, ok := m["error"].(map[string]any); ok {
				o.reason, _ = e["data"].(map[string]any)["reason"].(string)
				return o
			}
			o.code = fmt.Sprint(m["result"].(map[string]any)["outputs"].(map[string]any)["exitCode"])
			return o
		}
	}
}

// file returns the content of a file of the fake sudo, or "".
func (w *sudoWorld) file(name string) string {
	data, err := os.ReadFile(filepath.Join(w.dir, name))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		w.t.Fatal(err)
	}
	return string(data)
}

func TestSudoGivesThePasswordAndThenTheInputOfTheProgram(t *testing.T) {
	for _, files := range [][]string{nil, {"fork"}} {
		t.Run(strings.Join(files, ","), func(t *testing.T) {
			w := newSudoWorld(t, SudoCommand{
				Argv: []string{"sh", "-c", `echo "$TOKEN"; cat`}, Stdin: "first line\nsecond\n",
				Env: map[string]string{"TOKEN": "s3cret-token", "B": "b"},
			}, files...)
			o := w.invoke()
			if o.reason != "" || o.code != "0" || o.stdout != "s3cret-token\nfirst line\nsecond\n" {
				t.Errorf("outcome = %+v", o)
			}
			if o.asked != 1 || o.accepted != 1 {
				t.Errorf("asked %d times and accepted %d, want one each", o.asked, o.accepted)
			}
			args := strings.Split(w.file("args"), "\n")
			if len(args) < 7 || !slices.Equal(args[:3], []string{"-k", "-S", "-p"}) || len(args[3]) < 20 ||
				args[4] != "--preserve-env=B,TOKEN" || args[5] != "--" || args[6] != "sh" {
				t.Errorf("arguments of sudo = %q", args)
			}
			if all := w.file("args"); strings.Contains(all, "right") || strings.Contains(all, "s3cret-token") {
				t.Errorf("arguments of sudo hold a secret: %q", all)
			}
			if all := o.stdout + o.stderr; strings.Contains(all, args[3]) || strings.Contains(all, "right") {
				t.Errorf("the prompt or the password is in the log: %+v", o)
			}
		})
	}
}

func TestAProgramThatPrintsThePromptOfSudoIsNotGivenThePassword(t *testing.T) {
	// The program reads the prompt from the arguments of sudo, which ran
	// it without a password, and writes it on its standard error.
	w := newSudoWorld(t, SudoCommand{
		Argv:  []string{"sh", "-c", `set -- $(ps -o args= -p $PPID); printf '%s' "$6" >&2; IFS= read -r l; printf '%s\n' "$l"`},
		Stdin: "first line\n",
	}, "nopasswd", "fork")
	o := w.invoke()
	if o.reason != "" || o.code != "0" || o.stdout != "first line\n" || o.asked != 0 {
		t.Errorf("outcome = %+v, want the first line of the input and no password asked", o)
	}
	if args := strings.Split(w.file("args"), "\n"); len(args) < 4 || !strings.Contains(o.stderr, args[3]) {
		t.Errorf("stderr %q, want the prompt the program wrote", o.stderr)
	}
}

func TestSudoLogsACharacterThatTheProgramWritesInTwoPieces(t *testing.T) {
	w := newSudoWorld(t, SudoCommand{Argv: []string{"sh", "-c", `printf 'a\303'; sleep 0.2; printf '\251b\377c'`}})
	if o := w.invoke(); o.reason != "" || o.stdout != "aéb\uFFFDc" {
		t.Errorf("outcome = %+v, want aéb, U+FFFD and c", o)
	}
}

func TestSudoGivesTheOutputToWhoAsksForIt(t *testing.T) {
	var out strings.Builder
	w := newSudoWorld(t, SudoCommand{Argv: []string{"/bin/sh", "-c", "cat; echo err >&2"}, Stdin: "in", Stdout: &out})
	if o := w.invoke(); o.code != "0" || out.String() != "in" || o.stdout != "" || !strings.Contains(o.stderr, "err\n") {
		t.Errorf("Sudo = %+v and %q, want standard output alone out of the log", o, out.String())
	}
}

func TestSudoWithoutAPasswordLeavesTheInputWhole(t *testing.T) {
	w := newSudoWorld(t, SudoCommand{Argv: []string{"cat"}, Stdin: "first line\nsecond\n"}, "nopasswd")
	o := w.invoke()
	if o.code != "0" || o.stdout != "first line\nsecond\n" || o.asked != 0 || o.accepted != 0 {
		t.Errorf("outcome = %+v, want the whole input and no password", o)
	}
	if args := w.file("args"); strings.Contains(args, "preserve-env") {
		t.Errorf("arguments of sudo = %q, want no preserve-env without variables", args)
	}
}

func TestAWrongPasswordNeverRunsTheProgramNorReadsItsInput(t *testing.T) {
	ran := filepath.Join(t.TempDir(), "ran")
	w := newSudoWorld(t, SudoCommand{Argv: []string{"touch", ran}, Stdin: "right\n"})
	w.password = "wrong"
	o := w.invoke()
	if o.reason != ReasonSudoPasswordWrong || o.accepted != 0 {
		t.Errorf("outcome = %+v, want %s", o, ReasonSudoPasswordWrong)
	}
	if typed := w.file("typed"); typed != "wrong\n" {
		t.Errorf("sudo was given %q, want only the password once", typed)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the program ran")
	}
}

func TestSudoThatAsksForAPasswordTheRunWasNotGiven(t *testing.T) {
	ran := filepath.Join(t.TempDir(), "ran")
	w := newSudoWorld(t, SudoCommand{Argv: []string{"touch", ran}, Stdin: "right\n"})
	w.given = false
	if o := w.invoke(); o.reason != ReasonSudoPasswordRequired || o.asked != 0 {
		t.Errorf("outcome = %+v, want %s without asking the kernel", o, ReasonSudoPasswordRequired)
	}
	if typed := w.file("typed"); typed != "" {
		t.Errorf("sudo was given %q, want nothing", typed)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the program ran")
	}
}

func TestAPasswordWithALineBreakIsNotGivenToSudo(t *testing.T) {
	w := newSudoWorld(t, SudoCommand{Argv: []string{"cat"}})
	w.password = "right\nrest of the password"
	if o := w.invoke(); o.reason != ReasonSudoPasswordWrong || o.stdout != "" {
		t.Errorf("outcome = %+v, want %s", o, ReasonSudoPasswordWrong)
	}
	if typed := w.file("typed"); typed != "" {
		t.Errorf("sudo was given %q, want nothing", typed)
	}
}

func TestAnAcceptedPasswordIsReportedWhileASilentProgramRuns(t *testing.T) {
	for _, files := range [][]string{nil, {"fork"}} {
		t.Run(strings.Join(files, ","), func(t *testing.T) {
			end := filepath.Join(t.TempDir(), "end")
			w := newSudoWorld(t, SudoCommand{Argv: []string{"sh", "-c", `until [ -e "$0" ]; do sleep 0.05; done; exit 7`, end}}, files...)
			w.onAccepted = func() {
				if err := os.WriteFile(end, nil, 0o600); err != nil {
					t.Error(err)
				}
			}
			if o := w.invoke(); o.code != "7" || o.accepted != 1 {
				t.Errorf("outcome = %+v, want exit code 7 after the report", o)
			}
		})
	}
}

func TestACancelledRunStopsTheProgram(t *testing.T) {
	w := newSudoWorld(t, SudoCommand{Argv: []string{"sleep", "600"}}, "fork")
	w.onAccepted = func() {
		w.k.send(`{"jsonrpc":"2.0","method":"action/cancel","params":{"runToken":"tok","reason":"stop"}}`)
	}
	begin := time.Now()
	if o := w.invoke(); o.reason != ReasonCancelled || strings.Contains(o.stderr, "did not end") {
		t.Errorf("outcome = %+v, want %s", o, ReasonCancelled)
	}
	if d := time.Since(begin); d > 20*time.Second {
		t.Errorf("stopping took %s", d)
	}
}

func TestOnlyAProgramOfRootThatSurelyEndedAtItsTimeoutIsSaidToHaveEnded(t *testing.T) {
	const ignores = `trap '' TERM; while :; do sleep 0.1; done`
	for name, tt := range map[string]struct {
		argv []string
		why  string
		want string
	}{
		"it ends with SIGTERM":  {[]string{"sleep", "600"}, "Timeout", ReasonTimeout},
		"it has to be killed":   {[]string{"sh", "-c", ignores}, "Timeout", ReasonCancelled},
		"a person cancelled it": {[]string{"sleep", "600"}, "Cancelled", ReasonCancelled},
	} {
		t.Run(name, func(t *testing.T) {
			w := newSudoWorldOn(t, quickSystem(false), SudoCommand{Argv: tt.argv}, "fork")
			w.onAccepted = func() {
				// The trap is set by then.
				time.Sleep(200 * time.Millisecond)
				w.k.send(`{"jsonrpc":"2.0","method":"action/cancel","params":{"runToken":"tok","reason":"` + tt.why + `"}}`)
			}
			if o := w.invoke(); o.reason != tt.want {
				t.Errorf("outcome = %+v, want %s", o, tt.want)
			}
		})
	}
}

// quickSystem waits less than the helper and the prompts of the fake sudo
// last, but as long as it takes for the processes, which a busy machine lists slowly.
// When blind, it sees no processes.
func quickSystem(blind bool) sudoSystem {
	sys := realSystem()
	sys.settle, sys.stopGrace, sys.stopLook = 1500*time.Millisecond, time.Second, time.Minute
	if blind {
		sys.processes = func(context.Context) ([]process, error) { return nil, nil }
	}
	return sys
}

func TestInputIsNeverSentBeforeTheProgramIsSeen(t *testing.T) {
	for name, blind := range map[string]bool{"a slow helper": false, "processes that are hidden": true} {
		t.Run(name, func(t *testing.T) {
			ran := filepath.Join(t.TempDir(), "ran")
			// The input would pass for the password.
			w := newSudoWorldOn(t, quickSystem(blind), SudoCommand{Argv: []string{"touch", ran}, Stdin: "right\n"}, "helper")
			o := w.invoke()
			if o.reason != ReasonSudoFailed || o.accepted != 0 {
				t.Errorf("outcome = %+v, want %s", o, ReasonSudoFailed)
			}
			if typed := w.file("typed"); typed != "" {
				t.Errorf("sudo read %q as a password", typed)
			}
			if _, err := os.Stat(ran); err == nil {
				t.Error("the program ran")
			}
		})
	}
}

func TestThePasswordWaitsWhileTheProcessesCannotBeSeen(t *testing.T) {
	// The program could have printed the prompt itself: until the
	// processes are seen no password goes, and none once the plugin gives up
	// telling.
	for name, blind := range map[string]bool{"seen": false, "hidden": true} {
		t.Run(name, func(t *testing.T) {
			w := newSudoWorldOn(t, quickSystem(blind), SudoCommand{Argv: []string{"true"}}, "fork")
			o := w.invoke()
			if blind {
				if o.reason != ReasonSudoFailed || o.asked != 0 || w.file("typed") != "" {
					t.Errorf("outcome = %+v, typed %q, want %s without a password", o, w.file("typed"), ReasonSudoFailed)
				}
				return
			}
			if o.code != "0" || o.asked != 1 || w.file("typed") != "right\n" {
				t.Errorf("outcome = %+v, typed %q", o, w.file("typed"))
			}
		})
	}
}

func TestAHelperThatEndsInTimeDoesNotFailTheRun(t *testing.T) {
	w := newSudoWorld(t, SudoCommand{Argv: []string{"cat"}, Stdin: "first line\n"}, "helper")
	if o := w.invoke(); o.code != "0" || o.stdout != "first line\n" || o.accepted != 1 || w.file("typed") != "right\n" {
		t.Errorf("outcome = %+v, typed %q", o, w.file("typed"))
	}
}

func TestSudoThatAsksAfterItsInputWasClosed(t *testing.T) {
	for _, blind := range []bool{false, true} {
		w := newSudoWorldOn(t, quickSystem(blind), SudoCommand{Argv: []string{"cat"}}, "helper")
		if o := w.invoke(); o.reason != ReasonSudoFailed || o.asked != 0 {
			t.Errorf("blind %t: outcome = %+v, want %s", blind, o, ReasonSudoFailed)
		}
	}
}

func TestAProgramThatCannotBeSeen(t *testing.T) {
	for name, tt := range map[string]struct {
		script         string
		stdin          string
		code, reason   string
		stdout, stderr string
	}{
		// Its standard input ends, so that it does not wait for ever, and
		// its output goes to the log.
		"that succeeds":   {script: "cat; echo out; echo err >&2; sleep 2.5; echo more >&2", code: "0", stdout: "out\n", stderr: "err\nmore\n"},
		"that fails":      {script: "sleep 2.5; exit 7", code: "7"},
		"that gets input": {script: "cat", stdin: "x\n", reason: ReasonSudoFailed},
	} {
		t.Run(name, func(t *testing.T) {
			w := newSudoWorldOn(t, quickSystem(true), SudoCommand{Argv: []string{"sh", "-c", tt.script}, Stdin: tt.stdin}, "fork", "nopasswd")
			o := w.invoke()
			if o.code != tt.code || o.reason != tt.reason || o.asked != 0 || o.stdout != tt.stdout || o.stderr != tt.stderr {
				t.Errorf("outcome = %+v, want %+v", o, tt)
			}
		})
	}
}

func TestAProgramThatPrintsThePromptOfSudoUnseenIsNotGivenThePassword(t *testing.T) {
	// Its input ends without a line, also when it prints that so late that the plugin has
	// closed it.
	w := newSudoWorldOn(t, quickSystem(true), SudoCommand{
		Argv: []string{"sh", "-c", `set -- $(ps -o args= -p $PPID); printf '%s' "$6" >&2; IFS= read -r l && printf '%s\n' "$l"`},
	}, "nopasswd", "fork")
	if o := w.invoke(); o.reason != ReasonSudoFailed || o.asked != 0 || o.stdout != "" {
		t.Errorf("outcome = %+v, want %s without a password", o, ReasonSudoFailed)
	}
}

func TestAPasswordIsNotReportedWhenSudoIsKilled(t *testing.T) {
	w := newSudoWorld(t, SudoCommand{Argv: []string{"true"}}, "die")
	if o := w.invoke(); o.asked != 1 || o.accepted != 0 || o.code == "0" {
		t.Errorf("outcome = %+v, want the password given and not reported", o)
	}
}

func TestSudoThatWritesTooMuchIsNotTheProgram(t *testing.T) {
	w := newSudoWorld(t, SudoCommand{Argv: []string{"cat"}, Stdin: "right\n"}, "noisy")
	if o := w.invoke(); o.reason != ReasonSudoFailed || o.accepted != 0 || o.stdout != "" {
		t.Errorf("reason %s, accepted %d, stdout %q, want %s", o.reason, o.accepted, o.stdout, ReasonSudoFailed)
	}
	if typed := w.file("typed"); typed != "" {
		t.Errorf("sudo read %q as a password", typed)
	}
}

func TestOnlyTheGroupOfTheRunIsKilledAsRoot(t *testing.T) {
	for name, tt := range map[string]struct {
		// change is what happened to the processes by the second look at a
		// cancelled Run.
		change func([]process) ([]process, error)
		kills  bool
	}{
		"the same group": {func(ps []process) ([]process, error) { return ps, nil }, true},
		"another process has the id": {func(ps []process) ([]process, error) {
			for i := range ps {
				ps[i].start = "later " + ps[i].start
			}
			return ps, nil
		}, false},
		"the processes are hidden": {func([]process) ([]process, error) { return nil, errNotSeen }, false},
	} {
		t.Run(name, func(t *testing.T) {
			sys := quickSystem(false)
			var cancelled atomic.Bool
			var looks atomic.Int32
			sys.processes = func(ctx context.Context) ([]process, error) {
				ps, err := processes(ctx)
				if err == nil && cancelled.Load() && looks.Add(1) > 1 {
					return tt.change(ps)
				}
				return ps, err
			}
			w := newSudoWorldOn(t, sys, SudoCommand{Argv: []string{"sh", "-c", `trap '' TERM; while :; do sleep 0.1; done`}}, "fork")
			w.onAccepted = func() {
				// The trap is set by then.
				time.Sleep(200 * time.Millisecond)
				cancelled.Store(true)
				w.k.send(`{"jsonrpc":"2.0","method":"action/cancel","params":{"runToken":"tok","reason":"stop"}}`)
			}
			o := w.invoke()
			if o.reason != ReasonCancelled {
				t.Errorf("outcome = %+v, want %s", o, ReasonCancelled)
			}
			if killed := strings.Contains(w.file("args"), "/bin/kill"); killed != tt.kills {
				t.Errorf("killed through sudo = %t, want %t", killed, tt.kills)
			}
			if said := strings.Contains(o.stderr, "was not killed as root"); said == tt.kills {
				t.Errorf("log = %q, want it to say so only when nothing was killed", o.stderr)
			}
		})
	}
}

func TestTheLogSaysWhyAProgramWasNotKilledAsRoot(t *testing.T) {
	for name, tt := range map[string]struct {
		files []string
		why   string
	}{
		"sudoers allows no kill": {[]string{"fork", "nokill"}, "sudoers does not let the user run /bin/kill as root"},
		"no password":            {[]string{"fork", "nopasswd"}, "sudo asked for no password, which kill through sudo would need"},
	} {
		t.Run(name, func(t *testing.T) {
			// The program lets go of the output of sudo, so that sudo is seen
			// to end, and it is left alone in its group, as it would be as
			// root. It ends with the folder of the test, and by itself when the test
			// was killed.
			running := filepath.Join(t.TempDir(), "running")
			w := newSudoWorldOn(t, quickSystem(false), SudoCommand{Argv: []string{
				"sh", "-c", `trap '' TERM; exec >/dev/null 2>&1 </dev/null; touch "$0"; i=0; while [ -e "$0" ] && [ $i -lt 1200 ]; do sleep 0.1; i=$((i + 1)); done`, running,
			}}, tt.files...)
			go func() {
				for _, err := os.Stat(running); err != nil; _, err = os.Stat(running) {
					if t.Context().Err() != nil {
						return
					}
					time.Sleep(50 * time.Millisecond)
				}
				w.k.send(`{"jsonrpc":"2.0","method":"action/cancel","params":{"runToken":"tok","reason":"stop"}}`)
			}()
			o := w.invoke()
			if o.reason != ReasonCancelled || !strings.Contains(o.stderr, "did not end when it was stopped") || !strings.Contains(o.stderr, tt.why) {
				t.Errorf("outcome = %+v, want the log to say %q", o, tt.why)
			}
		})
	}
}

func TestAStopKeepsItsTimeWhenListingTheProcessesIsSlow(t *testing.T) {
	// Once the Run is cancelled, each list of the processes takes 5s.
	sys := realSystem()
	var cancelled atomic.Bool
	sys.processes = func(ctx context.Context) ([]process, error) {
		if cancelled.Load() {
			time.Sleep(5 * time.Second)
		}
		return processes(ctx)
	}
	w := newSudoWorldOn(t, sys, SudoCommand{Argv: []string{"sh", "-c", `trap '' TERM; while :; do sleep 0.1; done`}}, "fork")
	var at atomic.Int64
	w.onAccepted = func() {
		time.Sleep(200 * time.Millisecond)
		cancelled.Store(true)
		at.Store(time.Now().UnixNano())
		w.k.send(`{"jsonrpc":"2.0","method":"action/cancel","params":{"runToken":"tok","reason":"stop"}}`)
	}
	o := w.invoke()
	// The kernel kills the plugin 10s after action/cancel.
	if took := time.Since(time.Unix(0, at.Load())); o.reason != ReasonCancelled || took > 8*time.Second {
		t.Errorf("outcome = %+v %s after action/cancel, want Cancelled well within 10s", o, took)
	}
}

func TestWhatSudoSaidIsLoggedWhenItIsStopped(t *testing.T) {
	// The words have to come before Sudo gives up, which a busy machine may take long for.
	sys := quickSystem(true)
	sys.settle = 5 * time.Second
	w := newSudoWorldOn(t, sys, SudoCommand{Argv: []string{"sh", "-c", "echo last words >&2; sleep 600"}, Stdin: "x\n"}, "fork", "nopasswd")
	o := w.invoke()
	if o.reason != ReasonSudoFailed || o.stderr != "last words\n" {
		t.Errorf("outcome = %+v, want what was held of standard error, without prompt and password", o)
	}
}

func TestSudoIsOnlyForARunWithPrivilegeRoot(t *testing.T) {
	_, err := Sudo(t.Context(), &Request{}, SudoCommand{Argv: []string{"true"}})
	if e, ok := errors.AsType[*Error](err); !ok || e.Code != CodeDenied {
		t.Errorf("Sudo of a user Run = %v, want a denial", err)
	}
}

func TestSudoRefusesNamesThatNameNoVariable(t *testing.T) {
	for _, name := range []string{"", "A,B", "A=B"} {
		_, err := Sudo(t.Context(), &Request{Privilege: &Privilege{}}, SudoCommand{Argv: []string{"true"}, Env: map[string]string{name: "x"}})
		if e, ok := errors.AsType[*Error](err); !ok || e.Reason != "InvalidEnvName" {
			t.Errorf("Sudo with the variable %q = %v, want InvalidEnvName", name, err)
		}
	}
}

func TestSudoErrors(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ text, want string }{
		{"sudo: sorry, you are not allowed to set the following environment variables: A", ReasonSudoEnvDenied},
		{"tono is not in the sudoers file.", ReasonSudoNotAllowed},
		{"tono is not in the sudoers file.  This incident will be reported.", ReasonSudoNotAllowed},
		{"Sorry, user rudi is not allowed to execute '/usr/bin/cat /etc/shadow' as root on web.", ReasonSudoNotAllowed},
		{"Sorry, user rudi may not run sudo on web.", ReasonSudoNotAllowed},
		{"sudo: 1 incorrect password attempt", ReasonSudoPasswordWrong},
		{"sudo: nosuch: command not found", ReasonStartFailed},
		{`sudo: The "no new privileges" flag is set, which prevents sudo from running as root.`, ReasonSudoFailed},
		{"sudo: unable to resolve host web: Name or service not known\nsudo: a surprise", ReasonSudoFailed},
		{"sudo: unable to resolve host web: Name or service not known\nls: no such file", ""},
		{"", ""},
	} {
		got := ""
		if e := SudoError(tt.text, "p"); e != nil {
			got = e.Reason
		}
		if got != tt.want {
			t.Errorf("SudoError(%q) = %q, want %q", tt.text, got, tt.want)
		}
	}
}

func TestUnderSudo(t *testing.T) {
	t.Parallel()
	const marker = "up1x-MARK:"
	sudo := []string{"sudo", "-k", "-p", marker, "--", "/usr/bin/cat", "-"}
	argv := []string{"/usr/bin/cat", "-"}
	self := process{pid: 10, ppid: 1, args: sudo}
	for name, tt := range map[string]struct {
		procs  []process
		argv   []string
		runs   bool
		others []int
		err    error
	}{
		"sudo alone":         {procs: []process{self, {pid: 11, ppid: 1, args: argv}}, argv: argv},
		"no sudo in sight":   {procs: []process{{pid: 11, ppid: 1, args: argv}}, argv: argv, err: errNotSeen},
		"sudo became it":     {procs: []process{{pid: 10, ppid: 1, args: []string{"anything"}}}, argv: argv, runs: true},
		"sudo has ended":     {procs: []process{{pid: 10, ppid: 1}}, argv: argv},
		"a child":            {procs: []process{self, {pid: 11, ppid: 10, args: argv}}, argv: argv, runs: true},
		"below its monitor":  {procs: []process{self, {pid: 12, ppid: 11, args: argv}, {pid: 11, ppid: 10, args: sudo}}, argv: argv, runs: true},
		"joined arguments":   {procs: []process{self, {pid: 11, ppid: 10, args: []string{"/usr/bin/cat -"}}}, argv: argv, runs: true},
		"a helper":           {procs: []process{self, {pid: 11, ppid: 10, args: []string{"/usr/sbin/unix_chkpwd", "budi", "nullok"}}}, argv: argv, others: []int{11}},
		"a helper has ended": {procs: []process{self, {pid: 11, ppid: 10}}, argv: argv},
		"a script": {
			procs: []process{self, {pid: 11, ppid: 10, args: []string{"/bin/sh", "/opt/x", "a"}}},
			argv:  []string{"/opt/x", "a"}, runs: true,
		},
		"env became it": {
			procs: []process{self, {pid: 11, ppid: 10, args: []string{"python3", "-"}}},
			argv:  []string{"/usr/bin/env", "python3", "-"}, runs: true,
		},
		"joined, with its interpreter": {
			procs: []process{self, {pid: 11, ppid: 10, args: []string{"/bin/sh -e /opt/x a\\012b"}}},
			argv:  []string{"/opt/x", "a\nb"}, runs: true,
		},
		"joined, from the PATH of sudo": {
			procs: []process{self, {pid: 11, ppid: 10, args: []string{"/bin/sh /usr/sbin/x a"}}},
			argv:  []string{"x", "a"}, runs: true,
		},
		"env -i A=b became it": {
			procs: []process{self, {pid: 11, ppid: 10, args: []string{"python3", "-"}}},
			argv:  []string{"/usr/bin/env", "-i", "A=b", "python3", "-"}, runs: true,
		},
		"a helper named as the last argument": {
			procs: []process{self, {pid: 11, ppid: 10, args: []string{"/sbin/helper"}}},
			argv:  []string{"/bin/echo", "/opt/helper"}, others: []int{11},
		},
		"a helper with the last argument": {
			procs: []process{self, {pid: 11, ppid: 10, args: []string{"b"}}},
			argv:  []string{"/bin/echo", "a", "b"}, others: []int{11},
		},
		"a helper of the same name elsewhere": {
			procs: []process{self, {pid: 11, ppid: 10, args: []string{"/lib/pam/check", "a"}}},
			argv:  []string{"/opt/check", "a"}, others: []int{11},
		},
		"joined, a helper that ends alike": {
			procs: []process{self, {pid: 11, ppid: 10, args: []string{"/sbin/helper xcat"}}},
			argv:  []string{"cat"}, others: []int{11},
		},
		"far more arguments than an interpreter has": {
			procs: []process{self, {pid: 11, ppid: 10, args: []string{"/sbin/helper", "x", "y", "/opt/x"}}},
			argv:  []string{"/opt/x"}, others: []int{11},
		},
	} {
		runs, others, err := underSudo(tt.procs, 10, marker, tt.argv)
		if runs != tt.runs || !slices.Equal(others, tt.others) || !errors.Is(err, tt.err) {
			t.Errorf("%s: underSudo = %t, %v, %v", name, runs, others, err)
		}
	}
}

func TestProcessesHoldThisOne(t *testing.T) {
	t.Parallel()
	procs, err := processes(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(procs, func(p process) bool { return p.pid == os.Getpid() })
	if i < 0 || procs[i].ppid != os.Getppid() || procs[i].pgid != syscall.Getpgrp() || procs[i].start == "" || !strings.Contains(strings.Join(procs[i].args, " "), filepath.Base(os.Args[0])) {
		t.Errorf("this process is not among the processes as it is (index %d of %d)", i, len(procs))
	}
}
