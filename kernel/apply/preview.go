package apply

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/check"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/manifest"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/userconfig"
	"github.com/up1x/up1x/kernel/yamlval"
)

// Preview is what describes the kinds of a workspace that was never applied.
type Preview struct {
	// Installed has the kinds, and the Packages that bring them. Its Policies may be nil.
	Installed *Installed
	// FromFiles reports that they are those that the files would install, but for those of
	// Packages from outside that the user does not trust, rather than those of up1x alone.
	FromFiles bool
	// Problem is why an apply of the files would be refused, or that it has to fetch a Package
	// first, or nil.
	Problem error
}

// Preview returns what the files of the workspace would install, or nil once there was an
// apply. As Check does, it stores, fetches and writes nothing, and asks no plugin. Files that
// do not load leave the kinds of up1x itself.
func (w *Workspace) Preview(ctx context.Context, req CheckRequest) (*Preview, error) {
	latest, _, err := w.latest(ctx)
	if err != nil || latest.applied {
		return nil, err
	}
	// Loading the files does not read the fields of their objects, where most mistakes are.
	// An apply does not go by the rules, so what only they find is no problem here.
	unruled := *w
	unruled.Rules = nil
	found, problem := unruled.Check(ctx, req)
	if problem == nil {
		problem = refusalOf(found)
	}
	in, err := w.fromFiles(ctx, req.Entry)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err == nil {
		return &Preview{Installed: in, FromFiles: true, Problem: problem}, nil
	}
	// The files are not wrong when a Package that they list is only not fetched yet.
	if ae, ok := errors.AsType[*Error](problem); !ok || ae.Reason != ReasonPackageNotFetched {
		problem = err
	}
	in, err = w.bundled()
	return &Preview{Installed: in, Problem: problem}, err
}

// refusalOf returns the errors among found as one, or nil when there is none.
func refusalOf(found []check.Finding) error {
	var errs yamlval.Errors
	for _, f := range found {
		if f.Level != check.LevelError {
			continue
		}
		text := f.Message
		if f.Object != "" && !strings.Contains(text, f.Object) {
			text = f.Object + ": " + text
		}
		errs.Add(yamlval.Position{File: f.File, Line: f.Line, Column: f.Column}, text)
	}
	if len(errs) == 0 {
		return nil
	}
	return problems(errs)
}

// fromFiles returns what the files install, also when they declare objects that do not fit it.
func (w *Workspace) fromFiles(ctx context.Context, entry string) (*Installed, error) {
	l, err := w.read(entry, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = l.root.Close() }()
	if err := w.checkTrust(l); err != nil {
		if ae, ok := errors.AsType[*Error](err); !ok || ae.Reason != ReasonWorkspaceNotTrusted {
			return nil, err
		}
		// Nothing in the place of each is passed over, and keeps those of the others.
		items, _ := l.files.Project.Object.Spec["packages"].([]any)
		for i, v := range items {
			if item, _ := v.(string); slices.Contains(l.outside, item) {
				items[i] = nil
			}
		}
	}
	if err := w.loadFiles(ctx, l, loadOptions{offline: true}); l.cat == nil {
		return nil, err
	}
	return l.installed(), nil
}

// bundled returns what every workspace has installed.
func (w *Workspace) bundled() (*Installed, error) {
	none := manifest.New(object.Object{APIVersion: kinds.APIVersion, Kind: kinds.Project, Metadata: object.Meta{Name: "none"}}, manifest.Source{})
	cat, _, err := catalog.Install(&none, w.Bundled, &userconfig.Config{})
	if err != nil {
		return nil, err
	}
	profile := kinds.ProfileLocal
	if w.Serve {
		profile = kinds.ProfileServe
	}
	return &Installed{Catalog: cat, Packages: w.Bundled, Project: render.Project{Profile: string(profile)}}, nil
}
