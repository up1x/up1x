package cli

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/up1x/up1x/cmd/up1x/internal/rules"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/workspace"
)

// program is the name of the program, with which the path of each command begins.
const program = "up1x"

// The groups of the commands, in the order that the help has them.
const (
	groupDaily     = "daily"
	groupObjects   = "objects"
	groupWorkspace = "workspace"
	groupServer    = "server"
	groupProgram   = "program"
)

// tree makes the commands of up1x, which share env and flags: a call of the
// program runs one of them.
type tree struct {
	env *Env
	f   *flags
	// began is set once a command was found and takes its flags and arguments.
	began bool
	// applies is set for up1x apply, and session once the command has one.
	applies bool
	session *session
}

// excerpts shows the lines of the files that the command is about, or is nil when they are not
// on this machine.
func (t *tree) excerpts() *excerpts {
	switch s := t.session; {
	case s != nil:
		return s.excerpts()
	case t.applies:
		// The file of -f, which did not become a session.
		return &excerpts{env: t.env, dir: t.f.dir}
	}
	return nil
}

func (t *tree) run(ctx context.Context) error {
	err := t.root().ExecuteContext(ctx)
	if err == nil || t.began {
		return err
	}
	// The command line was wrong, perhaps before its -o was read.
	rest := pflag.NewFlagSet("", pflag.ContinueOnError)
	rest.ParseErrorsAllowlist.UnknownFlags = true
	rest.Usage = func() {}
	t.f.outputFlag(rest)
	args := t.env.Args
	for len(args) > 0 && rest.Parse(args) != nil && t.f.output == "" {
		args = args[1:] // It stopped at a flag that it cannot take.
	}
	if ue, ok := errors.AsType[*usageError](err); ok {
		return ue
	}
	return usage("%s", strings.TrimSpace(err.Error()))
}

// root returns the command up1x with all the others.
func (t *tree) root() *cobra.Command {
	version := false
	root := &cobra.Command{
		Use:   program,
		Short: "Declare anything as objects in files, and make it real",
		Long: "up1x keeps commands, services, APIs and workflows as objects in YAML files, and\n" +
			"makes them real with up1x apply. Whatever it does is a Run, with a status and a log.",
		Example:       example("up1x init", "up1x apply", "up1x status", "up1x run hello"),
		SilenceErrors: true, SilenceUsage: true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			t.began = true
			if t.f.output != "" {
				t.env = t.env.answering(t.f.output)
			}
			if t.applies = cmd.CommandPath() == program+" apply"; t.applies {
				if err := t.f.readManifests(cmd.Flags(), t.env); err != nil {
					return err
				}
			}
			chosen := 0
			for _, given := range []bool{t.f.file != "", t.f.global, t.f.project != ""} {
				if given {
					chosen++
				}
			}
			if chosen > 1 {
				return usage("-f, -g and -p each choose the workspace; give one of them")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			switch {
			case cmd.ArgsLenAtDash() >= 0:
				return usage("%s takes no arguments after --", program)
			case version:
				return cmdVersion(t.env, t.f)
			case t.f.output != "":
				return usage("-o goes with a command, or with --version; see %s --help", program)
			}
			return cmd.Help()
		},
	}
	// Never the arguments of this process, which nil would mean.
	root.SetArgs(append([]string{}, t.env.Args...))
	root.SetIn(t.env.Stdin)
	root.SetOut(t.env.Stdout)
	root.SetErr(t.env.Stderr)
	root.SetFlagErrorFunc(flagError)
	root.Flags().BoolVar(&version, "version", false, "print the version of up1x")
	t.f.outputFlag(root.Flags())
	root.Flags().Lookup("output").Usage = "with --version, print it as `json|yaml`"
	fs := root.PersistentFlags()
	fs.StringVarP(&t.f.dir, "directory", "C", "", "work in the folder `dir` rather than in this one")
	fs.StringVarP(&t.f.file, "file", "f", "", "read this entry `file` of the workspace")
	fs.BoolVarP(&t.f.global, "global", "g", false, "use the workspace of the user")
	fs.FuncP("project", "p", "use the workspace whose Project has this `name`", func(v string) error {
		if err := object.CheckName(v); err != nil {
			return usage("-p takes the name of a Project: %v", err)
		}
		t.f.project = v
		return nil
	})
	nameFlag(fs, "context", "use the server that the context `name` of the user configuration names", "the name of a context", &t.f.context)
	root.AddGroup(
		&cobra.Group{ID: groupDaily, Title: "Everyday commands:"},
		&cobra.Group{ID: groupObjects, Title: "Objects:"},
		&cobra.Group{ID: groupWorkspace, Title: "The workspace:"},
		&cobra.Group{ID: groupServer, Title: "Kernel, server and agents:"},
		&cobra.Group{ID: groupProgram, Title: "Other commands:"},
	)
	for id, cmds := range map[string][]*cobra.Command{
		groupDaily: t.daily(), groupObjects: t.objects(), groupWorkspace: t.workspace(), groupServer: t.server(), groupProgram: t.program(),
	} {
		for _, c := range cmds {
			c.GroupID = id
			root.AddCommand(c)
		}
	}
	help := helpOf(root)
	help.GroupID = groupProgram
	return root
}

