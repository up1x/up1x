package cli_test

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/up1x/up1x/cmd/up1x/internal/cli"
)

func TestAWorkspaceWhoseAgentsAreTrustedSaysSo(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	record := func() string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(w.home(), ".up1x", "trust.yaml"))
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return string(data)
	}
	// told checks whether status and doctor say that an agent counts as the user.
	told := func(when string, want bool) {
		t.Helper()
		const line = "an agent at the command line counts as you in this workspace; up1x trust --agents=false stops that\n"
		if r := w.must("status"); strings.HasPrefix(r.stdout, line) != want {
			t.Errorf("%s: status = %q, want it told first: %t", when, r.stdout, want)
		}
		if r := w.up1x(opts{}, "doctor"); strings.Contains(r.stdout, "note: "+line) != want {
			t.Errorf("%s: doctor = %q, want it noted: %t", when, r.stdout, want)
		}
	}
	w.must("trust")
	told("trusted without a word of it", false)
	before := record()
	for _, args := range [][]string{{"trust", "--agents"}, {"trust", "--agents=true"}, {"trust", "--agents=false"}} {
		if r := w.up1x(opts{env: []string{"UP1X_AGENT=1"}}, args...); r.code != cli.ExitDenied || !strings.Contains(r.stderr, "AgentCannotTrust") || record() != before {
			t.Errorf("up1x %v of an agent = %d %q, want it refused and trust.yaml as it was", args, r.code, r.stderr)
		}
	}
	if r := w.up1x(opts{}, "trust", "--agents=maybe"); r.code != cli.ExitUsage || record() != before {
		t.Errorf("trust --agents=maybe = %d %q, want it refused", r.code, r.stderr)
	}
	told("an agent tried", false)

	if r := w.must("trust", "--agents"); !strings.Contains(r.stdout, "counts as you") {
		t.Errorf("trust --agents printed %q, want what it means", r.stdout)
	}
	told("turned on", true)
	w.must("apply")
	if r := w.must("trust", "-o", "json"); !strings.Contains(r.stdout, `"agents":true`) {
		t.Errorf("trust -o json = %s, want agents", r.stdout)
	}
	told("applied and trusted again", true)
	if r := w.must("trust", "--agents=false"); !strings.Contains(r.stdout, "no longer counts as you") {
		t.Errorf("trust --agents=false printed %q, want what it means", r.stdout)
	}
	told("turned off", false)
}

