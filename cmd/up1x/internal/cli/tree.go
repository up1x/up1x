package cli

import (
	"context"
	"math"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/up1x/up1x/kernel/daemon"
)

// daily returns the commands that are used the most.
func (t *tree) daily() []*cobra.Command {
	f := t.f
	run := with(&cobra.Command{
		Use:   "run [<kind>/]<name> [<action>] [-- <argument>...]",
		Short: "Run an action of an object, and wait for it",
		Long: "Runs an action of an object, or its default action, and waits for the Run.\n" +
			"What follows -- goes to the action as its arguments. The name alone is enough for what is\n" +
			"there to be run, such as a command or a workflow, when no other has it.\n\n" +
			"An input is given with --with <name>=<value>. The value is read as YAML, so 3 is a number and\n" +
			"[a, b] a list, but for an input that takes only text it is the text as you type it.",
		Example: example("up1x run hello", "up1x run svc/web", "up1x run local -- df -h", "up1x run hello --with who=world"),
		Args:    nargs(1, 2), RunE: t.in(cmdRun), ValidArgsFunction: t.objectNames(1),
	}, f.outputFlag, f.waitFlag, f.sudoCacheFlag, func(fs *pflag.FlagSet) {
		fs.BoolVar(&f.dryRun, "dry-run", false, "show what the Run would do, without doing it")
		fs.StringArrayVar(&f.with, "with", nil, "give the action the input `key=value`, read as YAML unless it takes only text; may be repeated")
		fs.StringVar(&f.inputs, "inputs", "", "read the inputs of the action from this YAML `file`")
	})
	run.AddCommand(with(&cobra.Command{
		Use:     "retry <run>",
		Short:   "Run again what a Run that did not succeed ran",
		Long:    "Makes a new Run of the action and inputs of a Run that ended other than Succeeded.\nOf a workflow, it goes on from the steps that succeeded.",
		Example: example("up1x run retry 1a2b3c4d", "up1x run retry 1a2b3c4d --from-start"),
		Args:    nargs(1, 1), RunE: t.in(cmdRetry),
	}, f.outputFlag, f.waitFlag, f.sudoCacheFlag, func(fs *pflag.FlagSet) {
		fs.BoolVar(&f.fromStart, "from-start", false, "run every step of a workflow, also those that succeeded")
	}))
	return []*cobra.Command{
		with(&cobra.Command{
			Use:   "apply",
			Short: "Make real what the files of the workspace declare",
			Long: "Stores the objects that the files of the workspace declare, and waits for the Runs\n" +
				"that make the changes real or remove what is no longer declared.\n\n" +
				"With -f and a file of manifests without a Project, or - for standard input, it stores\n" +
				"those objects in the workspace instead, next to what its files declare, and removes nothing.",
			Example: example("up1x apply --dry-run", "up1x apply", "up1x apply --layer prod", "up1x apply --prune=false", "up1x apply -f job.yaml", "up1x -g apply -f job.yaml"),
			Args:    nargs(0, 0), RunE: t.in(cmdApply),
		}, f.outputFlag, f.waitFlag, f.sudoCacheFlag, f.layerFlags, func(fs *pflag.FlagSet) {
			fs.BoolVar(&f.dryRun, "dry-run", false, "show what would change, without changing it")
			fs.BoolVar(&f.saveOnly, "save-only", false, "store the objects, but make no Run")
			fs.BoolVar(&f.prune, "prune", true, "remove the objects that the files no longer declare")
			fs.BoolVar(&f.retryPrune, "retry-prune", false, "ask again for the removals that someone rejected")
			fs.BoolVar(&f.locked, "locked", false, "fail when up1x.lock would change")
			fs.BoolVar(&f.offline, "offline", false, "fetch no Package")
			fs.BoolVar(&f.force, "force", false, "take over the fields that something else set")
		}),
		with(&cobra.Command{
			Use:     "get <kind>[/<name>]",
			Short:   "Show the objects of a kind, or one object",
			Example: example("up1x get services", "up1x get svc/web -o yaml", "up1x get runs", "up1x get runs -w", "up1x get svc/web --rendered", "up1x get cmd/backup --runs"),
			Args:    nargs(1, 1), RunE: t.in(cmdGet), ValidArgsFunction: t.objectNames(1),
		}, f.outputFlag, func(fs *pflag.FlagSet) {
			fs.BoolVar(&f.rendered, "rendered", false, "show the spec and the traits that are in effect")
			fs.BoolVarP(&f.watch, "watch", "w", false, "show each change from now on, until interrupted")
			fs.BoolVar(&f.runs, "runs", false, "show the Runs on the object, or the steps of a Run")
			fs.BoolVar(&f.all, "all", false, "show every Run, the steps of others too")
		}),
		run,
		with(&cobra.Command{
			Use:     "logs <run> | [<kind>/]<name>",
			Short:   "Print the log of a Run, or of the last Run on an object",
			Long:    "Prints the log of a Run, and then those of its steps. Of an object it takes the last Run\nthat was no dry run, and says which that is.",
			Example: example("up1x logs backup", "up1x logs workflow/release --follow", "up1x logs 1a2b3c4d"),
			Args:    nargs(1, 1), RunE: t.in(cmdLogs), ValidArgsFunction: t.objectNames(1),
		}, f.outputFlag, func(fs *pflag.FlagSet) {
			fs.BoolVar(&f.follow, "follow", false, "print what comes until the Run ends")
		}),
		with(&cobra.Command{
			Use:     "approve [<run>]",
			Short:   "Answer what a Run asks before it goes on",
			Long:    "Approves a Run, or every Run of an apply, and answers what its plugin asked for,\nor what became of one that was cut off. In a terminal it then goes on with the workflow\nthat the Run is a step of, and without a name it asks about all that waits, one after\nthe other. An agent cannot approve.",
			Example: example("up1x approve", "up1x approve 1a2b3c4d", "up1x approve 1a2b3c4d --reject", "up1x approve --apply 5e6f7a8b"),
			Args:    nargs(0, 1), RunE: t.in(cmdApprove),
		}, f.outputFlag, f.waitFlag, func(fs *pflag.FlagSet) {
			fs.BoolVar(&f.reject, "reject", false, "reject it instead")
			fs.StringVar(&f.applyID, "apply", "", "answer every Run of the apply with this `id`")
		}),
		with(&cobra.Command{
			Use:     "status",
			Short:   "Show how the workspace is, on one screen",
			Long:    "Shows the objects of the workspace, those that are not Ready first, the Runs that have\nnot ended, and what awaits an answer. It changes nothing.",
			Example: example("up1x status"),
			Args:    nargs(0, 0), RunE: t.in(cmdStatus),
		}, f.outputFlag),
	}
}

