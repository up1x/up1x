package apply

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/check"
	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/internal/rootfile"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/manifest"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/packages"
	"github.com/up1x/up1x/kernel/policy"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/workspace"
	"github.com/up1x/up1x/kernel/yamlval"
)

// CheckRequest is a check of the root files of a workspace.
type CheckRequest struct {
	// Entry and Layer are those of a WorkspaceRequest.
	Entry string
	Layer *Layer
	// Owner is the owner of the workspace.
	Owner principal.Principal
}

// Check returns what the checks of up1x check find in the root files and
// the store of the workspace, as an apply would leave it: it applies the
// files in a transaction that it always rolls back. What an apply would
// refuse the files for is among the findings, as an error. It stores,
// fetches and writes nothing, and asks no plugin. A workspace that the user
// does not trust is an error, once its files are valid, as are a Package that
// is not fetched and a layer that is not chosen or not found.
func (w *Workspace) Check(ctx context.Context, req CheckRequest) ([]check.Finding, error) {
	var l *loaded
	fetched, err := w.Fetch(ctx, FetchRequest{Entry: req.Entry, Offline: true})
	if err == nil {
		if packages.NeedsFetch(fetched) {
			return nil, errorf(jsonrpc.CodeInvalidInput, ReasonPackageNotFetched, "a Package from git is not in the cache, and a check fetches nothing; run up1x apply to fetch it")
		}
		l, err = w.load(ctx, loadOptions{entry: req.Entry, trusted: true, offline: true, fetched: fetched})
	}
	if ae, ok := errors.AsType[*Error](err); ok && ae.Reason == ReasonInvalidSpec {
		found := refusals(ae, places{})
		check.Sort(found)
		return found, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = l.root.Close() }()

	c := &checking{w: w, l: l, req: req}
	in := &check.Workspace{
		Catalog: l.cat, Policies: l.set, Owner: req.Owner.Name, Serve: w.Serve, Expr: expr.Options{Now: w.Now},
		AlwaysOn: w.Serve || w.AlwaysOn != nil && w.AlwaysOn(), Nested: workspace.Nested(l.root), Words: l.plainBooleans(), Rules: w.Rules,
	}
	var found []check.Finding
	err = w.Store.Tx(ctx, func(tx *store.Tx) error {
		if err := c.collect(ctx, tx); err != nil {
			return err
		}
		in.Objects, in.OnlyInStore, in.Lost, in.Unjudged, in.Missing = c.objects, c.onlyInStore, c.lost, c.unjudged, c.gone
		in.From, in.To = c.res.Layer.From, c.res.Layer.To
		if c.refusal == nil {
			in.Asks = c.asks(ctx, tx)
		}
		found = c.refused(check.Run(in))
		return errDryRun
	})
	if !errors.Is(err, errDryRun) {
		return nil, err
	}
	if l.curDigest != "" {
		if err := l.cur.CheckOfficialSources(w.Dir, l.cfg); err != nil {
			found = append(found, check.Finding{Level: check.LevelError, Code: ReasonInvalidSpec, Message: err.Error()})
		}
	}
	return found, nil
}

// checking gathers what a check reads.
type checking struct {
	w   *Workspace
	l   *loaded
	req CheckRequest

	// res is what the apply would do, and refusal why it is refused, if it
	// is.
	res     WorkspaceResult
	refusal *Error
	// waits names the objects to be deleted before the apply goes on, when
	// it is refused for nothing else.
	waits []string
	places

	// env judges Runs as the apply leaves the workspace, once stored set it.
	env run.Env

	objects     []check.Object
	onlyInStore []object.Object
	lost        []check.Lost
	unjudged    []check.Unjudged
	gone        []check.Missing
}

// collect applies the files in tx and gathers what the checks read. When
// the apply is refused, the objects are those that the files declare, as
// they are written.
func (c *checking) collect(ctx context.Context, tx *store.Tx) error {
	before, err := listAll(ctx, tx)
	if err != nil {
		return err
	}
	// Not SaveOnly, which leaves out the prune and what refuses it.
	err = c.w.applyTx(ctx, tx, c.l, WorkspaceRequest{
		Entry: c.req.Entry, Layer: c.req.Layer, Principal: c.req.Owner, Owner: c.req.Owner, Surface: principal.CLI, DryRun: true,
	}, &c.res)
	if ae, ok := errors.AsType[*Error](err); ok && ae.Reason != ReasonLayerRequired && ae.Reason != ReasonLayerNotFound {
		c.refusal, err = ae, nil
	}
	if err != nil {
		return err
	}
	c.declarations(before)
	c.waiting(before)
	if c.refusal != nil {
		for _, key := range slices.SortedFunc(maps.Keys(c.declared), compareKeys) {
			c.objects = append(c.objects, c.object(c.declared[key].Object, store.Owners{Object: render.FieldManagerRootFiles}))
		}
		return nil
	}
	return c.stored(ctx, tx)
}

