package apply

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
)

// up1x returns what tells the up1x of w from any other one.
func (w *Workspace) up1x() (store.Up1x, error) {
	digests := map[string]any{}
	for _, p := range w.Bundled {
		digests[p.Name()] = p.Digest
	}
	d, err := jcs.Digest(digests)
	if err != nil {
		return store.Up1x{}, fmt.Errorf("digest of the Packages of up1x: %w", err)
	}
	return store.Up1x{Version: w.Build, Bundled: d}, nil
}

// unfit reports that what the up1x was installed does not fit the up1x now, for
// why.
func unfit(was, now store.Up1x, why error) error {
	from, back := "up1x "+was.Version, "install up1x "+was.Version+" again"
	if was.Version == "" {
		from, back = "another up1x", "install that one again"
	}
	return &NotInstalledError{
		Message: fmt.Sprintf("this up1x is %s, and the workspace was applied with %s, whose kinds it does not fit any more; correct the files and run up1x apply, or %s", now.Version, from, back),
		Cause:   why,
	}
}

// adopt installs the Packages of this up1x in place of those of the up1x was, for l,
// whose own files are those of the latest apply. It checks every object of the store
// against the kinds as they are now, and makes no Run: the next apply converges
// those whose effective spec changed. Nothing is stored when one does not fit.
func (w *Workspace) adopt(ctx context.Context, l *loaded, was, now store.Up1x) error {
	owner := principal.User(w.Owner)
	err := w.Store.Tx(ctx, func(tx *store.Tx) error {
		recorded, _, err := tx.InstalledContent(ctx)
		if err != nil {
			return err
		}
		if recorded != l.digest {
			return errors.New("the workspace was applied meanwhile")
		}
		before, err := listAll(ctx, tx)
		if err != nil {
			return err
		}
		added := w.addedPermissions(before)
		if len(added) > 0 && l.spec.ProfileOrDefault() == kinds.ProfileServe {
			return &NotInstalledError{Message: fmt.Sprintf("this up1x, %s, gives %s, which they did not have before; an owner agrees to that with up1x apply", now.Version, tellPermissions(added))}
		}
		if err := install(ctx, tx, l, before, &store.Author{Principal: owner.String(), FieldManager: render.FieldManagerRootFiles}, w.now()); err != nil {
			return err
		}
		// The kernel does this itself, so no right is judged.
		a := &Applier{Store: w.Store, Catalog: l.cat, Project: l.project, Policies: l.set, Now: w.Now, Owner: w.Owner}
		bad := &invalidObjects{newOnly: true}
		if _, err := a.apply(ctx, tx, Request{
			FieldManager: render.FieldManagerRootFiles, Principal: owner, Surface: principal.Controller,
			SaveOnly: true, renderAll: true, invalid: bad,
		}); err != nil {
			return err
		}
		if err := bad.err(); err != nil {
			return err
		}
		if err := rebind(ctx, tx, l, before, w); err != nil {
			return err
		}
		return recordUp1x(ctx, tx, now, added, owner, principal.Controller)
	})
	if _, ok := errors.AsType[*Error](err); ok {
		return unfit(was, now, err)
	}
	return err
}

// rebind lets the Runs that wait to be judged go on with the plugins of this up1x.
func rebind(ctx context.Context, tx *store.Tx, l *loaded, before map[object.Key]store.Record, w *Workspace) error {
	was := map[string]string{}
	for _, p := range w.Bundled {
		was[p.Name()], _ = before[packageKey(p.Name())].Object.Status["digest"].(string)
	}
	r, err := NewRenderer(ctx, tx, l.cat, l.project)
	if err != nil {
		return err
	}
	return run.Rebind(ctx, tx, r.Env(run.Env{Policies: l.set, Owner: w.Owner, Catalog: l.cat}), was)
}

// recordUp1x records u as the up1x whose Packages are installed, and in the audit
// log the permissions added that its plugins have and those before had not.
func recordUp1x(ctx context.Context, tx *store.Tx, u store.Up1x, added map[string][]string, by principal.Principal, surface principal.Surface) error {
	if len(added) > 0 {
		if _, err := tx.AppendAudit(ctx, store.AuditEntry{
			Principal: by.String(), Surface: string(surface), Trust: &store.AuditTrust{Permissions: added},
		}); err != nil {
			return err
		}
	}
	return tx.SetInstalledUp1x(ctx, u)
}

// addedPermissions returns the permissions of the plugins of up1x that these lack
// in before, by plugin. One that before does not have at all has none of them.
func (w *Workspace) addedPermissions(before map[object.Key]store.Record) map[string][]string {
	out := map[string][]string{}
	for _, p := range w.Bundled {
		rec, ok := before[plugin.Key(p.Name())]
		if !ok || p.Spec.Plugin == nil {
			continue
		}
		var spec kinds.PluginSpec
		if err := value.UnmarshalValue(value.Clone(rec.Object.Spec), &spec); err != nil {
			// What cannot be read had none.
			spec.Permissions = nil
		}
		for _, perm := range p.Spec.Plugin.Permissions {
			if !slices.Contains(spec.Permissions, perm) {
				out[p.Name()] = append(out[p.Name()], perm)
			}
		}
	}
	return out
}

// tellPermissions names the permissions added, by plugin.
func tellPermissions(added map[string][]string) string {
	var out []string
	for _, name := range slices.Sorted(maps.Keys(added)) {
		out = append(out, fmt.Sprintf("the plugin %s the permissions %s", name, strings.Join(added[name], ", ")))
	}
	return strings.Join(out, ", and ")
}