// objects returns the commands about objects and their kinds.
func (t *tree) objects() []*cobra.Command {
	f := t.f
	return []*cobra.Command{
		with(&cobra.Command{
			Use:     "cancel <run> | [<kind>/]<name>",
			Short:   "Stop a Run",
			Long:    "Stops the Run with that id, or the only one of an object that has not ended. What a\nworkflow runs as a step is stopped with the workflow.",
			Example: example("up1x cancel release", "up1x cancel deploy/prod", "up1x cancel 1a2b3c4d"),
			Args:    nargs(1, 1), RunE: t.in(cmdCancel), ValidArgsFunction: t.objectNames(1),
		}, f.outputFlag),
		with(&cobra.Command{
			Use:   "stop <kind>/<name>... | --all",
			Short: "Stop objects for now, and keep all that they have",
			Long: "Stops services, sources, triggers and whatever else has the field suspend, deletes\n" +
				"nothing, and changes no file. It lasts until up1x start, or the next up1x apply. To\n" +
				"stop an object for good, write suspend: true in the file.",
			Example: example("up1x stop svc/web", "up1x stop svc/web trigger/nightly", "up1x stop --all"),
			Args:    nargs(0, math.MaxInt), RunE: t.in(cmdStop), ValidArgsFunction: t.objectNames(math.MaxInt),
			SuggestFor: []string{"down"},
		}, f.outputFlag, f.waitFlag, f.allFlag),
		with(&cobra.Command{
			Use:     "start <kind>/<name>... | --all",
			Short:   "Start what up1x stop stopped",
			Example: example("up1x start svc/web", "up1x start --all"),
			Args:    nargs(0, math.MaxInt), RunE: t.in(cmdStart), ValidArgsFunction: t.objectNames(math.MaxInt),
		}, f.outputFlag, f.waitFlag, f.allFlag),
		with(&cobra.Command{
			Use:   "delete <kind>/<name>... | --all",
			Short: "Delete objects, and what they made",
			Long: "Deletes objects, and what they made. For more than one, or for one that cannot be\n" +
				"brought back, it shows what goes and asks once for all of it. --all deletes every\n" +
				"object of the kinds from Packages; Secrets, Policies and the history stay.",
			SuggestFor: []string{"down", "destroy"},
			Example:    example("up1x delete svc/web --dry-run", "up1x delete svc/web volume/data", "up1x delete --all"),
			Args:       nargs(0, math.MaxInt), RunE: t.in(cmdDelete), ValidArgsFunction: t.objectNames(math.MaxInt),
		}, f.outputFlag, f.waitFlag, f.allFlag, func(fs *pflag.FlagSet) {
			fs.BoolVar(&f.dryRun, "dry-run", false, "show what would change, without changing it")
		}),
		with(&cobra.Command{
			Use:     "adopt [<kind>/<name>...]",
			Short:   "Take over resources that another store manages",
			Long:    "Takes over the resources of objects that are marked as those of another store. With\n--from-scope and no object, it takes over those of every object that it can.",
			Example: example("up1x adopt svc/web", "up1x adopt --from-scope 01a2b3c4"),
			Args:    nargs(0, math.MaxInt), RunE: t.in(cmdAdopt),
		}, f.outputFlag, f.waitFlag, f.sudoCacheFlag, func(fs *pflag.FlagSet) {
			fs.StringVar(&f.fromScope, "from-scope", "", "take over what the store with this fencing `scope` marked")
		}),
		with(&cobra.Command{
			Use:     "history <kind>/<name>",
			Short:   "Show the revisions of an object",
			Example: example("up1x history svc/web", "up1x history svc/web --revision 3"),
			Args:    nargs(1, 1), RunE: t.in(cmdHistory), ValidArgsFunction: t.objectNames(1),
		}, f.outputFlag, func(fs *pflag.FlagSet) {
			f.revisionFlag(fs, "revision", "show the revision `n` with its spec")
		}),
		with(&cobra.Command{
			Use:     "revert <kind>/<name> --to <n>",
			Short:   "Apply an earlier revision of an object",
			Long:    "Applies an earlier revision of an object, and waits for the Runs that make it real.\nWhat the files of the workspace declare is changed there instead.",
			Example: example("up1x revert svc/web --to 3"),
			Args:    nargs(1, 1), RunE: t.in(cmdRevert),
		}, f.outputFlag, f.waitFlag, func(fs *pflag.FlagSet) {
			f.revisionFlag(fs, "to", "go back to the revision `n`")
			fs.BoolVar(&f.saveOnly, "save-only", false, "store the revision, but make no Run")
		}),
		with(&cobra.Command{
			Use:     "expand",
			Short:   "Print the objects that the files declare, in full",
			Example: example("up1x expand", "up1x expand -f other.yaml"),
			Args:    nargs(0, 0), RunE: t.in(cmdExpand),
		}, f.outputFlag),
		with(&cobra.Command{
			Use:     "check",
			Short:   "Find likely mistakes in the files",
			Example: example("up1x check", "up1x check --layer prod"),
			Args:    nargs(0, 0), RunE: t.in(cmdCheck),
		}, f.outputFlag, f.layerFlags),
		with(&cobra.Command{
			Use:     "explain <kind>[.<field>...]",
			Short:   "Describe a kind, or a field of it",
			Example: example("up1x explain service", "up1x explain command.spec.host"),
			Args:    nargs(1, 1), RunE: t.in(cmdExplain),
		}, f.outputFlag),
		with(&cobra.Command{
			Use:     "api-resources",
			Short:   "List the kinds that are installed",
			Example: example("up1x api-resources"),
			Args:    nargs(0, 0), RunE: t.in(cmdAPIResources),
		}, f.outputFlag),
	}
}