// helpOf returns the help command of root, which Cobra makes, but fails for a
// command that is not there.
func helpOf(root *cobra.Command) *cobra.Command {
	root.InitDefaultHelpCmd()
	help, _, _ := root.Find([]string{"help"})
	help.Short = "Show the help of up1x, or of a command"
	help.Long = ""
	help.Example = example("up1x help apply", "up1x help store backup")
	help.Args = nargs(0, math.MaxInt)
	help.Run = nil
	help.RunE = func(_ *cobra.Command, args []string) error {
		about, rest, err := root.Find(args)
		if err != nil {
			return usage("%s", strings.TrimSpace(err.Error()))
		}
		if len(rest) > 0 {
			return unknownCommand(about, rest[0])
		}
		about.InitDefaultHelpFlag()
		return about.Help()
	}
	return help
}

// example returns the commands lines as the help shows them.
func example(lines ...string) string { return "  " + strings.Join(lines, "\n  ") }

// nameOf returns the name of cmd with those of the commands it is under, but
// for up1x itself.
func nameOf(cmd *cobra.Command) string { return strings.TrimPrefix(cmd.CommandPath(), program+" ") }

// flagError says what is wrong with a flag of cmd.
func flagError(cmd *cobra.Command, err error) error {
	if ue, ok := errors.AsType[*usageError](err); ok {
		return ue
	}
	name := ""
	if cmd.HasParent() {
		name = nameOf(cmd) + ": "
	}
	if ne, ok := errors.AsType[*pflag.NotExistError](err); ok && ne.GetSpecifiedName() == "build" {
		return usage("%s--build is not supported yet: the plugin of a Package from git comes from a release; to work on one, use a local Package, written ./path, whose program is built", name)
	}
	return usage("%s%v; see %s --help", name, err, cmd.CommandPath())
}

// nargs makes a command take from least to most arguments. Only up1x run takes
// more after --.
func nargs(least, most int) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		n := len(args)
		if at := cmd.ArgsLenAtDash(); at >= 0 {
			if cmd.Name() != "run" {
				return usage("%s takes no arguments after --", nameOf(cmd))
			}
			n = at
		}
		if n > most && most == 0 && cmd.HasSubCommands() {
			return unknownCommand(cmd, args[0])
		}
		if n < least || n > most {
			return usage("usage: %s; see %s --help", cmd.UseLine(), cmd.CommandPath())
		}
		return nil
	}
}

