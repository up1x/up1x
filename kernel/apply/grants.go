package apply

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/files"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/rbac"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// grant brings the Secrets granted to rec up to date with u, what rec uses now: a Secret that
// nobody was judged for yet is judged for the principal, and with sent, for an
// object that the principal sent, also each that was refused before. Those of
// an object that rec refers to are judged only when that reference is new, or
// with sent: whoever gives that object another Secret says nothing of what rec
// does with it. What rec no longer uses is dropped, unless keep is set or rec
// waits, when not all of what it uses is known, or a child of it as it is stored
// still uses it. Kernel kinds run nothing, so nothing is kept of what they use.
func (rs *rights) grant(ctx context.Context, tx *store.Tx, rec store.Record, u render.Uses, sent, keep bool) error {
	if rec.Object.APIVersion == kinds.APIVersion || (rec.Granted == nil && !sent) {
		// Nobody who may use its Secrets applied it on this server yet.
		return nil
	}
	next, err := rs.kept(ctx, tx, rec, keep)
	if err != nil {
		return err
	}
	for _, s := range u.Secrets {
		if next[""][s.Secret], err = rs.grantOne(ctx, tx, rec, "", s.Secret, sent, true); err != nil {
			return err
		}
	}
	for _, o := range u.Objects {
		by := o.Object.String()
		to, k, err := rs.holding(ctx, tx, rec, o.Object)
		if err != nil {
			return err
		}
		if k == nil {
			continue
		}
		if to.Effective == nil || render.Waits(to) {
			// What it refers to is known once it renders.
			if was, ok := rec.Granted[by]; ok {
				next[by] = maps.Clone(was)
			}
			continue
		}
		if next[by] == nil {
			next[by] = map[string]bool{}
		}
		_, checked := rec.Granted[by]
		for _, s := range render.SecretRefs(k, to.Effective) {
			if next[by][s.Secret], err = rs.grantOne(ctx, tx, rec, by, s.Secret, sent, !checked); err != nil {
				return err
			}
		}
	}
	if reflect.DeepEqual(rec.Granted, next) {
		return nil
	}
	return tx.SetGranted(ctx, rec.Object.Metadata.UID, next)
}

// grantOne reports whether the Secret named name is granted to rec, itself or
// through the object by: as before, or as the principal is judged, with sent when
// it was refused before too, and when it is new, with fresh.
func (rs *rights) grantOne(ctx context.Context, tx *store.Tx, rec store.Record, by, name string, sent, fresh bool) (bool, error) {
	ok, seen := rec.Granted[by][name]
	if ok || !sent && (seen || !fresh) {
		return ok, nil
	}
	return rs.granting(ctx, tx, rec, name)
}

// kept returns what stays of what rec was granted whatever it uses now: all of it
// with keep or when rec waits, and else what keepStored keeps.
func (rs *rights) kept(ctx context.Context, tx *store.Tx, rec store.Record, keep bool) (map[string]map[string]bool, error) {
	next := map[string]map[string]bool{"": {}}
	if !keep && !render.Waits(rec) {
		return next, rs.keepStored(ctx, tx, rec, rec, next)
	}
	for by, secrets := range rec.Granted {
		next[by] = maps.Clone(secrets)
	}
	return next, nil
}

