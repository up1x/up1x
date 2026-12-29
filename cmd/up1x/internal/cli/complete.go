package cli

import (
	"cmp"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/sudoers"
	"github.com/up1x/up1x/kernel/workspace"
)

// objectNames completes an argument of a command that takes up to most objects, with the
// objects that the files of the workspace declare: as <kind>/<name> or, for up1x run and
// until a slash is typed, by the name alone of what is there to be run. A shell asks at
// each press of Tab, so it reads the files alone: it starts and asks no kernel, writes
// nothing, not even the up1x folder of the user, and what is wrong with a file is left to
// the command itself.
//
// shortcut: what only the store holds, the children of a Composition and the kinds of other
// Packages are not offered, ask a kernel that already runs once they are missed.
func (t *tree) objectNames(most int) cobra.CompletionFunc {
	return func(cmd *cobra.Command, args []string, typed string) ([]cobra.Completion, cobra.ShellCompDirective) {
		if len(args) >= most {
			return nil, cobra.ShellCompDirectiveDefault
		}
		const only = cobra.ShellCompDirectiveNoFileComp
		own, err := ownKinds(cmd.Context(), t.env)
		if err != nil {
			return nil, only
		}
		kindText, _, full := strings.Cut(typed, "/")
		asked, err := findKind(own, kindText)
		if full && (err != nil || asked == nil) {
			return nil, only
		}
		var out []cobra.Completion
		for _, o := range t.declared() {
			i := slices.IndexFunc(own, func(k api.KindInfo) bool {
				return o.Kind == k.Names.Kind && o.APIVersion == k.APIVersion || o.key != "" && o.key == k.Shorthand
			})
			if i < 0 || object.CheckName(o.Metadata.Name) != nil {
				continue
			}
			k, text := &own[i], o.Metadata.Name
			switch {
			case full && k != asked:
				continue
			case full:
				text = kindText + "/" + text
			case cmd.Name() != "run":
				text = cmp.Or(k.Names.Singular, strings.ToLower(k.Names.Kind)) + "/" + text
			case !runsByName(k) || slices.ContainsFunc(cmd.Commands(), func(c *cobra.Command) bool { return c.Name() == text }):
				continue
			}
			if !strings.HasPrefix(text, typed) || slices.Contains(args, text) {
				continue
			}
			about, _ := o.Spec["description"].(string)
			about, _, _ = strings.Cut(about, "\n")
			out = append(out, cobra.CompletionWithDesc(text, sudoers.Printable(about)))
		}
		slices.Sort(out)
		// A command and a workflow may have one name, which is offered once.
		return slices.CompactFunc(out, func(a, b cobra.Completion) bool {
			a, _, _ = strings.Cut(a, "\t")
			b, _, _ = strings.Cut(b, "\t")
			return a == b
		}), only
	}
}

// declaredObject is an object that a file declares: a manifest, or an item under the
// shorthand key key, which has no APIVersion and Kind.
type declaredObject struct {
	object.Object
	key string
}

// declared returns the objects in the files of the workspace that the flags choose, or none
// when it does not load, or is on a server.
func (t *tree) declared() []declaredObject {
	if t.f.context != "" || t.env.getenv(envContext) != "" {
		return nil
	}
	e, err := workspace.Find(workspace.Query{Dir: t.f.dir, File: t.f.file, Global: t.f.global, Project: t.f.project})
	if err != nil {
		return nil
	}
	root, err := os.OpenRoot(e.Dir)
	if err != nil {
		return nil
	}
	defer func() { _ = root.Close() }()
	files, err := workspace.Load(root, e.Name)
	if err != nil {
		return nil
	}
	var out []declaredObject
	for i := range files.Manifests {
		out = append(out, declaredObject{Object: files.Manifests[i].Object})
	}
	for _, s := range files.Shorthands {
		out = append(out, declaredObject{Metadata: s.Metadata, Spec: s.Spec, key: s.Key})
	}
	return out
}