// unknownCommand says that cmd has no command called name, and which it may
// stand for.
func unknownCommand(cmd *cobra.Command, name string) error {
	cmd.SuggestionsMinimumDistance = 2 // As Cobra has it for up1x itself.
	text := fmt.Sprintf("unknown command %q for %q", name, cmd.CommandPath())
	if like := cmd.SuggestionsFor(name); len(like) > 0 {
		text += "\n\nDid you mean this?\n\t" + strings.Join(like, "\n\t")
	}
	return usage("%s", text)
}

// under returns the command use, which does nothing without one of cmds.
func under(use, short string, cmds ...*cobra.Command) *cobra.Command {
	c := &cobra.Command{
		Use: use, Short: short, Example: cmds[0].Example, Args: nargs(0, 0),
		RunE: func(cmd *cobra.Command, _ []string) error {
			names := make([]string, len(cmds))
			for i, c := range cmds {
				names[i] = c.Name()
			}
			slices.Sort(names)
			return usage("usage: %s %s; see %s --help", cmd.CommandPath(), strings.Join(names, "|"), cmd.CommandPath())
		},
	}
	c.AddCommand(cmds...)
	return c
}

// command is a function that does what a command of the workspace does.
type command func(context.Context, *session, *flags) error

// take keeps the arguments of cmd in the flags.
func (t *tree) take(cmd *cobra.Command, args []string) {
	t.f.args = args
	if at := cmd.ArgsLenAtDash(); at >= 0 {
		t.f.dashed, t.f.args, t.f.afterDash = true, args[:at], args[at:]
	}
}

// in runs fn with the workspace, here or on a server.
func (t *tree) in(fn command) func(*cobra.Command, []string) error { return t.bound(fn, true, false) }

// here runs fn with the workspace on this machine alone.
func (t *tree) here(fn command) func(*cobra.Command, []string) error { return t.bound(fn, true, true) }

// pointing is here for a command that replaces the pointers to the store, and
// so does not look for one first, which would make a new one, or that looks for
// it itself, as its folder may be missing.
func (t *tree) pointing(fn command) func(*cobra.Command, []string) error {
	return t.bound(fn, false, true)
}

func (t *tree) bound(fn command, locate, local bool) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		t.take(cmd, args)
		s, err := open(t.env, t.f, locate)
		if err != nil {
			return err
		}
		defer s.close()
		t.session = s
		if s.remote != nil && local {
			return notThere(nameOf(cmd), s.remote.Name)
		}
		return s.meant(cmd.Context(), fn(cmd.Context(), s, t.f))
	}
}

// notThere refuses the command called name on the server of the context called context.
func notThere(name, context string) error {
	return usage("%s works on this machine alone, not on the server of the context %s", name, context)
}

// alone runs fn, which needs no workspace or looks for it itself.
func (t *tree) alone(fn func(context.Context, *Env, *flags) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		t.take(cmd, args)
		return fn(cmd.Context(), t.env, t.f)
	}
}

// kernel runs fn, which runs or replaces the kernel of the workspace.
func (t *tree) kernel(fn func(context.Context, daemon.CommandOptions) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, _ []string) error {
		if t.f.context != "" {
			return usage("%s works on this machine alone, so --context cannot be given", nameOf(cmd))
		}
		return fn(cmd.Context(), kernelOptions(t.env, t.f))
	}
}

// kernelOptions returns what a command about the kernel of the workspace runs with.
func kernelOptions(env *Env, f *flags) daemon.CommandOptions {
	return daemon.CommandOptions{
		Workspace: workspace.Query{Dir: f.dir, File: f.file, Global: f.global, Project: f.project},
		Version:   env.Version, Build: env.Build, Bundles: env.Bundles, Keyring: env.Keyring, Rules: rules.Official(), Stdout: env.Stdout, Stderr: env.Stderr,
	}
}

// with registers flags on cmd, and returns it.
func with(cmd *cobra.Command, flags ...func(*pflag.FlagSet)) *cobra.Command {
	for _, add := range flags {
		add(cmd.Flags())
	}
	return cmd
}