// declarations finds what the files declare, and what of the records before
// no file does.
func (c *checking) declarations(before map[object.Key]store.Record) {
	var overlays []manifest.Manifest
	if name := c.res.Layer.To; name != "" {
		// A file that does not load is why the apply was refused.
		overlays, _ = workspace.LoadLayer(c.l.root, name)
	}
	c.places = placesOf(c.l.cat, c.l, overlays)
	keys := c.l.declarations(overlays).keys
	for _, key := range slices.SortedFunc(maps.Keys(before), compareKeys) {
		rec := before[key]
		owner := rec.Owners.Object
		if keys[key] || kernelWritten(key.APIVersion, key.Kind) || owner == render.FieldManagerKernel || owner == render.FieldManagerRootFiles ||
			strings.HasPrefix(owner, FieldManagerPackagePrefix) || render.IsChild(rec) || deleting(rec) {
			continue
		}
		c.onlyInStore = append(c.onlyInStore, rec.Object)
	}
}

// stored gathers the objects that the apply leaves in tx.
func (c *checking) stored(ctx context.Context, tx *store.Tx) error {
	after, err := listAll(ctx, tx)
	if err != nil {
		return err
	}
	present, err := presenceOf(after)
	if err != nil {
		return err
	}
	r, err := NewRenderer(ctx, tx, c.l.cat, c.l.project)
	if err != nil {
		return err
	}
	r = r.AsApplied()
	env := run.Env{Policies: c.l.set, Render: r.Render, Owner: c.req.Owner.Name, Catalog: c.l.cat}
	env.TrustAgents = !c.w.Serve && c.l.spec.ProfileOrDefault() != kinds.ProfileServe && c.w.TrustsAgents()
	c.env = env
	var reqs []policy.Request
	for _, s := range principal.Surfaces {
		for _, who := range []principal.Principal{c.req.Owner, c.req.Owner.AsAgent()} {
			reqs = append(reqs, policy.Request{Principal: who, Surface: s, Owner: c.req.Owner.Name})
		}
	}
	for _, key := range slices.SortedFunc(maps.Keys(after), compareKeys) {
		rec := after[key]
		if kernelWritten(key.APIVersion, key.Kind) || rec.Owners.Object == render.FieldManagerKernel || render.IsChild(rec) || deleting(rec) ||
			slices.ContainsFunc(c.res.Prune, func(p Prune) bool { return p.Target.Key() == key }) {
			continue
		}
		o := c.object(rec.Object, rec.Owners)
		if err := c.missing(ctx, present, r, rec, o); err != nil {
			return err
		}
		if key.APIVersion != kinds.APIVersion {
			res, err := r.Render(ctx, rec)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			// One that does not render, as it waits for the outputs of
			// another, is checked as it is declared.
			if err == nil {
				o.Result = res
				nodes, err := run.NeedRuntimeValue(ctx, tx, env, rec, res, reqs...)
				if err != nil {
					return err
				}
				for _, n := range nodes {
					c.unjudged = append(c.unjudged, check.Unjudged{Object: o, Unjudged: n})
				}
			}
		}
		c.objects = append(c.objects, o)
	}
	if c.res.Layer.From != c.res.Layer.To {
		c.drops()
	}
	return nil
}

// asks is check.Workspace.Asks, for what the apply leaves in tx.
func (c *checking) asks(ctx context.Context, tx *store.Tx) func(run.Unattended) ([]policy.Cause, bool) {
	return func(u run.Unattended) ([]policy.Cause, bool) {
		d, err := u.Evaluate(ctx, tx, c.env, c.req.Owner)
		if err != nil {
			return nil, false
		}
		return d.Causes, d.Denied
	}
}

// drops gathers what the objects lose with the change of the layer.
func (c *checking) drops() {
	for _, ch := range c.res.Changes {
		if len(ch.DroppedLabels)+len(ch.UnmatchedPolicies) == 0 {
			continue
		}
		for i := range c.objects {
			if refOf(c.objects[i].Object) == ch.Target {
				c.lost = append(c.lost, check.Lost{Object: c.objects[i], Labels: ch.DroppedLabels, Policies: ch.UnmatchedPolicies})
			}
		}
	}
}

// object returns obj, whose parts owners owns, for the checks.
func (c *checking) object(obj object.Object, owners store.Owners) check.Object {
	o := check.Object{Object: obj, Owners: owners}
	if k, err := c.l.cat.ForObject(obj.APIVersion, obj.Kind); err == nil {
		o.Kind = k
	}
	if m, ok := c.declared[obj.Key()]; ok {
		o.Position = m.Position
	}
	return o
}

