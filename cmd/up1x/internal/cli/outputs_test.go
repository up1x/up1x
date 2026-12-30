package cli_test

import (
	"strings"
	"testing"

	"github.com/up1x/up1x/cmd/up1x/internal/cli"
)

func TestRunPrintsWhatARunGaveWhenItsProgramPrintedNothing(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	const machine = "pkgs/machines/defs/machine.yaml"
	const outputs = "{ type: object, additionalProperties: true }, " +
		"outputs: { type: object, properties: { url: { type: string }, text: { type: string }, exitCode: { type: integer }, token: { type: string, x-up1x-sensitive: true } } }"
	w.write(machine, strings.NewReplacer("{ name: run, inputs: "+inputs, "{ name: run, inputs: "+outputs, "{ name: risky, inputs: "+inputs, "{ name: risky, inputs: "+outputs).Replace(files()[machine]), 0o600)
	w.must("trust")
	w.must("apply")
	for name, tt := range map[string]struct {
		with []string
		want string
	}{
		"outputs":                             {[]string{"outputs={url: 'http://a'}"}, "url: http://a\n"},
		"an exit code alone":                  {[]string{"outputs={exitCode: 0}"}, ""},
		"outputs, with a program that prints": {[]string{"do=log", "lines=[hi]"}, "hi\n"},
	} {
		args := []string{"run", "machine/m1"}
		for _, kv := range tt.with {
			args = append(args, "--with", kv)
		}
		if r := w.must(args...); r.stdout != tt.want || !strings.Contains(r.stderr, "Machine/m1 run Succeeded") {
			t.Errorf("%s: run = %q %q, want %q", name, r.stdout, r.stderr, tt.want)
		}
	}
	r := w.must("run", "machine/m1", "--with", "outputs={token: hunter2-secret}")
	if strings.Contains(r.stdout+r.stderr, "hunter2") || !strings.HasPrefix(r.stdout, "token:\n") || !strings.Contains(r.stdout, "secret: ") || !strings.Contains(r.stdout, "key: ") {
		t.Errorf("run = %q %q, want a reference to the sensitive output", r.stdout, r.stderr)
	}
	// Who approves a Run is shown what it gave as who runs it is.
	for _, terminal := range []bool{false, true} {
		for given, want := range map[string]string{"outputs={url: 'http://a', token: hunter2-secret}": "url: http://a\n", "do=log": "hi\n"} {
			run := w.awaited(w.up1x(opts{}, "run", "machine/m1", "risky", "--with", given, "--with", "lines=[hi]"))
			r := w.up1x(opts{terminal: terminal, stdin: "y\n"}, "approve", run)
			if r.code != 0 || !strings.HasSuffix(r.stdout, want) || strings.HasPrefix(r.stdout, "token:\n") != strings.HasPrefix(given, "outputs") ||
				strings.Contains(r.stdout, "hunter2") || !strings.Contains(r.stderr, "Machine/m1 risky Succeeded") || strings.Contains(r.stderr, question) != terminal {
				t.Errorf("approve of %s, at a terminal %t = %d %q %q, want %q alone on standard output", given, terminal, r.code, r.stdout, r.stderr, want)
			}
		}
	}
	if r := w.up1x(opts{}, "run", "machine/m1", "--with", "do=fail"); r.code != cli.ExitFailed || r.stdout != "" {
		t.Errorf("run that fails = %d %q, want nothing on standard output", r.code, r.stdout)
	}
	if r := w.must("run", "machine/m1", "--dry-run"); r.stdout != "" {
		t.Errorf("run --dry-run = %q, want nothing on standard output", r.stdout)
	}
}

func TestACommandAboutAnObjectThatIsNotThereNamesTheOneThatIsMeant(t *testing.T) {
	t.Parallel()
	w := newStoppable(t)
	w.machines("webserver: { size: 1 }")
	w.must("apply")
	for _, args := range [][]string{
		{"run", "machine/websrver"},
		{"get", "machine/webserver1"},
		{"get", "m/webservr", "--rendered"},
		{"stop", "machine/wbserver"},
		{"delete", "machine/webserve"},
		{"history", "machine/webservers"},
		{"adopt", "machine/ebserver"},
	} {
		if r := w.up1x(opts{}, args...); r.code != cli.ExitUsage || !strings.Contains(r.stderr, "; did you mean machine/webserver?\n") {
			t.Errorf("up1x %v = %d %q, want machine/webserver suggested", args, r.code, r.stderr)
		}
	}
	if r := w.up1x(opts{}, "run", "machine/other"); r.code != cli.ExitUsage || strings.Contains(r.stderr, "did you mean") {
		t.Errorf("run of nothing like it = %d %q, want no suggestion", r.code, r.stderr)
	}
}
