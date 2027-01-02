package cli

import (
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/spf13/pflag"

	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/object"
)

// flags are the flags and arguments of a command. Flags may come before or
// after the arguments; -- ends them, and what follows is passed on.
type flags struct {
	dir, file string
	global    bool
	project   string
	context   string
	output    string
	wait      time.Duration

	// kernel and serve
	service, uninstall bool
	listen             daemon.ListenOptions
	// serve token
	expires time.Duration

	// apply
	dryRun, saveOnly, prune, retryPrune, noLayer, locked, offline, force, noSudoCache bool
	layers                                                                            []string
	// manifests are the objects of the file of -f, when that is no entry file.
	manifests []object.Object

	// run
	with      []string
	inputs    string
	afterDash []string
	dashed    bool
	fromStart bool

	// stop, start
	all bool

	// trust; nil leaves it as it is
	agents *bool

	// adopt
	fromScope string

	// approve
	reject  bool
	applyID string

	// get
	rendered, watch, runs bool

	// history: the revision to show; revert: the one to go back to
	revision int64

	// logs
	follow bool

	// audit export
	since, until time.Time
	run          string
	privileged   bool

	// secret set
	key string

	// doctor
	sudoers bool

	// store
	withKey, fork bool

	// mcp
	actionTools bool

	// package build; out is the folder of -o
	goos, goarch, out string

	args []string
}

// The flags below have values with rules of their own. Each registers one that
// more than one command takes, or whose value is checked as it is read.

// outputFlag registers -o, for a command that can answer in one document.
func (f *flags) outputFlag(fs *pflag.FlagSet) {
	fs.FuncP("output", "o", "print one document, as `json|yaml`, and nothing else", func(v string) error {
		if !slices.Contains([]string{"json", "yaml"}, v) {
			return usage("-o takes json or yaml, not %q", v)
		}
		f.output = v
		return nil
	})
}

// waitFlag registers --wait, for a command that waits for Runs.
func (f *flags) waitFlag(fs *pflag.FlagSet) {
	fs.Func("wait", "wait this `duration`, such as 5m, for someone else to answer each question of a Run", func(v string) error {
		d, err := time.ParseDuration(v)
		if err != nil || d < 0 {
			return usage("--wait takes a duration such as 5m, not %q", v)
		}
		f.wait = d
		return nil
	})
}

func (f *flags) allFlag(fs *pflag.FlagSet) {
	fs.BoolVar(&f.all, "all", false, "every object of the kinds from Packages")
}

func (f *flags) sudoCacheFlag(fs *pflag.FlagSet) {
	fs.BoolVar(&f.noSudoCache, "no-sudo-cache", false, "ask for the password of sudo each time")
}

func (f *flags) layerFlags(fs *pflag.FlagSet) {
	fs.StringArrayVar(&f.layers, "layer", nil, "use the `layer`, in place of the one UP1X_LAYER names")
	fs.BoolVar(&f.noLayer, "no-layer", false, "use no layer, whatever UP1X_LAYER names")
}

// revisionFlag registers the flag name, whose value is the number of a revision.
func (f *flags) revisionFlag(fs *pflag.FlagSet, name, how string) {
	fs.Func(name, how, func(v string) error {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 1 {
			return usage("--%s takes the number of a revision, such as 3, not %q", name, v)
		}
		f.revision = n
		return nil
	})
}

// timeFlag registers the flag name, whose value is a time that goes to at.
func timeFlag(fs *pflag.FlagSet, name, how string, at *time.Time) {
	fs.Func(name, how, func(v string) error {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			return usage("--%s takes a time such as 2026-01-31T08:00:00Z, not %q", name, v)
		}
		*at = t
		return nil
	})
}

// nameFlag registers the flag name, whose value, which names a what, is not
// empty and goes to at.
func nameFlag(fs *pflag.FlagSet, name, how, what string, at *string) {
	fs.Func(name, how, func(v string) error {
		if v == "" {
			return usage("--%s takes %s", name, what)
		}
		*at = v
		return nil
	})
}

func (f *flags) agentsFlag(fs *pflag.FlagSet) {
	fs.BoolFunc("agents", "let an agent at the command line do unasked what you may, in this workspace; --agents=false stops that", func(v string) error {
		on, err := strconv.ParseBool(v)
		if err != nil {
			return usage("--agents takes true or false, not %q", v)
		}
		f.agents = &on
		return nil
	})
}

func (f *flags) expiresFlag(fs *pflag.FlagSet) {
	fs.Func("expires", "how long the token lasts, as a `duration` such as 90d or 720h", func(v string) error {
		d, err := ageOf(v)
		if errors.Is(err, errTooLong) {
			return usage("--expires %s: %v", v, err)
		}
		if err != nil || d <= 0 {
			return usage("--expires takes a duration such as 90d or 720h, not %q", v)
		}
		f.expires = d
		return nil
	})
}