// workspace returns the commands about the workspace and its store.
func (t *tree) workspace() []*cobra.Command {
	f := t.f
	return []*cobra.Command{
		{
			Use:     "init",
			Short:   "Write the first up1x.yaml of a workspace",
			Long:    "Writes up1x.yaml in this folder, or in that of -C, with a command to try, or, when\nthe folder has files of manifests, with those included. With -g it is the workspace of the\nuser, for commands that you want in any folder, and with -p a new one that has no folder of\nits own yet, which up1x keeps in ~/.up1x/projects. It writes nothing else, and never changes\na file that is there.",
			Example: example("up1x init", "mkdir shop && up1x init -C shop", "up1x -g init", "up1x -p lamps init"),
			Args:    nargs(0, 0), RunE: t.alone(cmdInit),
		},
		with(&cobra.Command{
			Use:   "trust",
			Short: "Confirm the Packages of the workspace from git",
			Long: "Prints what the Packages of the workspace from git may do, writes up1x.lock, and records\nthat you trust them. What is in the folder itself needs no trust. An agent cannot.\n\n" +
				"With --agents an agent that works at your command line, such as Claude Code, is judged as\n" +
				"you are, in this workspace alone: what the files declare runs without a question. What\n" +
				"cannot be undone or runs as root still asks, and so does what came through up1x mcp.",
			Example: example("up1x trust", "up1x trust --agents"),
			Args:    nargs(0, 0), RunE: t.in(cmdTrust),
		}, f.outputFlag, f.agentsFlag, func(fs *pflag.FlagSet) {
			fs.BoolVar(&f.offline, "offline", false, "fetch no Package")
		}),
		under("lock", "Update the versions of Packages in up1x.lock", with(&cobra.Command{
			Use:     "update [<package>]",
			Short:   "Take the newest versions that the workspace allows",
			Long:    "Looks for newer versions of the Packages from git, or of the one named, shows what they\nchange, and asks before it writes up1x.lock.",
			Example: example("up1x lock update --dry-run", "up1x lock update runtime"),
			Args:    nargs(0, 1), RunE: t.in(cmdLockUpdate),
		}, f.outputFlag, f.waitFlag, f.sudoCacheFlag, func(fs *pflag.FlagSet) {
			fs.BoolVar(&f.dryRun, "dry-run", false, "show what would change, without changing it")
			fs.BoolVar(&f.saveOnly, "save-only", false, "store the objects, but make no Run")
		})),
		under("secret", "Set the values of Secrets", with(&cobra.Command{
			Use:   "set <name>",
			Short: "Set the value of a key of a Secret",
			Long: "Sets the value of a key of a Secret, which it reads at a hidden prompt, or from\n" +
				"standard input when that is not a terminal. It is never given as an argument.",
			Example: example("up1x secret set db", "up1x secret set db --key password < password.txt"),
			Args:    nargs(1, 1), RunE: t.in(cmdSecretSet),
		}, func(fs *pflag.FlagSet) {
			fs.StringVar(&f.key, "key", "", "set this `key` rather than the key value")
		})),
		under("audit", "Export the audit log", with(&cobra.Command{
			Use:     "export",
			Short:   "Write the entries of the audit log as JSON Lines",
			Example: example("up1x audit export > audit.jsonl", "up1x audit export --since 2026-01-31T08:00:00Z --privileged"),
			Args:    nargs(0, 0), RunE: t.in(cmdAuditExport),
		}, func(fs *pflag.FlagSet) {
			timeFlag(fs, "since", "only the entries added at this `time` or later, such as 2026-01-31T08:00:00Z", &f.since)
			timeFlag(fs, "until", "only the entries added before this `time`", &f.until)
			nameFlag(fs, "run", "only the entries of this `run`", "a Run", &f.run)
			fs.BoolVar(&f.privileged, "privileged", false, "only the entries of Runs with privilege root")
		})),
		t.store(),
		under("schema", "Help an editor with the files of the workspace", with(&cobra.Command{
			Use:     "sync",
			Short:   "Write the schema of the files, for completion in an editor",
			Example: example("up1x schema sync"),
			Args:    nargs(0, 0), RunE: t.here(cmdSchemaSync),
		}, f.outputFlag)),
		under("workspace", "List the workspaces on this machine", with(&cobra.Command{
			Use:     "list",
			Short:   "List your workspaces, and what waits in each",
			Example: example("up1x workspace list"),
			Args:    nargs(0, 0), RunE: t.alone(cmdWorkspaceList),
		}, f.outputFlag), with(&cobra.Command{
			Use:   "remove",
			Short: "Forget the workspace, and leave its files",
			Long: "Stops the kernel, shows what up1x keeps of the workspace, and asks before it removes that:\n" +
				"the store with its history and Secrets, the files of up1x in .up1x, what trust.yaml has of\n" +
				"it, and the key in the keyring. Your own files stay. Delete first what up1x made, with\n" +
				"up1x delete --all. A workspace whose folder is gone is named by its path, with -C. An agent\n" +
				"cannot remove one.",
			Example: example("up1x delete --all && up1x workspace remove", "up1x workspace remove -C ~/old/shop"),
			Args:    nargs(0, 0), RunE: t.alone(cmdWorkspaceRemove),
		}, func(fs *pflag.FlagSet) {
			fs.BoolVar(&f.force, "force", false, "leave behind what up1x made, which it can no longer delete then")
		})),
		with(&cobra.Command{
			Use:     "doctor",
			Short:   "Find what may be wrong with the workspace and this machine",
			Long:    "Reports what may be wrong with the workspace, its store, its kernel and this machine,\nand exits with 1 when it warns. It starts no kernel, but with --sudoers.",
			Example: example("up1x doctor", "up1x doctor --sudoers"),
			Args:    nargs(0, 0), RunE: t.here(cmdDoctor),
		}, f.outputFlag, func(fs *pflag.FlagSet) {
			fs.BoolVar(&f.sudoers, "sudoers", false, "suggest rules of sudoers for the actions that run as root")
		}),
	}
}