// keepStored keeps in next what rec was granted for the children of parent, rec
// itself or a Composition in it, as the store holds them: until rec converges,
// a Run on a child and the delete of rec use the Secrets of those.
func (rs *rights) keepStored(ctx context.Context, tx *store.Tx, rec, parent store.Record, next map[string]map[string]bool) error {
	rendered, _, err := render.ReadRendered(parent)
	if err != nil {
		return err
	}
	keep := func(by, name string) {
		ok, seen := rec.Granted[by][name]
		if !seen {
			return
		}
		if next[by] == nil {
			next[by] = map[string]bool{}
		}
		next[by][name] = ok
	}
	for _, c := range rendered.Composed {
		child, err := tx.Get(ctx, c.Object.Key())
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		k, err := rs.cat.ForObject(child.Object.APIVersion, child.Object.Kind)
		if err != nil || !render.IsChild(child) {
			continue
		}
		if _, uid := render.ParentKey(child); uid != parent.Object.Metadata.UID {
			continue
		}
		for _, s := range render.SecretRefs(k, child.Effective) {
			keep("", s.Secret)
		}
		stored, _, err := render.ReadRendered(child)
		if err != nil {
			return err
		}
		for _, ref := range stored.References {
			by := ref.Object.String()
			for name := range rec.Granted[by] {
				keep(by, name)
			}
		}
		if err := rs.keepStored(ctx, tx, rec, child, next); err != nil {
			return err
		}
	}
	return nil
}

// grantFailed is grant of rec, which the principal sent as it was and which
// does not render: what is written in it is judged for the principal now, and
// what its templates give once it renders again for whoever makes it so.
func (rs *rights) grantFailed(ctx context.Context, tx *store.Tx, now *Renderer, rec store.Record) error {
	u, err := rs.uses(ctx, now, rec)
	if _, invalid := errors.AsType[*Error](err); err != nil && !invalid && render.Reason(err) == "" {
		return err
	}
	return rs.grant(ctx, tx, rec, u, true, true)
}

// holding returns the object ref, which rec refers to, with its kind, or no kind
// when it refers to no Secret of its own, is gone, or counts for rec as a child in
// the same Composition.
func (rs *rights) holding(ctx context.Context, tx *store.Tx, rec store.Record, ref render.ObjectRef) (store.Record, *catalog.Kind, error) {
	k, err := rs.cat.ForObject(ref.APIVersion, ref.Kind)
	if err != nil || !render.MayHoldSecret(k) {
		return store.Record{}, nil, nil //nolint:nilerr // A kind that is gone holds none.
	}
	to, err := tx.Get(ctx, ref.Key())
	if errors.Is(err, store.ErrNotFound) {
		return store.Record{}, nil, nil
	}
	if err != nil {
		return store.Record{}, nil, err
	}
	top, err := run.TopParent(ctx, tx, to)
	if err != nil || top.Object.Metadata.UID == rec.Object.Metadata.UID {
		return store.Record{}, nil, err
	}
	return to, k, nil
}

// granting reports whether the principal may use the Secret named name for rec.
// Outside an apply, which would tell the principal, the audit log says that it
// may not.
func (rs *rights) granting(ctx context.Context, tx *store.Tx, rec store.Record, name string) (bool, error) {
	err := rs.mayUse(ctx, tx, rec, name)
	refused, ok := errors.AsType[*refusalError](err)
	if !ok {
		return err == nil, err
	}
	if rs.later {
		_, err = tx.AppendAudit(ctx, refused.entry)
		return false, err
	}
	return false, nil
}

// laterRights returns what a change outside an apply that c caused is judged
// by, or nil on a local kernel: it refuses nothing, but a Secret that an object
// comes to use by it is granted only when the principal of c may use it.
func (a *Applier) laterRights(ctx context.Context, tx *store.Tx, c cause) (*rights, error) {
	j, err := a.judge(ctx, tx, c.principal, c.surface)
	if err != nil || j == nil {
		return nil, err
	}
	return laterBy(a.Catalog, j), nil
}

func laterBy(cat *catalog.Catalog, j *rbac.Judge) *rights {
	if j == nil {
		return nil
	}
	return &rights{cat: cat, judge: j, later: true, granted: map[grant]bool{}}
}

// regrant is grant of rec, which r rendered again outside an apply. rs is nil
// on a local kernel.
func (rs *rights) regrant(ctx context.Context, r *Renderer, rec store.Record) error {
	if rs == nil || rec.Granted == nil || render.IsChild(rec) || failure(rec) != "" {
		return nil
	}
	u, err := rs.uses(ctx, r, rec)
	if err != nil {
		if render.Reason(err) == "" {
			return err
		}
		return nil
	}
	return rs.grant(ctx, r.tx, rec, u, false, false)
}

