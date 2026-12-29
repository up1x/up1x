package cli

import (
	"cmp"
	"context"
	_ "embed"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/sudoers"
	"github.com/up1x/up1x/kernel/userconfig"
	"github.com/up1x/up1x/kernel/workspace"
)

// initFile is the entry file of a new workspace, with {{name}} for the name of its
// Project.
//
//go:embed init.yaml
var initFile string

// cmdInit writes the entry file of a new workspace, and nothing else: it starts no
// kernel, fetches nothing and trusts nothing, so an agent may use it. In a folder with
// manifests the file includes those, and otherwise it has an example.
func cmdInit(ctx context.Context, env *Env, f *flags) error {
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
	own, err := ownKinds(ctx, env)
	if err != nil {
		return err
	}
	include, groups, err := workspace.Includable(dir, func(group string) bool {
		return slices.ContainsFunc(own, func(k api.KindInfo) bool { return groupOf(k.APIVersion) == group })
	})
	if err != nil {
		return usage("%v", err)
	}
	name := quoted(cmp.Or(f.project, projectName(filepath.Base(dir))))
	content := strings.ReplaceAll(initFile, "{{name}}", name)
	if len(include) > 0 {
		content = "up1x: 1\nproject: { name: " + name + " }\ninclude:\n"
		for _, pattern := range include {
			content += "  - " + quoted(pattern) + "\n"
		}
	}
	file, outer, err := workspace.Create(dir, []byte(content))
	if err != nil {
		return usage("%v", err)
	}
	if outer != "" {
		say(env.Stderr, "warning: %s\n", msg(msgInitInside, outer))
	}
	if len(include) == 0 {
		say(env.Stdout, "%s\n", msg(msgInitWritten, file, where, call))
		return nil
	}
	if len(groups) > 0 {
		say(env.Stderr, "warning: %s\n", sudoers.Printable(msg(msgInitGroups, strings.Join(groups, ", "))))
	}
	say(env.Stdout, "%s\n", msg(msgInitIncludes, file, sudoers.Printable(strings.Join(include, ", ")), where, call))
	return nil
}

// quoted returns text as a value in YAML, in quotes when it would be read as something
// else, such as a number.
func quoted(text string) string {
	if parseLine("k: " + text)["k"] == any(text) {
		return text
	}
	return strconv.Quote(text)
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