// waiting finds what the apply waits for, when it is refused only until the
// Runs that delete objects of before have ended.
func (c *checking) waiting(before map[object.Key]store.Record) {
	if c.refusal == nil {
		return
	}
	switch d := c.refusal.Details.(type) {
	case DeletionDetails:
		c.waits = names([]render.ObjectRef{d.Target})
	case InUseDetails:
		if !slices.ContainsFunc(d.Objects, func(ref render.ObjectRef) bool {
			rec := before[ref.Key()]
			return !builtInOf(rec, d.Package) && !deleting(rec)
		}) {
			c.waits = names(d.Objects)
		}
	}
}

func names(refs []render.ObjectRef) []string {
	var out []string
	for _, r := range refs {
		out = append(out, r.Kind+"/"+r.Name)
	}
	return out
}

// refused adds to found why the apply would be refused, unless a check says
// it already for the same place.
func (c *checking) refused(found []check.Finding) []check.Finding {
	if c.refusal == nil {
		return found
	}
	if len(c.waits) > 0 {
		f := check.Finding{
			Level: check.LevelWarning, Code: check.WaitsForDeletion,
			Message:    "the apply waits until " + strings.Join(c.waits, ", ") + " is deleted, so some checks did not run",
			Suggestion: "run up1x apply, and up1x check again when the Runs that delete it have ended",
		}
		if d, ok := c.refusal.Details.(DeletionDetails); ok {
			f.Object = c.waits[0]
			if m, ok := c.declared[d.Target.Key()]; ok {
				f = f.At(m.Position(""))
			}
		}
		found = append(found, f)
		check.Sort(found)
		return found
	}
	checked := found
	for _, f := range refusals(c.refusal, c.places) {
		if !slices.ContainsFunc(checked, func(g check.Finding) bool {
			return g.Level == check.LevelError && f.File != "" && f.File == g.File && f.Line == g.Line && f.Column == g.Column
		}) {
			found = append(found, f)
		}
	}
	check.Sort(found)
	return found
}

// refusals returns ae, an apply that is refused, as findings: one for each
// problem that it lists, at its place in the files when they hold it.
func refusals(ae *Error, in places) []check.Finding {
	var out []check.Finding
	add := func(key object.Key, ptr, msg string) {
		f := check.Finding{Level: check.LevelError, Code: ae.Reason, Message: msg}
		if key.Kind != "" {
			f.Object = key.Kind + "/" + key.Name
		}
		out = append(out, f.At(in.of(key, ptr)))
	}
	switch d := ae.Details.(type) {
	case ProblemDetails:
		for _, p := range d.Problems {
			f := check.Finding{Level: check.LevelError, Code: ae.Reason, Message: p.Message}
			out = append(out, f.At(yamlval.Position{File: p.File, Line: p.Line, Column: p.Column}))
		}
	case ConflictDetails:
		for _, p := range d.Conflicts {
			add(p.Target.Key(), p.Field, p.Field+" is owned by "+p.Owner+"; apply with --force to take it over")
		}
	case InUseDetails:
		add(object.Key{}, "", ae.Message+": "+strings.Join(names(d.Objects), ", "))
	case InUseByDetails:
		for _, o := range d.Objects {
			for _, r := range o.Referrers {
				add(r.Key(), "", r.Kind+"/"+r.Name+" still refers to "+o.Target.Kind+"/"+o.Target.Name+", which the files no longer declare")
			}
		}
	case InvalidDetails:
		for _, o := range d.Objects {
			for _, p := range o.Problems {
				add(o.Target.Key(), p.Field, p.Field+": "+p.Message)
			}
		}
	}
	if len(out) == 0 && ae.Details == nil {
		for _, p := range ae.problems {
			add(ae.target, p.Pointer, p.Pointer+": "+p.Message)
		}
	}
	if len(out) == 0 {
		add(ae.target, "", ae.Message)
	}
	return out
}

// plainBooleans returns the plain words that YAML 1.1 reads as booleans in
// the root files, the files of Policies and those of every layer.
func (l *loaded) plainBooleans() []yamlval.Word {
	paths := slices.Clone(l.files.Paths)
	for _, item := range l.spec.Policies {
		if p, ok := item["file"].(string); ok {
			paths = append(paths, p)
		}
	}
	for _, name := range l.files.Layers {
		paths = append(paths, "up1x."+name+".yaml", "up1x."+name+".yml")
	}
	slices.Sort(paths)
	var out []yamlval.Word
	for _, p := range slices.Compact(paths) {
		// A file that cannot be read is told of where it is loaded.
		if data, err := rootfile.Read(l.root, p); err == nil {
			out = append(out, yamlval.PlainBooleans(p, data)...)
		}
	}
	return out
}