// store returns up1x store, with its commands.
func (t *tree) store() *cobra.Command {
	f := t.f
	return under(
		"store", "Back up, restore or replace the store of the workspace",
		with(&cobra.Command{
			Use:     "backup <file>",
			Short:   "Copy the store to a file",
			Example: example("up1x store backup shop.backup", "up1x store backup shop.backup --with-key"),
			Args:    nargs(1, 1), RunE: t.here(cmdStoreBackup),
		}, func(fs *pflag.FlagSet) {
			fs.BoolVar(&f.withKey, "with-key", false, "keep the key of the values of Secrets too, sealed with a passphrase")
		}),
		with(&cobra.Command{
			Use:     "restore <file>",
			Short:   "Restore a backup into a workspace without a store",
			Example: example("up1x store restore shop.backup", "up1x store restore shop.backup --fork"),
			Args:    nargs(1, 1), RunE: t.pointing(cmdStoreRestore),
		}, func(fs *pflag.FlagSet) {
			fs.BoolVar(&f.fork, "fork", false, "make it a store of its own, so that the one backed up may still be used")
		}),
		&cobra.Command{
			Use:     "relink <id>",
			Short:   "Use a store that lost its workspace",
			Example: example("up1x store relink 0f3a9c2e"),
			Args:    nargs(1, 1), RunE: t.pointing(cmdStoreRelink),
		},
		&cobra.Command{
			Use:     "fork",
			Short:   "Give a copied workspace an empty store of its own",
			Example: example("up1x store fork"),
			Args:    nargs(0, 0), RunE: t.pointing(cmdStoreFork),
		},
	)
}