// ownFiles reads the files and folders of the workspace of a server for one
// object, of which before held those of held. Whoever applies it reads no other
// one but as an owner: it is in a folder of the server.
type ownFiles struct {
	render.FileReader
	r    *Renderer
	rec  store.Record
	held map[string]any
}

// Read implements render.FileReader.
func (f ownFiles) Read(ctx context.Context, format, path string) (map[string]any, error) {
	if _, ok := f.held[files.Key(format, path)]; !ok {
		what := "name the file or folder " + path + " of the server"
		if !f.r.rights.mayTell(f.rec.Object.Key()) {
			what = "make an object that it may not read name another file or folder of the server"
		}
		if err := f.r.rights.judge.Owner(what); err != nil {
			// Of a child it would become a problem of its parent.
			f.r.read.err = err
			return nil, err
		}
	}
	return f.FileReader.Read(ctx, format, path)
}

// filesOf returns what reads the files that rec names, as the principal may.
func (r *Renderer) filesOf(rec store.Record) render.FileReader {
	if r.rights == nil || r.r.Files == nil {
		return r.r.Files
	}
	return ownFiles{FileReader: r.r.Files, r: r, rec: rec, held: r.rights.before[rec.Object.Key()].Files}
}

// seen leaves out of res what it says of objects that the principal may not
// get, as they were or as they are now: another object as a whole, and of one
// that it sent, but does not know, what changes in it. The Runs of those, and one that was
// there already of an object that it may not get, are kept in Hidden.
func (rs *rights) seen(ctx context.Context, tx *store.Tx, res *Result) error {
	if rs == nil {
		return nil
	}
	var changes []Change
	hidden := map[string]bool{}
	for _, ch := range res.Changes {
		key := ch.Target.Key()
		rec, err := tx.Get(ctx, key)
		err = rs.judge.MayOn(kinds.VerbGet, key, "", rec, err)
		if _, ok := errors.AsType[*rbac.Error](err); err != nil && !ok {
			return err
		}
		if err != nil && ch.Converge.open() && ch.Converge.existing {
			hidden[ch.Converge.Name] = true
			ref := *ch.Converge
			ref.Name, ch.Converge = "", &ref
		}
		known := err == nil && rs.mayTell(key)
		if !rs.knew(key) {
			ch.Diff = slices.Clone(ch.Diff)
			for i := range ch.Diff {
				ch.Diff[i].Was = nil
			}
		}
		switch _, sent := rs.sent[key]; {
		case rs.sent[key] || known:
			changes = append(changes, ch)
		case sent:
			c := Change{Target: ch.Target, Op: ch.Op, Converge: ch.Converge, Prune: ch.Prune}
			if len(ch.Warnings) > 0 {
				c.Warnings = []string{warnFailed}
			}
			changes = append(changes, c)
		case ch.Converge.open():
			hidden[ch.Converge.Name] = true
		}
	}
	res.Changes = changes
	for _, name := range res.Runs {
		if hidden[name] {
			res.Hidden = append(res.Hidden, name)
		}
	}
	res.Runs = slices.DeleteFunc(res.Runs, func(name string) bool { return hidden[name] })
	return nil
}

// patchable returns err, for which the Overlays that target obj do not patch
// it, without what it says of them when the principal may not get one of them.
func (rs *rights) patchable(r *Renderer, obj object.Object, err error) error {
	if rs == nil {
		return err
	}
	for _, name := range r.overlays.Names(obj) {
		key := object.Key{APIVersion: kinds.APIVersion, Kind: kinds.Overlay, Namespace: object.DefaultNamespace, Name: name}
		if !rs.mayTell(key) {
			return errors.New("an Overlay does not patch it: ask someone who may read the Overlays")
		}
	}
	return err
}
