package cli

import (
	"strings"
	"time"
)

// flags are the flags and arguments of a command. Flags may come before or
// after the arguments; -- ends them, and what follows is passed on.
type flags struct {
	dir, file string
	global    bool
	output    string
	wait      time.Duration

	// apply
	dryRun, saveOnly, noPrune, retryPrune, noLayer, locked, offline, force, noSudoCache bool
	layers                                                                              []string

	// run
	with      []string
	inputs    string
	afterDash []string
	dashed    bool
	fromStart bool

	// adopt
	fromScope string

	// approve
	reject  bool
	applyID string

	// get
	rendered, watch bool

	// logs
	follow bool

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

// flagSpec says which flags a command takes; value flags take the next
// argument, or the text after =.
type flagSpec struct {
	bools  map[string]func(*flags)
	values map[string]func(*flags, string) error
}

var common = flagSpec{
	bools: map[string]func(*flags){
		"g": func(f *flags) { f.global = true }, "global": func(f *flags) { f.global = true },
	},
	values: map[string]func(*flags, string) error{
		"C": func(f *flags, v string) error { f.dir = v; return nil },
		"f": func(f *flags, v string) error { f.file = v; return nil },
		"o": func(f *flags, v string) error {
			if v != "json" && v != "yaml" {
				return usage("-o takes json or yaml, not %q", v)
			}
			f.output = v
			return nil
		},
		"wait": func(f *flags, v string) error {
			d, err := time.ParseDuration(v)
			if err != nil || d < 0 {
				return usage("--wait takes a duration such as 5m, not %q", v)
			}
			f.wait = d
			return nil
		},
	},
}

var commandFlags = map[string]flagSpec{
	"apply": {
		bools: map[string]func(*flags){
			"dry-run": func(f *flags) { f.dryRun = true }, "save-only": func(f *flags) { f.saveOnly = true },
			"prune=false": func(f *flags) { f.noPrune = true }, "retry-prune": func(f *flags) { f.retryPrune = true },
			"no-layer": func(f *flags) { f.noLayer = true }, "locked": func(f *flags) { f.locked = true },
			"offline": func(f *flags) { f.offline = true },
			"force":   func(f *flags) { f.force = true }, "no-sudo-cache": func(f *flags) { f.noSudoCache = true },
		},
		values: map[string]func(*flags, string) error{
			"layer": func(f *flags, v string) error { f.layers = append(f.layers, v); return nil },
		},
	},
	"package": {values: map[string]func(*flags, string) error{
		"os":   func(f *flags, v string) error { f.goos = v; return nil },
		"arch": func(f *flags, v string) error { f.goarch = v; return nil },
		"o":    func(f *flags, v string) error { f.out = v; return nil },
	}},
	"trust": {bools: map[string]func(*flags){"offline": func(f *flags) { f.offline = true }}},
	"lock": {bools: map[string]func(*flags){
		"dry-run": func(f *flags) { f.dryRun = true }, "save-only": func(f *flags) { f.saveOnly = true },
		"no-sudo-cache": func(f *flags) { f.noSudoCache = true },
	}},
	"get": {bools: map[string]func(*flags){
		"rendered": func(f *flags) { f.rendered = true },
		"w":        func(f *flags) { f.watch = true }, "watch": func(f *flags) { f.watch = true },
	}},
	"delete": {bools: map[string]func(*flags){"dry-run": func(f *flags) { f.dryRun = true }}},
	"adopt": {
		bools:  map[string]func(*flags){"no-sudo-cache": func(f *flags) { f.noSudoCache = true }},
		values: map[string]func(*flags, string) error{"from-scope": func(f *flags, v string) error { f.fromScope = v; return nil }},
	},
	"run": {
		bools: map[string]func(*flags){
			"dry-run": func(f *flags) { f.dryRun = true }, "no-sudo-cache": func(f *flags) { f.noSudoCache = true },
			"from-start": func(f *flags) { f.fromStart = true },
		},
		values: map[string]func(*flags, string) error{
			"with":   func(f *flags, v string) error { f.with = append(f.with, v); return nil },
			"inputs": func(f *flags, v string) error { f.inputs = v; return nil },
		},
	},
	"approve": {
		bools:  map[string]func(*flags){"reject": func(f *flags) { f.reject = true }},
		values: map[string]func(*flags, string) error{"apply": func(f *flags, v string) error { f.applyID = v; return nil }},
	},
	"store": {bools: map[string]func(*flags){
		"with-key": func(f *flags) { f.withKey = true }, "fork": func(f *flags) { f.fork = true },
	}},
	"doctor": {bools: map[string]func(*flags){"sudoers": func(f *flags) { f.sudoers = true }}},
	"mcp":    {bools: map[string]func(*flags){"action-tools": func(f *flags) { f.actionTools = true }}},
	"logs":   {bools: map[string]func(*flags){"follow": func(f *flags) { f.follow = true }}},
	"secret": {values: map[string]func(*flags, string) error{"key": func(f *flags, v string) error { f.key = v; return nil }}},
}

// parseFlags reads the flags of the command cmd from args.
func parseFlags(cmd string, args []string) (*flags, error) {
	f := &flags{}
	own := commandFlags[cmd]
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			f.dashed = true
			f.afterDash = append([]string{}, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			f.args = append(f.args, a)
			continue
		}
		name := strings.TrimLeft(a, "-")
		if fn, ok := own.bools[name]; ok {
			fn(f)
			continue
		}
		if fn, ok := common.bools[name]; ok {
			fn(f)
			continue
		}
		key, value, hasValue := strings.Cut(name, "=")
		fn, ok := own.values[key]
		if !ok {
			fn, ok = common.values[key]
		}
		if name == "build" {
			return nil, usage("%s: --build is not supported yet: the plugin of a Package from git comes from a release; to work on one, use a local Package, written ./path, whose program is built", cmd)
		}
		if !ok {
			return nil, usage("%s: unknown flag %s", cmd, a)
		}
		if !hasValue {
			if i+1 >= len(args) {
				return nil, usage("%s: flag %s needs a value", cmd, a)
			}
			i++
			value = args[i]
		}
		if err := fn(f, value); err != nil {
			return nil, err
		}
	}
	if f.dashed && cmd != "run" {
		return nil, usage("%s takes no arguments after --", cmd)
	}
	return f, nil
}