// server returns the commands that run or reach a kernel.
func (t *tree) server() []*cobra.Command {
	f := t.f
	kernel := with(&cobra.Command{
		Use:     "kernel",
		Short:   "Run the kernel of the workspace in the foreground",
		Long:    "Runs the kernel of the workspace in the foreground. The other commands start it on\ntheir own when it does not run.",
		Example: example("up1x kernel", "up1x kernel stop"),
		Args:    nargs(0, 0),
		RunE: t.kernel(func(ctx context.Context, o daemon.CommandOptions) error {
			return daemon.Command(ctx, o, f.service)
		}),
	}, func(fs *pflag.FlagSet) {
		fs.BoolVar(&f.service, "service", false, "never stop for being idle, as the kernel service runs it")
	})
	kernel.AddCommand(&cobra.Command{
		Use:     "restart",
		Short:   "Stop the kernel, and start a new one",
		Example: example("up1x kernel restart"),
		Args:    nargs(0, 0), RunE: t.kernel(daemon.RestartCommand),
	}, &cobra.Command{
		Use:     "stop",
		Short:   "Stop the kernel once no Run is Running",
		Long:    "Stops the kernel of the workspace, once no Run is Running. The next command that\nneeds one starts it again.",
		Example: example("up1x kernel stop"),
		Args:    nargs(0, 0), RunE: t.kernel(daemon.StopCommand),
	}, with(&cobra.Command{
		Use:     "install-service",
		Short:   "Keep the kernel running, as a service of your user",
		Example: example("up1x kernel install-service", "up1x kernel install-service --uninstall"),
		Args:    nargs(0, 0),
		RunE: t.kernel(func(ctx context.Context, o daemon.CommandOptions) error {
			return daemon.InstallServiceCommand(ctx, o, f.uninstall)
		}),
	}, func(fs *pflag.FlagSet) {
		fs.BoolVar(&f.uninstall, "uninstall", false, "remove the service, and stop the kernel")
	}))
	serve := with(&cobra.Command{
		Use:     "serve",
		Short:   "Share the workspace with others over the network",
		Long:    "Runs the kernel of the workspace in the foreground as that of a server. It is\nexperimental.",
		Example: example("up1x serve", "up1x serve --listen 0.0.0.0:7315 --tls-cert cert.pem --tls-key key.pem"),
		Args:    nargs(0, 0),
		RunE: t.kernel(func(ctx context.Context, o daemon.CommandOptions) error {
			return daemon.ServeCommand(ctx, o, f.listen)
		}),
	}, func(fs *pflag.FlagSet) {
		fs.StringVar(&f.listen.Addr, "listen", "", "listen on `host:port`, else serve.listen of the user configuration, else "+daemon.DefaultListen)
		fs.StringVar(&f.listen.CertFile, "tls-cert", "", "the certificate `file` of the server, in PEM, else serve.tlsCert")
		fs.StringVar(&f.listen.KeyFile, "tls-key", "", "the `file` with the key of the certificate, in PEM, else serve.tlsKey")
	})
	serve.AddCommand(under(
		"token", "Manage who may use the server",
		with(&cobra.Command{
			Use:     "create <user:name | agent:name>",
			Short:   "Make a token, and print it this once",
			Example: example("up1x serve token create user:budi", "up1x serve token create agent:ci --expires 30d"),
			Args:    nargs(1, 1), RunE: t.alone(cmdTokenCreate),
		}, f.outputFlag, f.expiresFlag),
		with(&cobra.Command{
			Use:     "list",
			Short:   "List the tokens, without what they are",
			Example: example("up1x serve token list"),
			Args:    nargs(0, 0), RunE: t.alone(cmdTokenList),
		}, f.outputFlag),
		&cobra.Command{
			Use:     "revoke <id>",
			Short:   "Revoke a token",
			Example: example("up1x serve token revoke 4f1c"),
			Args:    nargs(1, 1), RunE: t.alone(cmdTokenRevoke),
		},
	))
	return []*cobra.Command{
		kernel,
		serve,
		{
			Use:   "login <context>",
			Short: "Keep the token of a server",
			Long: "Reads the token of the server that a context of the user configuration names, at a\n" +
				"hidden prompt or from standard input, and keeps it in the keyring.",
			Example: example("up1x login team", "up1x login team < token.txt"),
			Args:    nargs(1, 1), RunE: t.alone(cmdLogin),
		},
		with(&cobra.Command{
			Use:     "mcp",
			Short:   "Serve the workspace to an AI agent",
			Long:    "Serves the workspace to an AI agent over the Model Context Protocol, on standard input\nand output.",
			Example: example("up1x mcp", "up1x mcp --action-tools"),
			Args:    nargs(0, 0), RunE: t.in(cmdMCP),
		}, func(fs *pflag.FlagSet) {
			fs.BoolVar(&f.actionTools, "action-tools", false, "offer a tool for each action too")
		}),
	}
}

