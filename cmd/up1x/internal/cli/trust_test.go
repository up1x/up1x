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
		data, err := os.ReadFile(filepath.Join(w.home(), "cfg", "up1x", "trust.yaml"))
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
	w.write(pkg, strings.Replace(files()[pkg], "actions: true }", "actions: true }, permissions: [privileged]", 1), 0o600)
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
