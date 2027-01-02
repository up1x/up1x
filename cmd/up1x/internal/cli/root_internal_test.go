package cli

import (
	"bytes"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// everyCommand returns each command of up1x by its path.
func everyCommand() map[string]*cobra.Command {
	all := map[string]*cobra.Command{}
	var walk func(*cobra.Command)
	walk = func(c *cobra.Command) {
		all[c.CommandPath()] = c
		for _, sub := range c.Commands() {
			walk(sub)
		}
	}
	t := &tree{env: &Env{Stdout: io.Discard, Stderr: io.Discard}, f: &flags{}}
	walk(t.root())
	return all
}

// CommandsWithOutput returns the path of every command that takes -o json or yaml, for the
// tests that run them in a workspace.
func CommandsWithOutput() (paths []string) {
	for path, c := range everyCommand() {
		// The -o of up1x package build is a folder.
		if o := c.Flags().Lookup("output"); o != nil && o.Value.Type() == "func" {
			paths = append(paths, path)
		}
	}
	slices.Sort(paths)
	return paths
}

// nowhere makes an empty folder, which has no workspace, the home of the user
// and the folder that up1x runs in, and returns it.
func nowhere(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	for _, name := range []string{"UP1X_HOME", "XDG_RUNTIME_DIR", "UP1X_FILE", "UP1X_CONTEXT"} {
		t.Setenv(name, "")
	}
	t.Chdir(dir)
	return dir
}

// call runs up1x with args. A kernel cannot be started.
func call(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = Run(t.Context(), &Env{
		Args: args, Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errOut, Version: "1.0.0", Program: "/nowhere/up1x",
	})
	return code, out.String(), errOut.String()
}

func TestTheHelpOfEveryCommandNeedsNoWorkspaceAndNoKernel(t *testing.T) {
	dir := nowhere(t)
	for path, c := range everyCommand() {
		if c.Short == "" || c.Example == "" {
			t.Errorf("%s has the summary %q and the example %q, want both", path, c.Short, c.Example)
		}
		about := c.Short
		if c.Long != "" {
			about = c.Long
		}
		words := strings.Fields(path)[1:]
		for _, args := range [][]string{append(slices.Clone(words), "--help"), append(slices.Clone(words), "-h"), append([]string{"help"}, words...)} {
			code, out, errOut := call(t, args...)
			if code != ExitSucceeded || errOut != "" || !strings.Contains(out, about) || !strings.Contains(out, c.Example) {
				t.Errorf("up1x %s = %d %q %q, want 0 with the summary and an example", strings.Join(args, " "), code, out, errOut)
			}
		}
		c.LocalFlags().VisitAll(func(f *pflag.Flag) {
			if f.Usage == "" {
				t.Errorf("%s does not explain --%s", path, f.Name)
			}
		})
	}
	// Alone, up1x shows its help too.
	if code, out, _ := call(t); code != ExitSucceeded || !strings.Contains(out, "Everyday commands:\n  apply") {
		t.Errorf("up1x = %d %q, want 0 and its commands, with the everyday ones first", code, out)
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Errorf("the help left %v, %v; want nothing", left, err)
	}
}

func TestTheSpecificationHasEveryCommand(t *testing.T) {
	spec, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "spec", "cli.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, table, _ := strings.Cut(string(spec), "\n## Commands\n")
	table, _, _ = strings.Cut(table, "\n## ")
	// The words of a command end at its first argument or flag.
	command := regexp.MustCompile("`(up1x(?: [a-z][a-z-]*)*)")
	told := map[string]bool{program: true}
	for line := range strings.Lines(table) {
		cell, _, _ := strings.Cut(strings.ReplaceAll(strings.TrimPrefix(line, "| "), `\|`, " "), " | ")
		for _, m := range command.FindAllStringSubmatch(cell, -1) {
			told[m[1]] = true
		}
	}
	made := map[string]bool{}
	for path, c := range everyCommand() {
		// A command that only holds others does nothing alone.
		if !c.HasSubCommands() || slices.Contains([]string{program, "up1x run", "up1x kernel", "up1x serve"}, path) {
			made[path] = true
		}
	}
	if !maps.Equal(told, made) {
		for path := range told {
			if !made[path] {
				t.Errorf("spec/cli.md has %s, which up1x has not", path)
			}
		}
		for path := range made {
			if !told[path] {
				t.Errorf("up1x has %s, which spec/cli.md has not", path)
			}
		}
	}
}

func TestAWrongCallIsAUsageError(t *testing.T) {
	nowhere(t)
	for _, tc := range []struct {
		args string
		want string
	}{
		{"aply", "Did you mean this?\n\tapply\n"},
		{"aply --dry-run", "Did you mean this?\n\tapply\n"},
		{"help aply", "Did you mean this?\n\tapply\n"},
		{"store bakup x", "Did you mean this?\n\tbackup\n"},
		{"kernel restrat", "Did you mean this?\n\trestart\n"},
		{"serve token lst", "Did you mean this?\n\tlist\n"},
		{"help store bakup", "Did you mean this?\n\tbackup\n"},
		{"store", "usage: up1x store backup|fork|relink|restore; "},
		{"-- apply", "up1x takes no arguments after --"},
		{"--bogus", "✗ unknown flag: --bogus; see up1x --help\n"},
		{"--dry-run apply", "✗ unknown flag: --dry-run; see up1x --help\n"},
		{"-o json", "-o goes with a command, or with --version"},
		{"--version -o table", "-o takes json or yaml, not \"table\""},
		{"--", "up1x takes no arguments after --"},
		{"--version --", "up1x takes no arguments after --"},
		{"--version -- x", "up1x takes no arguments after --"},
		{"help --", "help takes no arguments after --"},
		{"help -- apply", "help takes no arguments after --"},
		{"apply --bogus", "apply: unknown flag: --bogus"},
		{"apply -dry-run", "unknown shorthand flag: 'd'"},
		{"apply extra", "usage: up1x apply [flags]"},
		{"apply -- x", "apply takes no arguments after --"},
		{"apply --", "apply takes no arguments after --"},
		{"run retry x -- y", "run retry takes no arguments after --"},
		{"apply -o table", "-o takes json or yaml, not \"table\""},
		{"apply --wait never", "--wait takes a duration"},
		{"apply --wait=-1s", "--wait takes a duration"},
		{"apply --prune=perhaps", "invalid argument \"perhaps\""},
		{"apply --context=", "--context takes the name of a context"},
		{"--build", "✗ --build is not supported yet"},
		{"get --build runs", "get: --build is not supported yet: the plugin of a Package from git comes from a release"},
		{"apply -C", "flag needs an argument: 'C'"},
		{"get", "usage: up1x get <kind>[/<name>] [flags]"},
		{"run", "usage: up1x run [<kind>/]<name> [<action>]"},
		{"run -- df", "usage: up1x run [<kind>/]<name> [<action>]"},
		{"kernel --uninstall", "unknown flag: --uninstall"},
		{"kernel restart --service", "unknown flag: --service"},
		{"kernel --context team", "--context cannot be given"},
		{"completion tcsh", "invalid argument \"tcsh\""},
	} {
		code, out, errOut := call(t, strings.Fields(tc.args)...)
		if tc.args == "-o json" {
			out, errOut = "", "✗ "+out
		}
		if code != ExitUsage || out != "" || !strings.HasPrefix(errOut, "✗ ") || !strings.Contains(errOut, tc.want) {
			t.Errorf("up1x %s = %d %q %q, want 2 with %q on standard error", tc.args, code, out, errOut, tc.want)
		}
	}
	// What the API does not answer is not printed with -o, and only a command
	// that waits for Runs takes --wait.
	for path, c := range everyCommand() {
		words := strings.Fields(path)[1:]
		if o := c.Flags().Lookup("output"); o == nil {
			if code, _, errOut := call(t, append(slices.Clone(words), "-o", "json")...); code != ExitUsage {
				t.Errorf("%s -o json = %d %q, want 2", path, code, errOut)
			}
		}
	}
	for _, path := range []string{"up1x init", "up1x completion", "up1x login", "up1x secret set", "up1x store backup", "up1x audit export", "up1x mcp"} {
		if everyCommand()[path].Flags().Lookup("output") != nil {
			t.Errorf("%s takes -o, want it refused", path)
		}
	}
}

func TestTheVersionIsPrintedAsItsCommandDoes(t *testing.T) {
	nowhere(t)
	for _, format := range [][]string{nil, {"-o", "json"}, {"--output=yaml"}} {
		_, want, _ := call(t, append([]string{"version"}, format...)...)
		if code, out, errOut := call(t, append([]string{"--version"}, format...)...); code != ExitSucceeded || out != want || errOut != "" {
			t.Errorf("up1x --version %v = %d %q %q, want 0 and %q", format, code, out, errOut, want)
		}
		if code, out, _ := call(t, append(format, "--version")...); code != ExitSucceeded || out != want {
			t.Errorf("up1x %v --version = %d %q, want 0 and %q", format, code, out, want)
		}
	}
}

// parsed returns the flags that the command line args gives, without running it.
func parsed(t *testing.T, args ...string) *flags {
	t.Helper()
	tr := &tree{env: &Env{Stdout: io.Discard, Stderr: io.Discard}, f: &flags{}}
	cmd, rest, err := tr.root().Find(args)
	if err != nil {
		t.Fatalf("%q: %v", args, err)
	}
	if err := cmd.ParseFlags(rest); err != nil {
		t.Fatalf("%q: %v", args, err)
	}
	if err := cmd.ValidateArgs(cmd.Flags().Args()); err != nil {
		t.Fatalf("%q: %v", args, err)
	}
	tr.take(cmd, cmd.Flags().Args())
	return tr.f
}

func TestFlagsComeBeforeAndAfterTheCommand(t *testing.T) {
	for _, line := range []string{
		"-C /w -f x.yaml -g get svc/web -o json", "get -C /w -f x.yaml -g svc/web -o=json", "get svc/web --output json -g -f=x.yaml -C/w", "--directory /w --file x.yaml get --global -ojson svc/web",
		"-o json -C /w -f x.yaml -g get svc/web", "--output json get svc/web -C /w -f x.yaml -g",
	} {
		f := parsed(t, strings.Fields(line)...)
		if f.dir != "/w" || f.file != "x.yaml" || !f.global || f.output != "json" || !slices.Equal(f.args, []string{"svc/web"}) {
			t.Errorf("up1x %s gives %+v", line, f)
		}
	}
	if f := parsed(t, "--context", "team", "get", "runs"); f.context != "team" {
		t.Errorf("--context before the command gives %q", f.context)
	}
	if !parsed(t, "apply").prune || parsed(t, "apply", "--prune=false").prune {
		t.Error("apply prunes unless --prune=false is given")
	}
	if f := parsed(t, "package", "build", "-o", "out", "-f", "p.yaml"); f.out != "out" || f.output != "" || f.file != "p.yaml" {
		t.Errorf("package build -o out gives %+v, want the folder", f)
	}
	// A value with a comma is one value, and what follows -- is passed on as it is.
	f := parsed(t, "run", "m/m1", "exec", "--with", "a=[1,2]", "--with", "b=x,y", "--", "df", "-h", "--", "--with")
	if !slices.Equal(f.with, []string{"a=[1,2]", "b=x,y"}) || !slices.Equal(f.args, []string{"m/m1", "exec"}) || !slices.Equal(f.afterDash, []string{"df", "-h", "--", "--with"}) {
		t.Errorf("run gives %+v", f)
	}
	if f := parsed(t, "run", "m/m1", "--"); !f.dashed || f.afterDash == nil || len(f.afterDash) != 0 {
		t.Errorf("run with nothing after -- gives %#v, want arguments, of which there are none", f.afterDash)
	}
	// An action may have the name of a command under run.
	if f := parsed(t, "run", "m/m1", "retry"); !slices.Equal(f.args, []string{"m/m1", "retry"}) {
		t.Errorf("run m/m1 retry gives %+v", f)
	}
}

func TestTheScriptsOfCompletionAreMade(t *testing.T) {
	nowhere(t)
	for _, shell := range []string{"bash", "zsh", "fish", "powershell"} {
		code, out, errOut := call(t, "completion", shell)
		if code != ExitSucceeded || errOut != "" || !strings.Contains(out, "up1x") {
			t.Errorf("completion %s = %d %q, want a script", shell, code, errOut)
		}
		if shell != "bash" {
			continue
		}
		cmd := exec.CommandContext(t.Context(), "bash", "-n")
		cmd.Stdin = strings.NewReader(out)
		if said, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("bash does not take the script: %v %s", err, said)
		}
	}
	// What the scripts ask up1x for.
	if code, out, _ := call(t, "__complete", "store", "re"); code != ExitSucceeded || !strings.Contains(out, "relink\t") || !strings.Contains(out, "restore\t") {
		t.Errorf("the completion of store re = %d %q, want relink and restore", code, out)
	}
	if code, out, _ := call(t, "__complete", "apply", "--dr"); code != ExitSucceeded || !strings.Contains(out, "--dry-run\t") {
		t.Errorf("the completion of apply --dr = %d %q, want --dry-run", code, out)
	}
}