func TestATrustedAgentIsAskedAboutWhatThePersonIsAskedAbout(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	const def = "pkgs/machines/defs/machine.yaml"
	d := files()[def]
	for action, traits := range map[string]string{
		"apply":  "effect: write, reversibility: reversible, idempotent: true, privilege: user, runsPrograms: true",
		"run":    "effect: write, privilege: user, runsPrograms: true",
		"exec":   "effect: write, reversibility: reversible, privilege: root, runsPrograms: false",
		"remove": "effect: write, privilege: user, runsPrograms: false",
	} {
		d = regexp.MustCompile("(name: "+action+", .*traits: ){.*} }").ReplaceAllString(d, "${1}{ "+traits+" } }")
	}
	w.write(def, d, 0o600)
	const pkg = "pkgs/machines/up1x-package.yaml"
	w.write(pkg, strings.Replace(files()[pkg], "permissions: [", "permissions: [privileged, ", 1), 0o600)
	// file declares the Machines, each with size.
	names := []string{"m1", "asked", "denied", "of-agent", "of-trusted", "of-person"}
	file := func(size int) {
		t.Helper()
		out := "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/machines]\npolicies:\n" +
			"  - { name: asks, kind: Machine, action: run, if: \"object.metadata.name == 'asked'\", approve: owner }\n" +
			"  - { name: denies, kind: Machine, action: run, if: \"object.metadata.name == 'denied'\", deny: never }\n"
		for _, name := range names {
			out += fmt.Sprintf("%s%s }\nspec: { size: %d }\n", machine, name, size)
		}
		w.write("up1x.yaml", out, 0o600)
	}
	size := 1
	file(size)
	w.must("trust")
	w.must("apply")

	agent := []string{"UP1X_AGENT=1"}
	// as checks how each command ends for who, and freed how the ones do that only an
	// agent is asked about.
	as := func(who string, env []string, freed int) {
		t.Helper()
		size++
		file(size)
		ends := func(want int, args ...string) {
			t.Helper()
			if r := w.up1x(opts{env: env}, args...); r.code != want {
				t.Errorf("up1x %v of %s = %d %q %q, want %d", args, who, r.code, r.stdout, r.stderr, want)
			}
		}
		ends(freed, "run", "machine/m1")
		ends(freed, "apply")
		ends(cli.ExitAwaiting, "run", "machine/m1", "risky")
		ends(cli.ExitAwaiting, "run", "machine/m1", "exec")
		ends(cli.ExitAwaiting, "run", "machine/asked")
		ends(cli.ExitDenied, "run", "machine/denied")
		// Nobody says that what goes can be brought back.
		names = slices.DeleteFunc(names, func(n string) bool { return n == "of-"+who })
		file(size)
		ends(cli.ExitAwaiting, "apply")
		w.must("get", "machine/of-"+who)
	}
	as("agent", agent, cli.ExitAwaiting)
	w.must("trust", "--agents")
	as("trusted", agent, cli.ExitSucceeded)
	as("person", nil, cli.ExitSucceeded)

	// It confirms no Package either.
	w.write("pkgs/more/up1x-package.yaml", "package: { name: more, version: 1.0.0 }\n", 0o600)
	data, err := os.ReadFile(filepath.Join(w.dir, "up1x.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	w.write("up1x.yaml", strings.Replace(string(data), "[./pkgs/machines]", "[./pkgs/machines, ./pkgs/more]", 1), 0o600)
	if r := w.up1x(opts{env: agent}, "apply"); r.code != cli.ExitDenied || !strings.Contains(r.stderr, "AgentCannotTrust") {
		t.Errorf("apply of a new Package by a trusted agent = %d %q, want it refused", r.code, r.stderr)
	}
}

func TestARunThatWaitsForAnApprovalKeepsWaitingOnceAgentsAreTrusted(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	const def = "pkgs/machines/defs/machine.yaml"
	w.write(def, strings.Replace(files()[def], "runsPrograms: false", "runsPrograms: true", 3), 0o600)
	w.must("trust")
	w.must("apply")
	agent := opts{env: []string{"UP1X_AGENT=1"}}
	run := w.awaited(w.up1x(agent, "run", "machine/m1", "--with", "succeedAt=1"))
	phase := func(want string) {
		t.Helper()
		if r := w.must("get", "run/"+run, "-o", "json"); !strings.Contains(r.stdout, `"phase":"`+want+`"`) {
			t.Errorf("the Run is %s, want it %s", r.stdout, want)
		}
	}
	w.must("trust", "--agents")
	phase("AwaitingInput")
	w.stopKernel()
	phase("AwaitingInput")
	if r := w.up1x(agent, "run", "machine/m1", "--with", "succeedAt=1"); r.code != cli.ExitSucceeded {
		t.Errorf("another Run of the trusted agent = %d %q, want it to run at once", r.code, r.stderr)
	}
	w.must("approve", run)
	phase("Succeeded")
	// What an agent wrote and chose while it was trusted is asked about again later.
	w.must("trust", "--agents=false")
	if r := w.up1x(agent, "run", "machine/m1", "--with", "succeedAt=1"); r.code != cli.ExitAwaiting {
		t.Errorf("a Run of the agent that is trusted no longer = %d %q, want it to wait", r.code, r.stderr)
	}
}

func TestAnApplyAtATerminalAsksWhetherToTrustTheWorkspace(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	record, lock := filepath.Join(w.home(), ".up1x", "trust.yaml"), filepath.Join(w.dir, "up1x.lock")
	read := func(file string) string {
		t.Helper()
		data, err := os.ReadFile(file)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return string(data)
	}
	const question = "Trust it as it is now? [y/N] "
	yes := opts{terminal: true, stdin: "y\n"}

	// Neither an agent nor a dry run nor a command without a terminal is asked.
	for _, tc := range []struct {
		o    opts
		args []string
	}{
		{opts{stdin: "y\n"}, []string{"apply"}},
		{opts{terminal: true, stdin: "y\n", env: []string{"UP1X_AGENT=1"}}, []string{"apply"}},
		{yes, []string{"apply", "--dry-run"}},
	} {
		r := w.up1x(tc.o, tc.args...)
		if r.code != cli.ExitDenied || strings.Contains(r.stdout+r.stderr, question) || !strings.Contains(r.stderr, "WorkspaceNotTrusted") ||
			!strings.Contains(r.stderr, "run up1x trust") || !strings.Contains(r.stderr, "a rule under trust in config.yaml") || !strings.Contains(r.stderr, "- ./pkgs/machines\n") {
			t.Errorf("%v with %+v = %d %q %q, want it refused with both ways to trust it", tc.args, tc.o, r.code, r.stdout, r.stderr)
		}
	}
	never := "you have not trusted the workspace " + w.dir + " on this machine yet\nits files install Packages, whose programs run on this machine:\n  ./pkgs/machines\n" + question
	if r := w.up1x(opts{terminal: true, stdin: "n\n"}, "apply"); r.code != cli.ExitFailed || r.stdout != never {
		t.Errorf("apply answered with no = %d %q %q, want the question alone", r.code, r.stdout, r.stderr)
	}
	if read(record) != "" || read(lock) != "" {
		t.Errorf("a no left trust.yaml %q and up1x.lock %q", read(record), read(lock))
	}
	r := w.up1x(yes, "apply")
	if r.code != 0 || !strings.HasPrefix(r.stdout, never) || strings.Count(r.stdout, "[y/N]") != 1 || !strings.Contains(r.stdout, "the workspace "+w.dir+" is trusted\n") || !strings.Contains(r.stdout, "Succeeded") {
		t.Errorf("apply answered with yes = %d %q %q, want one question, the table and the apply", r.code, r.stdout, r.stderr)
	}
	trusted := read(record)
	if trusted == "" || read(lock) == "" {
		t.Error("a yes wrote no trust.yaml or up1x.lock")
	}
	if r := w.up1x(opts{terminal: true}, "apply"); r.code != 0 || strings.Contains(r.stdout, question) {
		t.Errorf("the next apply = %d %q %q, want no question", r.code, r.stdout, r.stderr)
	}

	w.write("up1x.lock", strings.Replace(read(lock), "version: 1.0.0", "version: 1.0.1", 1), 0o600)
	changed := "the up1x.lock of the workspace " + w.dir + " on this machine changed outside up1x since you trusted it\n"
	if r := w.up1x(opts{terminal: true, stdin: "\n"}, "apply"); r.code != cli.ExitFailed || !strings.HasPrefix(r.stdout, changed) || read(record) != trusted {
		t.Errorf("apply with a changed lock = %d %q %q, want the question and trust.yaml as it was", r.code, r.stdout, r.stderr)
	}
	if r := w.up1x(yes, "apply", "-o", "json"); r.code != 0 || !strings.HasPrefix(r.stdout, "{") || !strings.Contains(r.stderr, changed) {
		t.Errorf("apply -o json = %d %q %q, want the answer alone on standard output", r.code, r.stdout, r.stderr)
	}
}

func TestALockedApplyNeverAsksForTrust(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	lock, record := filepath.Join(w.dir, "up1x.lock"), filepath.Join(w.home(), ".up1x", "trust.yaml")
	refused := func(when string) {
		t.Helper()
		before, _ := os.ReadFile(lock)
		trusted, _ := os.ReadFile(record)
		r := w.up1x(opts{terminal: true, stdin: "y\n"}, "apply", "--locked")
		if r.code != cli.ExitDenied || strings.Contains(r.stdout, "[y/N]") || !strings.Contains(r.stderr, "run up1x trust") {
			t.Errorf("%s: apply --locked = %d %q %q, want it refused without a question", when, r.code, r.stdout, r.stderr)
		}
		after, _ := os.ReadFile(lock)
		if now, _ := os.ReadFile(record); string(after) != string(before) || string(now) != string(trusted) {
			t.Errorf("%s: up1x.lock is %q after %q, and trust.yaml %q after %q", when, after, before, now, trusted)
		}
	}
	refused("without a lock file")
	w.must("trust")
	data, err := os.ReadFile(lock)
	if err != nil {
		t.Fatal(err)
	}
	w.write("up1x.lock", strings.Replace(string(data), "version: 1.0.0", "version: 0.9.0", 1), 0o600)
	refused("with one that is out of date")
}

func TestAWorkspaceThatChangesDuringTheQuestionIsAskedAboutAgain(t *testing.T) {
	w := newWSInProcess(t)
	w.write("pkgs/more/up1x-package.yaml", "package: { name: more, version: 1.0.0 }\n", 0o600)
	entry := files()["up1x.yaml"]
	change := func(to string) {
		w.write("up1x.yaml", strings.Replace(entry, "[./pkgs/machines]", to, 1), 0o600)
	}
	const both = "[./pkgs/machines, ./pkgs/more]"
	record := filepath.Join(w.home(), ".up1x", "trust.yaml")
	r := w.up1x(opts{terminal: true, in: &answers{func() string { change(both); return "y" }, func() string { return "n" }}}, "apply")
	if r.code != cli.ExitFailed || strings.Count(r.stdout, "[y/N]") != 2 || !strings.HasSuffix(r.stdout, "\n  ./pkgs/machines\n  ./pkgs/more\nTrust it as it is now? [y/N] ") {
		t.Errorf("apply = %d %q %q, want the second question to show both Packages", r.code, r.stdout, r.stderr)
	}
	if _, err := os.Stat(record); err == nil {
		t.Error("trust.yaml is there after a no")
	}
	if r := w.up1x(opts{terminal: true, in: &answers{func() string { change("[./pkgs/machines]"); return "y" }, func() string { return "y" }}}, "apply"); r.code != 0 || strings.Count(r.stdout, "[y/N]") != 2 {
		t.Errorf("apply = %d %q %q, want it done after the second yes", r.code, r.stdout, r.stderr)
	}
}

func TestAWorkspaceThatARuleTrustsNeedsNoTerminal(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	if r := w.must("status"); !strings.Contains(r.stdout, "is not trusted on this machine yet") {
		t.Errorf("status = %q, want it to say that the workspace is not trusted", r.stdout)
	}
	config := filepath.Join(w.home(), ".up1x", "config.yaml")
	for _, tc := range []struct {
		config string
		code   int
		want   string
	}{
		{"trust:\n  - { name: home, path: shop, allow: true }\n", cli.ExitFailed, "config.yaml:2:"},
		{"trust: [{ name: home, path: ~/other/**, allow: true }]\n", cli.ExitDenied, "WorkspaceNotTrusted"},
		{"trust: [{ name: home, path: ~/*, packages: [], allow: true }]\n", cli.ExitSucceeded, ""},
	} {
		if err := os.WriteFile(config, []byte(tc.config), 0o600); err != nil {
			t.Fatal(err)
		}
		if r := w.up1x(opts{}, "apply"); r.code != tc.code || !strings.Contains(r.stderr, tc.want) {
			t.Errorf("apply with %q = %d %q, want %d and %q", tc.config, r.code, r.stderr, tc.code, tc.want)
		}
	}
	if r := w.must("audit", "export"); !strings.Contains(r.stdout, `"trust":{"rule":"home"}`) {
		t.Errorf("the audit log is %q, want the name of the rule", r.stdout)
	}
}

func TestStatusCountsARuleOnlyForThePackagesItNames(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	const not = "is not trusted on this machine yet"
	w.config("trust: [{ name: home, path: ~/**, packages: [\"github.com/acme/**\"], allow: true }]\n")
	if r := w.must("status"); strings.Contains(r.stdout, not) {
		t.Errorf("status = %q, want the rule to count for a workspace with local Packages", r.stdout)
	}
	entry := files()["up1x.yaml"]
	w.write("up1x.yaml", strings.Replace(entry, "[./pkgs/machines]", "[github.com/evil/tool@^1]", 1), 0o600)
	if r := w.must("status"); !strings.Contains(r.stdout, not) {
		t.Errorf("status = %q, want it to say that the workspace is not trusted", r.stdout)
	}
	w.write("up1x.yaml", "up1x: [\n", 0o600)
	if r := w.up1x(opts{}, "status"); !strings.Contains(r.stdout, not) {
		t.Errorf("status = %d %q %q with files that cannot be read, want it to say that the workspace is not trusted", r.code, r.stdout, r.stderr)
	}
}

func TestAPasswordInThePackagesIsNeverPrinted(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	const password = "hunter2-token"
	w.write("up1x.yaml", strings.Replace(files()["up1x.yaml"], "[./pkgs/machines]", "[\"git+https://me:"+password+"@example.com/y@main\"]", 1), 0o600)
	for _, terminal := range []bool{false, true} {
		r := w.up1x(opts{terminal: terminal, stdin: "y\n"}, "apply")
		if r.code != cli.ExitUsage || strings.Contains(r.stdout+r.stderr, password) || !strings.Contains(r.stderr, "holds no password") {
			t.Errorf("apply, at a terminal %t, = %d %q %q, want 2 without the password", terminal, r.code, r.stdout, r.stderr)
		}
	}
}
