package cli

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/pflag"

	"github.com/up1x/up1x/cmd/up1x/internal/outcome"
	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/check"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/sudoers"
	"github.com/up1x/up1x/kernel/workspace"
)

// stdinFile is what -f takes for standard input.
const stdinFile = "-"

// readManifests reads the file of -f for up1x apply. One of manifests chooses no workspace,
// so -f counts as not given from then on. given are the flags of the command.
func (f *flags) readManifests(given *pflag.FlagSet, env *Env) error {
	if f.file == "" {
		return nil
	}
	var data []byte
	var err error
	name := f.file
	if name == stdinFile {
		name = "standard input"
		data, err = io.ReadAll(env.Stdin)
	} else {
		p := name
		if !filepath.IsAbs(p) {
			p = filepath.Join(f.dir, p)
		}
		data, err = os.ReadFile(p) //nolint:gosec // The user names the file to read.
	}
	if err != nil {
		return usage("read %s: %v", name, err)
	}
	objs, entry, err := workspace.Manifests(name, data)
	switch {
	case err != nil:
		return wrongFile(err)
	case entry && f.file == stdinFile:
		return usage("-f - takes manifests without a Project; an entry file is read from its folder")
	case entry:
		return nil
	}
	for _, flag := range []string{"prune", "retry-prune", "layer", "no-layer", "locked", "offline"} {
		if given.Changed(flag) {
			return usage("--%s is for the files of a workspace, and %s holds manifests without a Project", flag, name)
		}
	}
	f.file, f.manifests = "", objs
	return nil
}

// applyManifests stores the objects of f.manifests in the workspace, and waits for the Runs
// that this makes. It returns what the API answered, or nil when nothing was applied.
func (s *session) applyManifests(ctx context.Context, f *flags) (*apply.WorkspaceResult, error) {
	var res apply.Result
	p := api.ApplyParams{Objects: f.manifests, Force: f.force, DryRun: f.dryRun, SaveOnly: f.saveOnly, NoSudoCache: f.noSudoCache}
	if err := s.call(ctx, api.MethodApply, p, &res); err != nil {
		return nil, setByFiles(err)
	}
	printChanges(s, res.Changes, false)
	stop, found := s.tellWaits(ctx, api.CheckParams{Entry: s.entry.Name}, res.Changes)
	if f.dryRun {
		conclude(s, "", true, res.Changes)
		return resultOf(res), nil
	}
	s.tellOnlyInStore(found, f.manifests)
	return resultOf(res), s.awaitApply(ctx, f, res.Changes, res.Runs, stop)
}

// tellOnlyInStore names those of objs of which found says that no file declares them.
func (s *session) tellOnlyInStore(found []check.Finding, objs []object.Object) {
	var names []string
	for _, o := range objs {
		name := o.Kind + "/" + o.Metadata.Name
		if slices.ContainsFunc(found, func(x check.Finding) bool { return x.Code == check.OnlyInStore && x.Object == name }) {
			names = append(names, outcome.Target(o.Kind, o.Metadata.Name))
		}
	}
	if len(names) > 0 {
		say(s.env.Stdout, "%s\n", sudoers.Printable(msg(msgOnlyInStore, strings.Join(names, ", "))))
	}
}

// setByFiles adds to err, when it is that of an apply of fields that the files of the
// workspace set, where to change them.
func setByFiles(err error) error {
	je, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok || je.Reason() != apply.ReasonFieldConflict {
		return err
	}
	var d apply.ConflictDetails
	if convert(je.Data.Details, &d) == nil && slices.ContainsFunc(d.Conflicts, func(c apply.Conflict) bool { return c.Owner == render.FieldManagerRootFiles }) {
		je.Message += "; " + msg(msgSetByFiles)
	}
	return err
}