// program returns the commands about up1x itself, and for authors of Packages.
func (t *tree) program() []*cobra.Command {
	f := t.f
	return []*cobra.Command{
		under("package", "Build Packages", with(&cobra.Command{
			Use:     "build",
			Short:   "Check a Package, and write the files of its release",
			Long:    "Checks a Package for its author, and writes the files of its release. -f names the file\nof the Package.",
			Example: example("up1x package build", "up1x package build -f up1x-package.yaml --os linux --arch arm64 -o dist"),
			Args:    nargs(0, 0), RunE: t.alone(cmdPackageBuild),
		}, func(fs *pflag.FlagSet) {
			fs.StringVar(&f.goos, "os", "", "the `system` that the plugin was built for, such as linux")
			fs.StringVar(&f.goarch, "arch", "", "the `architecture` that the plugin was built for, such as arm64")
			fs.StringVarP(&f.out, "output", "o", "", "write the files to this `folder`, else to dist")
		})),
		with(&cobra.Command{
			Use:     "version",
			Short:   "Print the version of up1x",
			Example: example("up1x version", "up1x version -o json"),
			Args:    nargs(0, 0),
			RunE:    t.alone(func(_ context.Context, env *Env, f *flags) error { return cmdVersion(env, f) }),
		}, f.outputFlag),
		{
			Use:   "completion <shell>",
			Short: "Print the script that completes up1x in a shell",
			Long: "Prints the script that completes the commands and flags of up1x in bash, zsh, fish or\n" +
				"powershell, and the names of the objects in the files of the workspace, for up1x run,\n" +
				"get, logs, delete, stop, start and history. Load it in the file that your shell starts with.",
			Example:   example("source <(up1x completion bash)", "source <(up1x completion zsh)", "up1x completion fish | source"),
			ValidArgs: []string{"bash", "zsh", "fish", "powershell"},
			Args:      cobra.MatchAll(nargs(1, 1), cobra.OnlyValidArgs),
			RunE:      func(cmd *cobra.Command, args []string) error { return completion(cmd.Root(), args[0]) },
		},
	}
}

// completion writes the script that completes root in shell.
func completion(root *cobra.Command, shell string) error {
	w := root.OutOrStdout()
	switch shell {
	case "bash":
		return root.GenBashCompletionV2(w, true)
	case "zsh":
		return root.GenZshCompletion(w)
	case "fish":
		return root.GenFishCompletion(w, true)
	}
	return root.GenPowerShellCompletionWithDesc(w)
}
