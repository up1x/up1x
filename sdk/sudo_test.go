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
	"testing"
	"time"
)

// fakeSudo stands in for sudo: it writes its arguments, one a line, to the
// file args in its folder, and takes the password "right", up to three
// times. With the file nopasswd it takes none, and with the file fork it
// runs the program as a child, as sudo mostly does, not in its place.
const fakeSudo = `#!/bin/sh
dir=${0%/*}
printf '%s\n' "$@" >>"$dir/args"
while [ $# -gt 0 ]; do
	case $1 in
	-p) prompt=$2; shift 2 ;;
	--) shift; break ;;
	*) shift ;;
	esac
done
tries=0
while [ ! -e "$dir/nopasswd" ]; do
	[ $tries -lt 3 ] || { echo "sudo: 3 incorrect password attempts" >&2; exit 1; }
	printf '%s' "$prompt" >&2
	IFS= read -r pw || { printf '\nsudo: no password was provided\n' >&2; exit 1; }
	printf '%s\n' "$pw" >>"$dir/typed"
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

// sudoWorld is a PATH with a fake sudo, and the kernel end of a plugin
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
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	s := NewServer(Info{Name: "test", Kinds: []string{"Widget"}})
	s.Action("Widget", "root", func(ctx context.Context, r *Request) (*Result, error) {
		code, err := Sudo(ctx, r, c)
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
	line = strings.Replace(line, `"privilege":"user"`, `"privilege":"root"`, 1)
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
			if strings.Contains(o.stdout+o.stderr, args[3]) {
				t.Errorf("the prompt is in the log: %+v", o)
			}
		})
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
		if e := sudoError(tt.text, "p"); e != nil {
			got = e.Reason
		}
		if got != tt.want {
			t.Errorf("sudoError(%q) = %q, want %q", tt.text, got, tt.want)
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
	if i < 0 || procs[i].ppid != os.Getppid() || !strings.Contains(strings.Join(procs[i].args, " "), filepath.Base(os.Args[0])) {
		t.Errorf("this process is not among the processes as it is (index %d of %d)", i, len(procs))
	}
}
