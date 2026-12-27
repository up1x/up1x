package cli

import (
	"cmp"
	"context"
	_ "embed"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/userconfig"
	"github.com/up1x/up1x/kernel/workspace"
)

// The versions of the official Packages that a new workspace asks for: those of the
// latest release. A test keeps them the same as in plugins.
const (
	initExec    = "0.1.0-alpha.1"
	initRuntime = "0.1.0-alpha.1"
)

// initFile is the entry file of a new workspace, with {{name}} for the name of its
// Project and {{exec}} and {{runtime}} for the versions above.
//
//go:embed init.yaml
var initFile string

// cmdInit writes the entry file of a new workspace, and nothing else: it starts no
// kernel, fetches nothing and trusts nothing, so an agent may use it.
func cmdInit(_ context.Context, env *Env, f *flags) error {
	if f.file != "" || f.context != "" {
		return usage("up1x init makes a workspace of this folder, of that of -C, or of one of its own with -g or -p, so -f and --context cannot be given")
	}
	cfg, err := readConfig()
	if err != nil {
		return err
	}
	// The user could not use a workspace that belongs to root.
	if os.Getuid() == 0 && !cfg.AllowRoot && !principal.AllowRoot(env.getenv(principal.EnvAllowRoot)) {
		return principal.ErrRoot
	}
	dir, where, call := f.dir, "in its folder", program
	switch {
	case f.global:
		if dir, err = userconfig.GlobalDir(); err != nil {
			return err
		}
		where, call = "in any folder", program+" -g"
	case f.project != "":
		if dir, err = workspace.NewProjectDir(f.project); err != nil {
			return usage("%v", err)
		}
		where, call = "in any folder", program+" -p "+f.project
	}
	if where != "in its folder" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return err
	}
	name := cmp.Or(f.project, projectName(filepath.Base(dir)))
	if parseLine("k: " + name)["k"] != any(name) {
		name = strconv.Quote(name) // It would be read as a number, or as true.
	}
	content := strings.NewReplacer("{{name}}", name, "{{exec}}", initExec, "{{runtime}}", initRuntime).Replace(initFile)
	file, outer, err := workspace.Create(dir, []byte(content))
	if err != nil {
		return usage("%v", err)
	}
	if outer != "" {
		say(env.Stderr, "warning: %s\n", msg(msgInitInside, outer))
	}
	say(env.Stdout, "%s\n", msg(msgInitWritten, file, where, call))
	return nil
}

// projectName returns the name of the Project of a folder named folder: its letters
// from a to z and digits in lowercase, with a dash for what is between them.
func projectName(folder string) string {
	words := strings.FieldsFunc(strings.ToLower(folder), func(r rune) bool { return (r < 'a' || r > 'z') && (r < '0' || r > '9') })
	name := strings.Join(words, "-")
	if name == "" {
		return "workspace"
	}
	return strings.TrimRight(name[:min(len(name), 63)], "-")
}
