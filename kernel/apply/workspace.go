package apply

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/check"
	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/ids"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/lock"
	"github.com/up1x/up1x/kernel/manifest"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/overlay"
	"github.com/up1x/up1x/kernel/packages"
	"github.com/up1x/up1x/kernel/policy"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/tools"
	"github.com/up1x/up1x/kernel/userconfig"
	"github.com/up1x/up1x/kernel/value"
	"github.com/up1x/up1x/kernel/workspace"
	"github.com/up1x/up1x/kernel/yamlval"
)

// FieldManagerPackagePrefix starts the field manager of the built-in
// objects of a Package: package/<name>.
const FieldManagerPackagePrefix = "package/"

// Reasons of a prune.
const (
	// PruneNotDeclared is an object that the root files declared and no
	// longer do.
	PruneNotDeclared = "NotDeclared"
	// PruneNotBuiltIn is a built-in object of a Package that the Package no
	// longer creates under the security profile of the Project.
	PruneNotBuiltIn = "NotBuiltIn"
)

// The lease that serializes the applies of the root files of a workspace.
const (
	workspaceLease store.LeaseKey = "workspace-apply"
	leaseTTL                      = time.Minute
	leaseRenewal                  = 20 * time.Second
	leaseRetry                    = 100 * time.Millisecond
)

// statusLayer is the member of the status of the Project that records the
// active layer.
const statusLayer = "layer"

// Workspace applies the root files of the workspace in a folder to a
// store: it loads them and the Packages they list, checks that the user
// trusts those from outside the workspace, installs the Packages, and applies
// the objects of the root files and the built-in objects of the Packages.
type Workspace struct {
	Store *store.Store
	// Config is the up1x folder of the user, which holds the
	// configuration and the trust records.
	Config *userconfig.Folder
	// Cache is the folder that Packages from git are kept in, that of
	// packages.CacheDir when empty.
	Cache string
	// GitEnv holds variables for the git that fetches Packages, by name, that
	// the environment of the kernel may lack.
	GitEnv map[string]string
	// Releases is that of packages.Options, for tests.
	Releases http.RoundTripper
	// Bundled are the Packages that are part of up1x, which every workspace has
	// installed.
	Bundled []*packages.Package
	// Build tells the up1x that Bundled are part of from any other one.
	Build string
	// Dir is the workspace folder.
	Dir string
	// Entry is the path of the entry file relative to Dir, up1x.yaml when
	// empty.
	Entry string
	// Now returns the current time. Nil means time.Now.
	Now func() time.Time
	// Current is what the store has installed, which the kernel sets once
	// it loads the workspace and after every apply. With it, an apply that
	// removes a Package deletes the built-in objects that remain of it,
	// through Runs of the kinds of the Package.
	Current *Installed
	// Validate, when set, asks the plugins that own kinds from Packages
	// whether the objects of those kinds that an apply changes are valid,
	// before anything is stored.
	Validate ValidateFunc
	// Stored, when set, takes what an apply installed as soon as it is stored, before
	// anything else is written: that would go by what was installed before. It must not
	// use the store.
	Stored func(*Installed)
	// Rules check the objects of the kinds of Packages in Check.
	Rules []check.Rule
	// AlwaysOn, when set, reports that a kernel service keeps the kernel running.
	AlwaysOn func() bool
	// Tools checks the tools of the Packages for the install table; nil
	// checks none.
	Tools *tools.Checker
	// Serve and Owner are those of an Applier. The profile of the Project is
	// then serve, whatever its files say.
	Serve bool
	Owner string
}

// Layer chooses the layer of an apply.
type Layer struct {
	// Name is the layer to make active.
	Name string
	// None makes no layer active.
	None bool
}

// WorkspaceRequest is an apply of the root files of a workspace.
type WorkspaceRequest struct {
	// Entry is the entry file to read instead of that of the Workspace,
	// relative to its Dir; empty reads that one.
	Entry string
	// Principal is the origin principal of the apply.
	Principal principal.Principal
	// Owner is the owner of the workspace, on whose behalf the built-in
	// objects of the Packages are applied.
	Owner principal.Principal
	// Layer chooses the active layer; nil keeps the one the store records.
	Layer *Layer
	// Update resolves Packages from git again, rather than take what the
	// lock file records of them.
	Update *Update
	// Locked refuses an apply whose lock would change.
	Locked bool
	// Offline takes Packages from git from the cache alone.
	Offline bool
	// Fetched is what Fetch found, so that the apply fetches nothing. Nil
	// makes the apply fetch. An apply of files that changed since is refused
	// with ReasonWorkspaceChanged.
	Fetched map[string]packages.Fetched
	// Confirm is the digest of the install table that the user confirmed.
	Confirm string
	// Force moves to the root files the parts that another field manager
	// owns and that they write with another value. An agent never may.
	Force bool
	// DryRun computes what the apply would do without storing or writing
	// anything.
	DryRun bool
	// Surface is the surface of the apply, which its Runs carry.
	Surface principal.Surface
	// SaveOnly stores the spec only: the converge and the prune wait for
	// the next apply.
	SaveOnly bool
	// NoPrune keeps the objects that the root files no longer declare, for
	// now: their prune waits for the next apply that prunes.
	NoPrune bool
	// RetryPrune proposes again the prunes that a person rejected.
	RetryPrune bool
	// NoSudoCache keeps the passwords of the privileges of the Runs it
	// causes out of the cache of the kernel.
	NoSudoCache bool
}

// Update chooses the Packages from git to resolve again.
type Update struct {
	// Package is the name of one Package of the lock file; empty is all.
	Package string
}

// WorkspaceResult is what an apply of the root files did, or would do for
// a dry run.
type WorkspaceResult struct {
	// ApplyID identifies the apply, for the Runs it causes.
	ApplyID string `json:"applyId"`
	// Changes are the changes of the objects: the objects it forgets, the
	// built-in objects of each Package, then the objects of the root files,
	// each followed by the objects it rendered again.
	Changes []Change `json:"changes,omitzero"`
	// Prune are the objects to delete through a Run, sorted.
	Prune []Prune `json:"prune,omitzero"`
	// PrunePostponed counts the prunes that SaveOnly or NoPrune put off.
	PrunePostponed int `json:"prunePostponed,omitzero"`
	// Held are the prunes that are not proposed, with why.
	Held []HeldPrune `json:"held,omitzero"`
	// NoneActive are the kinds whose objects their plugin serves as event sources, such as
	// Trigger, of which the apply deleted or suspended the last active object, sorted.
	NoneActive []string `json:"noneActive,omitzero"`
	// Runs are those of Result.
	Runs []string `json:"runs,omitzero"`
	// LockChanges describe how the lock changes.
	LockChanges []string    `json:"lockChanges,omitzero"`
	Layer       LayerChange `json:"layer"`
	Warnings    []string    `json:"warnings,omitzero"`
	// NeedsConfirmation is the install table that the user must confirm,
	// by its digest, before the Packages are installed. Nothing is stored
	// while it is set, except for a dry run, which goes on.
	NeedsConfirmation *InstallTable `json:"needsConfirmation,omitzero"`
	// Installed is what the apply installed, which Workspace.Stored got too. It is
	// nil when nothing was stored.
	Installed *Installed `json:"-"`
}

// LayerChange is the active layer before and after an apply, empty for no
// layer.
type LayerChange struct {
	From string `json:"from,omitzero"`
	To   string `json:"to,omitzero"`
}

// HeldPrune is a prune that an apply does not propose: its condition, and
// the Policy that denies it, if any.
type HeldPrune struct {
	Target    render.ObjectRef `json:"target"`
	Condition string           `json:"condition"`
	Policy    string           `json:"policy,omitzero"`
}

// Prune is an object that the root files or a Package no longer declare,
// to delete through a Run.
type Prune struct {
	Target render.ObjectRef `json:"target"`
	Reason string           `json:"reason"`
	// Parts are the parts of the object that other field managers own,
	// which go with it.
	Parts []Part `json:"parts,omitzero"`
}

// Part is a part of an object with its owner.
type Part struct {
	// Field is the part as a JSON Pointer, such as /spec/env.
	Field string `json:"field"`
	Owner string `json:"owner"`
}

// Installed is what a workspace has installed.
type Installed struct {
	Catalog  *catalog.Catalog
	Policies *policy.Set
	Packages []*packages.Package
	Project  render.Project
	// PrivilegeCache is how long the kernel keeps the password of a
	// privilege in memory, as the Project says; 0 keeps none.
	PrivilegeCache time.Duration
}

// NotInstalledError explains why the files of the workspace are not what
// the store has installed, so the kernel has nothing installed until the
// next apply.
type NotInstalledError struct {
	// Message says what to do, for the condition of the Runs that wait.
	Message string
	// Cause is what loading the files gave, if it failed.
	Cause error
}

func (e *NotInstalledError) Error() string { return e.Message }

func (e *NotInstalledError) Unwrap() error { return e.Cause }

// Installed returns what the store has installed, for a kernel that starts:
// it loads the files of the workspace as an apply does, from the entry file
// that the latest stored apply read, without writing anything, and returns
// what they install only when its digest is the one that apply recorded, they
// make the same traits heavier and the profile is the same, which that digest
// leaves out.
// The Project is the one in the store. Nothing is fetched. When another up1x installed
// it, the Packages of this one take the place of those, unless something does not
// fit them. Otherwise the error is a *NotInstalledError.
func (w *Workspace) Installed(ctx context.Context) (*Installed, error) {
	latest, project, err := w.latest(ctx)
	if err != nil {
		return nil, err
	}
	if !latest.applied || project == nil {
		return nil, &NotInstalledError{Message: "the workspace has not been applied yet; run up1x apply"}
	}
	changed := func(cause error) error {
		if latest.content == "" {
			return &NotInstalledError{Message: "the workspace was applied with an older up1x, which did not record what it installed; run up1x apply", Cause: cause}
		}
		return &NotInstalledError{Message: "the workspace files changed since the latest apply; run up1x apply", Cause: cause}
	}
	found, err := w.Fetch(ctx, FetchRequest{Entry: latest.entry, Offline: true})
	if err != nil {
		return nil, changed(err)
	}
	if packages.NotCached(found) {
		_, err := w.load(ctx, loadOptions{entry: latest.entry, trusted: true, fetched: found})
		return nil, &NotInstalledError{Message: "a Package from git is no longer in the cache; run up1x apply to fetch it again", Cause: err}
	}
	up1x, err := w.up1x()
	if err != nil {
		return nil, err
	}
	l, err := w.load(ctx, loadOptions{entry: latest.entry, trusted: true, fetched: found})
	if ae, ok := errors.AsType[*Error](err); ok && ae.Reason == ReasonInvalidSpec && latest.content != "" && latest.up1x != up1x {
		return nil, unfit(latest.up1x, up1x, err)
	}
	if err != nil {
		return nil, changed(err)
	}
	defer func() { _ = l.root.Close() }()
	if l.digest != latest.content {
		return nil, changed(nil)
	}
	var spec kinds.ProjectSpec
	if err := value.UnmarshalValue(project.Object.Spec, &spec); err != nil {
		return nil, fmt.Errorf("read the stored Project: %w", err)
	}
	if !reflect.DeepEqual(l.spec.Traits, spec.Traits) {
		return nil, changed(nil)
	}
	if stored, now := spec.ProfileOrDefault(), l.spec.ProfileOrDefault(); stored != now {
		// Only a server and a local kernel that share the store differ so, as
		// the lock tells a change of the files.
		return nil, &NotInstalledError{Message: fmt.Sprintf("the latest apply was that of a kernel with the profile %s, and this one has %s; run up1x apply", stored, now)}
	}
	p := render.Project{Name: project.Object.Metadata.Name, Timezone: spec.Timezone, Profile: string(spec.ProfileOrDefault())}
	if latest.up1x != up1x {
		if err := w.adopt(ctx, l, latest.up1x, up1x); err != nil {
			return nil, err
		}
	}
	return &Installed{Catalog: l.cat, Policies: l.set, Packages: l.pkgs, Project: p, PrivilegeCache: spec.PrivilegeCache()}, nil
}

// latest is what the store records of the latest apply of the workspace.
type latest struct {
	// content is the digest of what it installed, entry its entry file, and up1x the
	// one that did it. applied is false when there was none.
	content, entry string
	up1x           store.Up1x
	applied        bool
}

// latest returns what the store records of the latest apply, and its Project, nil when
// there is none.
func (w *Workspace) latest(ctx context.Context) (of latest, project *store.Record, err error) {
	err = w.Store.Tx(ctx, func(tx *store.Tx) error {
		var err error
		if of.content, of.applied, err = tx.InstalledContent(ctx); err != nil {
			return err
		}
		if of.entry, err = tx.InstalledEntry(ctx); err != nil {
			return err
		}
		if of.up1x, err = tx.InstalledUp1x(ctx); err != nil {
			return err
		}
		page, err := tx.List(ctx, store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Project})
		if err == nil && len(page.Items) == 1 {
			project = &page.Items[0]
		}
		return err
	})
	return of, project, err
}

// TrustResult is what trusting a workspace showed and wrote.
type TrustResult struct {
	Table       *InstallTable `json:"table"`
	LockChanges []string      `json:"lockChanges,omitzero"`
	Warnings    []string      `json:"warnings,omitzero"`
	// Agents reports that an agent at the command line is judged as the user in
	// the workspace.
	Agents bool `json:"agents,omitzero"`
}

// Apply applies the root files of the workspace, one apply of the
// workspace at a time: the next waits and then reads the files as they are.
func (w *Workspace) Apply(ctx context.Context, req WorkspaceRequest) (*WorkspaceResult, error) {
	id := ids.New()
	release, err := w.serialize(ctx, id)
	if err != nil {
		return nil, err
	}
	defer release()
	l, err := w.load(ctx, loadOptions{entry: req.Entry, trusted: true, offline: req.Offline, update: req.Update, fetched: req.Fetched})
	if err != nil {
		return nil, err
	}
	defer func() { _ = l.root.Close() }()

	if err := l.first(req); err != nil {
		return nil, err
	}
	res := &WorkspaceResult{ApplyID: id, Warnings: l.warnings}
	changes := lock.Diff(l.cur, l.lock)
	res.LockChanges = l.lockChanges(changes)
	lockChanges := l.lockDigest != l.curDigest
	if req.Locked && lockChanges {
		e := errorf(jsonrpc.CodeConflict, ReasonLockOutdated, "%s would change, and the apply is locked; run up1x lock update to update it", lock.File)
		e.Details = LockDetails{Changes: res.LockChanges}
		return nil, e
	}
	otherObjects := l.recorded && l.otherObjects()
	asks := needsConfirmation(changes) || otherObjects
	l.answered(asks)
	if otherObjects && l.rule == "" {
		res.Warnings = append(res.Warnings, fmt.Sprintf("the workspace was trusted with the security profile %s and has %s now, which brings other built-in objects of its Packages from outside", l.shown, l.spec.ProfileOrDefault()))
	}
	if asks && l.rule == "" {
		if req.Principal.IsAgent() {
			return nil, agentCannotTrust()
		}
		table, err := l.table(ctx, w.Store, changes, w.Tools)
		if err != nil {
			return nil, err
		}
		if req.Confirm != table.Digest {
			res.NeedsConfirmation = table
			if !req.DryRun {
				return res, nil
			}
		}
	}

	ctx, check, err := w.validate(ctx, l, req, res)
	if err != nil {
		return nil, l.place(err, res)
	}
	if err := w.store(ctx, l, req, res, check); err != nil {
		return nil, l.place(err, res)
	}
	if req.DryRun {
		return res, nil
	}
	if lockChanges || !l.known || l.shown != l.spec.ProfileOrDefault() {
		if err := w.writeLock(l); err != nil {
			return nil, err
		}
	}
	return res, nil
}

// first refuses the first apply of a workspace to an agent, unless a rule of the
// user trusts the workspace: what the folder holds runs from then on, which
// the user says by applying it once.
func (l *loaded) first(req WorkspaceRequest) error {
	switch {
	case l.known || req.DryRun:
		return nil
	case !req.Principal.IsAgent():
		if len(l.outside) == 0 {
			// The user trusts it, not the rule.
			l.rule, l.recorded = "", true
		}
		return nil
	case l.rule != "":
		return nil
	}
	return errorf(jsonrpc.CodeDenied, ReasonOwnerAppliesFirst, "an agent does not apply a workspace that its owner has not applied yet; ask the owner to look at it and to run up1x apply once in their own terminal")
}

// lockChanges describes how the lock file changes: what it no longer records, and
// changes.
func (l *loaded) lockChanges(changes []lock.Change) []string {
	out := slices.Clone(l.cur.Left)
	for _, c := range changes {
		out = append(out, c.String())
	}
	return out
}

// installed returns what l installs.
func (l *loaded) installed() *Installed {
	return &Installed{Catalog: l.cat, Policies: l.set, Packages: l.pkgs, Project: l.project, PrivilegeCache: l.spec.PrivilegeCache()}
}

// previous returns what the latest stored apply installed, for an apply of l,
// whose files changed since, to delete what they no longer have. It takes the
// Project and the Policies from the store as tx sees it, and the Packages from
// the cache and the workspace, and fails unless these are the very content that
// apply recorded.
func (w *Workspace) previous(ctx context.Context, tx *store.Tx, l *loaded) (*Installed, error) {
	if w.Current != nil {
		return w.Current, nil
	}
	if l.previous != nil {
		return l.previous, nil
	}
	recorded, _, err := tx.InstalledContent(ctx)
	if err != nil {
		return nil, err
	}
	was := &loaded{root: l.root, entry: l.entry, files: &workspace.Files{}, cur: l.cur, curDigest: l.curDigest}
	recs, err := listAll(ctx, tx)
	if err != nil {
		return nil, err
	}
	for _, key := range slices.SortedFunc(maps.Keys(recs), compareKeys) {
		m := manifest.New(declared(recs[key].Object), manifest.Source{})
		switch {
		case key.APIVersion != kinds.APIVersion:
		case key.Kind == kinds.Policy:
			was.files.Manifests = append(was.files.Manifests, m)
		case key.Kind == kinds.Project:
			was.files.Project = m
		}
	}
	if w.Serve {
		// The store has the profile of the server, and the digest is that of
		// the files.
		p := &was.files.Project.Object
		spec := map[string]any{}
		maps.Copy(spec, p.Spec)
		spec["profile"] = string(l.profile)
		p.Spec = spec
	}
	if err := w.loadFiles(ctx, was, loadOptions{offline: true}); err != nil {
		return nil, err
	}
	if was.digest != recorded {
		return nil, errors.New("the Packages or the files of Policies that it listed changed since")
	}
	l.previous = was.installed()
	return l.previous, nil
}

// TrustRequest is a trust of the workspace.
type TrustRequest struct {
	Principal principal.Principal
	// Surface is the surface of the trust.
	Surface principal.Surface
	// Agents, when set, changes whether an agent at the command line is judged
	// as the user in the workspace.
	Agents *bool
	// Expect, when set, is the Digest of the NotTrustedDetails that the user was
	// shown: a workspace that is no longer so is refused with those of now.
	Expect string
	// Entry, Offline and Fetched are those of a WorkspaceRequest.
	Entry   string
	Offline bool
	Fetched map[string]packages.Fetched
}

// FetchRequest is a fetch of the Packages that an apply or a trust needs.
type FetchRequest struct {
	Principal principal.Principal
	// Entry is that of the WorkspaceRequest.
	Entry string
	// Trust fetches for a trust, which the workspace need not have yet, and
	// Expect is that of the TrustRequest.
	Trust  bool
	Expect string
	// Offline fetches nothing, and finds what the cache holds.
	Offline bool
	// Update is that of the WorkspaceRequest.
	Update *Update
}

// Fetch puts in the cache the Packages from git that the root files list as
// they are now, and returns what it found, for an apply or a trust. Fetching
// may take minutes, so it waits for no apply and holds up none. A workspace
// that the user does not trust is refused, unless it is about to be.
func (w *Workspace) Fetch(ctx context.Context, req FetchRequest) (map[string]packages.Fetched, error) {
	if req.Trust && req.Principal.IsAgent() {
		return nil, agentCannotTrust()
	}
	l, err := w.read(req.Entry, !req.Trust)
	if err != nil {
		return nil, err
	}
	defer func() { _ = l.root.Close() }()
	if err := w.expected(l, req.Expect); err != nil {
		return nil, err
	}
	from, err := w.packageOptions(l, req.Offline, req.Update)
	if err != nil {
		return nil, err
	}
	return packages.Fetch(ctx, &l.files.Project, from)
}

// packageOptions returns where the Packages of l come from.
func (w *Workspace) packageOptions(l *loaded, offline bool, update *Update) (packages.Options, error) {
	pins := l.cur.Pins()
	if update != nil {
		var names []string
		for _, p := range l.cur.Packages {
			pin, ok := pins[p.Source]
			if !ok {
				continue
			}
			names = append(names, p.Name)
			if update.Package == "" || update.Package == p.Name {
				pin.Update = true
				pins[p.Source] = pin
			}
		}
		if update.Package != "" && !slices.Contains(names, update.Package) {
			return packages.Options{}, invalid("%s has no Package %s from git to update; it has %s", lock.File, update.Package, listOr(names, "none"))
		}
	}
	return packages.Options{Cache: w.Cache, Offline: offline, Pins: pins, Env: w.GitEnv, Releases: w.Releases}, nil
}

// Trust shows the install table of the workspace, writes its lock and
// records that the user trusts it as it is now. Running it is the consent,
// so it asks nothing; an agent never may.
func (w *Workspace) Trust(ctx context.Context, req TrustRequest) (*TrustResult, error) {
	if req.Principal.IsAgent() {
		return nil, agentCannotTrust()
	}
	release, err := w.serialize(ctx, ids.New())
	if err != nil {
		return nil, err
	}
	defer release()
	l, err := w.load(ctx, loadOptions{entry: req.Entry, offline: req.Offline, fetched: req.Fetched})
	if err != nil {
		return nil, err
	}
	defer func() { _ = l.root.Close() }()
	if err := w.expected(l, req.Expect); err != nil {
		return nil, err
	}
	changes := lock.Diff(l.cur, l.lock)
	table, err := l.table(ctx, w.Store, changes, w.Tools)
	if err != nil {
		return nil, err
	}
	res := &TrustResult{Table: table, Warnings: l.warnings, LockChanges: l.lockChanges(changes)}
	// One that cannot be read is no record without agents, which would turn it off.
	rec, _, err := w.Config.Lookup(w.Dir)
	if err != nil {
		return nil, err
	}
	was := rec.Agents
	if res.Agents = was; req.Agents != nil {
		res.Agents = *req.Agents
	}
	l.agents = res.Agents
	if res.Agents && l.spec.ProfileOrDefault() == kinds.ProfileServe {
		res.Warnings = append(res.Warnings, "agents at the command line are trusted, which counts for nothing with the profile serve")
	}
	if err := w.Store.Tx(ctx, func(tx *store.Tx) error {
		if res.Agents != was {
			if _, err := tx.AppendAudit(ctx, store.AuditEntry{
				Principal: req.Principal.String(), Surface: string(req.Surface), Trust: &store.AuditTrust{Agents: &res.Agents},
			}); err != nil {
				return err
			}
		}
		return w.writeLock(l)
	}); err != nil {
		return nil, err
	}
	return res, nil
}

// TrustsAgents reports whether the user has an agent at the command line judged
// as themselves in the workspace, as trust.yaml says now. One that cannot be read
// trusts nobody.
func (w *Workspace) TrustsAgents() bool {
	rec, _, err := w.Config.Lookup(w.Dir)
	return err == nil && rec.Agents
}

func agentCannotTrust() *Error {
	return errorf(jsonrpc.CodeDenied, ReasonAgentCannotTrust, "an agent cannot trust a workspace or confirm its Packages; ask the owner to run up1x trust in their own terminal")
}

// needsConfirmation reports whether the lock changes bring a Package, or
// something of one, that the user has not confirmed: anything but a removal.
func needsConfirmation(changes []lock.Change) bool {
	return slices.ContainsFunc(changes, func(c lock.Change) bool { return c.Kind != lock.Removed })
}

// answered settles who trusts l, the user or a rule. asks reports whether it brings
// something that the user has not confirmed.
func (l *loaded) answered(asks bool) {
	switch {
	case l.recorded && !asks:
		l.rule = "" // The user trusts it as it is.
	case l.rule != "":
		// What the rule answers for is not what the user trusted.
		l.recorded = false
	}
}

// otherObjects reports whether the Packages of l from outside bring other built-in objects
// under the security profile of the workspace than under the one that the user
// was shown them for.
func (l *loaded) otherObjects() bool {
	now := l.spec.ProfileOrDefault()
	return l.shown != now && slices.ContainsFunc(l.pkgs, func(p *packages.Package) bool {
		return p.Source.Outside() && !slices.EqualFunc(p.Objects(l.shown), p.Objects(now), func(a, b manifest.Manifest) bool { return reflect.DeepEqual(a.Object, b.Object) })
	})
}

func (w *Workspace) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

// serialize takes the lease that serializes the applies of the workspace
// for holder, waiting while another holds it, and returns the function that
// gives it back. The lease lapses when its holder stops without giving it
// back, and is renewed while it is held.
func (w *Workspace) serialize(ctx context.Context, holder string) (func(), error) {
	bg := context.WithoutCancel(ctx)
	acquire := func(ctx context.Context) error {
		return w.Store.Tx(ctx, func(tx *store.Tx) error {
			_, err := tx.Acquire(ctx, workspaceLease, holder, leaseTTL)
			return err
		})
	}
	for {
		err := acquire(ctx)
		if err == nil {
			break
		}
		if _, ok := errors.AsType[*store.LockedError](err); !ok {
			return nil, fmt.Errorf("wait for the other apply of the workspace: %w", err)
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("wait for the other apply of the workspace: %w", ctx.Err())
		case <-time.After(leaseRetry):
		}
	}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(leaseRenewal)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				// A failed renewal leaves the lease to lapse; the apply goes on.
				_ = acquire(bg)
			}
		}
	}()
	return func() {
		close(stop)
		<-done
		_ = w.Store.Tx(bg, func(tx *store.Tx) error { return tx.Release(bg, workspaceLease, holder) })
	}, nil
}

// loaded is what loading a workspace read and computed.
type loaded struct {
	root     *os.Root
	entry    string
	files    *workspace.Files
	spec     kinds.ProjectSpec
	project  render.Project
	pkgs     []*packages.Package
	cfg      *userconfig.Config
	cat      *catalog.Catalog
	resolved []manifest.Manifest
	set      *policy.Set
	warnings []string
	// digest is that of what is loaded: every Package and the Policies.
	digest string
	// lock is the lock of what is loaded, and lockDigest the digest of its
	// bytes, empty when it has no Package.
	lock       *lock.Lock
	lockDigest string
	// cur is the lock file as it is, without what is part of up1x now, empty when
	// there is none, and curDigest the digest of its bytes, empty when there is
	// none.
	cur       *lock.Lock
	curDigest string
	// outside are the items under packages that come from outside the workspace.
	outside []string
	// known reports that trust.yaml has the workspace, which its owner has then
	// applied or trusted, and shown is the security profile that it has there.
	known bool
	shown kinds.Profile
	// recorded reports that the user trusts the workspace as it is now: with
	// curDigest, or with nothing from outside.
	recorded bool
	// rule is the name of the rule of the user that trusts the workspace, if one does.
	rule string
	// agents is TrustRecord.Agents of the record that the next lock is written
	// with.
	agents bool
	// profile is the security profile that the files say, also on a server.
	profile kinds.Profile
	// previous is what Workspace.previous found, once it did.
	previous *Installed
}

// loadOptions say how load takes the Packages.
type loadOptions struct {
	// entry is that of the WorkspaceRequest.
	entry string
	// trusted refuses a workspace that the user does not trust, before any
	// Package is fetched.
	trusted bool
	// offline fetches nothing.
	offline bool
	// update is that of the WorkspaceRequest.
	update *Update
	// fetched is what Fetch found, or nil to fetch.
	fetched map[string]packages.Fetched
}

// read reads the root files of the workspace, from the entry file entry or
// that of w when empty, and its lock file. With trusted, it refuses a
// workspace that the user does not trust.
func (w *Workspace) read(entry string, trusted bool) (_ *loaded, err error) {
	root, err := os.OpenRoot(w.Dir)
	if err != nil {
		return nil, fmt.Errorf("open the workspace: %w", err)
	}
	defer func() {
		if err != nil {
			_ = root.Close()
		}
	}()
	l := &loaded{root: root, entry: cmp.Or(entry, w.Entry, "up1x.yaml")}
	if l.files, err = workspace.Load(root, l.entry); err != nil {
		return nil, problems(err)
	}
	if err := w.checkItems(l); err != nil {
		return nil, err
	}
	if l.outside, err = OutsideItems(l.files); err != nil {
		return nil, err
	}
	if err := w.readLock(l); err != nil {
		return nil, err
	}
	if trusted {
		if err := w.checkTrust(l); err != nil {
			return nil, err
		}
	}
	return l, nil
}

// checkItems refuses the items under packages that name a Package that is part of
// up1x, before anything is fetched for one.
func (w *Workspace) checkItems(l *loaded) error {
	items, err := packageItems(l.files)
	if err != nil {
		return err
	}
	var errs yamlval.Errors
	for i, item := range items {
		src, err := packages.ParseSource(item)
		if err != nil || src.Kind != packages.Official {
			continue // Loading it says what is wrong.
		}
		name := strings.TrimPrefix(src.Folder, "plugins/")
		if w.bundles(name) {
			errs.Add(l.files.Project.Position(fmt.Sprintf("/spec/packages/%d", i)), fmt.Sprintf("%s is part of up1x, so it is not listed under packages; remove %q", name, item))
		}
	}
	if len(errs) > 0 {
		return problems(errs)
	}
	return nil
}

// load reads the root files of the workspace and the Packages they list,
// installs the Packages into a catalog, loads the Policies and computes the
// lock. Problems in the files are an *Error with ProblemDetails.
func (w *Workspace) load(ctx context.Context, opts loadOptions) (*loaded, error) {
	l, err := w.read(opts.entry, opts.trusted)
	if err != nil {
		return nil, err
	}
	if err := w.loadFiles(ctx, l, opts); err != nil {
		_ = l.root.Close()
		return nil, err
	}
	return l, nil
}

// loadFiles is load of the root files and the lock file that l has read.
func (w *Workspace) loadFiles(ctx context.Context, l *loaded, opts loadOptions) error {
	if err := value.UnmarshalValue(l.files.Project.Object.Spec, &l.spec); err != nil {
		return fmt.Errorf("read the Project: %w", err)
	}
	l.profile = l.spec.ProfileOrDefault()
	l.project = render.Project{Name: l.files.Project.Object.Metadata.Name, Timezone: l.spec.Timezone, Profile: string(l.profile)}
	top, err := packages.Root(ctx, w.Dir)
	if err != nil {
		return err
	}
	from, err := w.packageOptions(l, opts.offline, opts.update)
	if err != nil {
		return err
	}
	from.Fetched = opts.fetched
	l.pkgs, err = packages.Load(ctx, &l.files.Project, w.Dir, top, from)
	if errors.Is(err, packages.ErrStale) {
		return errorf(jsonrpc.CodeConflict, ReasonWorkspaceChanged, "%v; run the command again", err)
	}
	if err != nil {
		return problems(err)
	}
	l.pkgs = slices.Concat(w.Bundled, l.pkgs)
	for _, p := range l.pkgs {
		l.warnings = append(l.warnings, p.Warnings...)
	}
	if l.cfg, err = w.Config.Config(); err != nil {
		return problems(err)
	}
	if l.cfg.DevMode() {
		l.warnings = append(l.warnings, "official plugin development mode: dev.officialSources is set in the user configuration")
	}
	cat, warnings, err := catalog.Install(&l.files.Project, l.pkgs, l.cfg)
	for _, e := range warnings {
		l.warnings = append(l.warnings, e.Error())
	}
	if err != nil {
		return problems(err)
	}
	l.cat = cat
	if l.resolved, err = cat.Resolve(l.files); err != nil {
		return problems(err)
	}
	src := policy.Sources{Project: &l.files.Project, Manifests: l.files.Manifests, Packages: l.pkgs, Root: l.root}
	if l.set, err = policy.Load(cat, src, expr.Options{Now: w.Now}); err != nil {
		return problems(err)
	}

	l.lock = lock.Compute(cat, l.pkgs, l.set)
	data, err := lock.Encode(l.lock)
	if err != nil {
		return err
	}
	l.lockDigest = lock.Digest(data)
	if l.digest, err = contentDigest(l.pkgs, l.set); err != nil {
		return err
	}
	if w.Serve {
		// The digest is that of the files, which local kernels share.
		if err := l.onServer(); err != nil {
			return err
		}
	}
	return nil
}

// contentDigest returns the digest of what the files of a workspace install: the
// content of each of pkgs, but for those of up1x, which up1x tells, and the
// Policies set.
func contentDigest(pkgs []*packages.Package, set *policy.Set) (string, error) {
	list := make([]any, 0, len(pkgs))
	for _, p := range slices.SortedFunc(slices.Values(pkgs), func(a, b *packages.Package) int { return cmp.Compare(a.Name(), b.Name()) }) {
		if p.Source.Kind == packages.Bundled {
			continue
		}
		list = append(list, map[string]any{"name": p.Name(), "source": p.Source.Item, "digest": p.Digest})
	}
	return jcs.Digest(map[string]any{"packages": list, "policies": set.Digest()})
}

// onServer gives the Project of l the profile serve, whatever its files say.
func (l *loaded) onServer() error {
	p := &l.files.Project.Object
	if p.Spec = maps.Clone(p.Spec); p.Spec == nil {
		p.Spec = map[string]any{}
	}
	p.Spec["profile"] = string(kinds.ProfileServe)
	l.spec.Profile, l.project.Profile = kinds.ProfileServe, string(kinds.ProfileServe)
	return l.set.OnServer()
}

// readLock reads the lock file as it is into l.
func (w *Workspace) readLock(l *loaded) (err error) {
	l.cur, err = lock.Read(l.root)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		l.cur = &lock.Lock{SchemaVersion: lock.SchemaVersion}
	case err != nil:
		return problems(err)
	}
	l.cur.Packages = slices.DeleteFunc(l.cur.Packages, func(p lock.Package) bool {
		src, err := packages.ParseSource(p.Source)
		if err != nil || src.Kind != packages.Official || !w.bundles(p.Name) {
			return false
		}
		l.cur.Left = append(l.cur.Left, fmt.Sprintf("Package %s is part of up1x now, so %s no longer records it", p.Name, lock.File))
		return true
	})
	l.curDigest, err = lock.FileDigest(l.root)
	return err
}

// bundles reports whether the Package named name is part of up1x.
func (w *Workspace) bundles(name string) bool {
	return slices.ContainsFunc(w.Bundled, func(p *packages.Package) bool { return p.Name() == name })
}

// problems returns err as an apply refused for an invalid spec, with the
// problems it lists when it is a yamlval.Errors.
func problems(err error) error {
	list, ok := errors.AsType[yamlval.Errors](err)
	if !ok {
		return err
	}
	e := invalid("%v", err)
	d := ProblemDetails{}
	for _, p := range list {
		d.Problems = append(d.Problems, Problem{File: p.Pos.File, Line: p.Pos.Line, Column: p.Pos.Column, Message: p.Msg})
	}
	e.Details = d
	return e
}

// checkTrust refuses a workspace with Packages from outside that the user does not
// trust on this machine as it is now: with no trust record, or with a lock file that
// changed outside up1x since, and no rule under trust in the configuration. What is
// in the folder of the workspace itself needs no trust: the user applies it.
func (w *Workspace) checkTrust(l *loaded) error {
	rec, ok, err := w.Config.Lookup(w.Dir)
	if err != nil {
		return err
	}
	cfg, err := w.Config.Config()
	if err != nil {
		return problems(err)
	}
	if l.rule, err = TrustedBy(cfg, w.Dir, l.files); err != nil {
		return err
	}
	if ok {
		l.known, l.shown, l.agents = true, cmp.Or(kinds.Profile(rec.Profile), kinds.ProfileLocal), rec.Agents
		l.recorded = len(l.outside) == 0 || rec.Lock == l.curDigest
	}
	if l.recorded || l.rule != "" || len(l.outside) == 0 {
		return nil
	}
	why := "is not trusted on this machine"
	if ok {
		why = "has a " + lock.File + " that changed outside up1x since it was trusted"
	}
	return w.notTrusted(l, ok, why)
}

// notTrusted refuses l as why says. lockChanged is that of NotTrustedDetails.
func (w *Workspace) notTrusted(l *loaded, lockChanged bool, why string) error {
	// An item that is no source is told as loading it does: it may hold a password,
	// which that does not repeat.
	items, err := packageItems(l.files)
	if err != nil {
		return err
	}
	var errs yamlval.Errors
	for i, item := range items {
		if _, err := packages.ParseSource(item); err != nil {
			errs.Add(l.files.Project.Position(fmt.Sprintf("/spec/packages/%d", i)), err.Error())
		}
	}
	if len(errs) > 0 {
		return problems(errs)
	}
	digest, err := trustDigest(l)
	if err != nil {
		return err
	}
	e := errorf(jsonrpc.CodeDenied, ReasonWorkspaceNotTrusted,
		"the workspace %s %s; review it and run up1x trust, or let a rule under trust in config.yaml of your up1x folder say so", w.Dir, why)
	e.Details = NotTrustedDetails{Workspace: w.Dir, LockChanged: lockChanged, Packages: slices.Concat([]string{}, l.outside), Digest: digest}
	return e
}

// trustDigest returns the Digest of the NotTrustedDetails of l.
func trustDigest(l *loaded) (string, error) {
	sources, err := userconfig.SourcesDigest(l.outside)
	if err != nil {
		return "", err
	}
	return jcs.Digest([]string{sources, l.curDigest})
}

// TrustedBy returns the name of the rule of cfg that trusts the workspace in dir, whose
// root files are files, or "" when none does.
func TrustedBy(cfg *userconfig.Config, dir string, files *workspace.Files) (string, error) {
	items, err := packageItems(files)
	if err != nil {
		return "", err
	}
	return cfg.TrustedBy(dir, addresses(items)), nil
}

// packageItems returns the items under packages in files.
func packageItems(files *workspace.Files) ([]string, error) {
	var spec kinds.ProjectSpec
	if err := value.UnmarshalValue(files.Project.Object.Spec, &spec); err != nil {
		return nil, fmt.Errorf("read the Project: %w", err)
	}
	return spec.Packages, nil
}

// OutsideItems returns the items under packages in files that come from outside the
// workspace, which the user has to trust: all but local Packages. An item that is
// no source is among them, as loading it says what is wrong.
func OutsideItems(files *workspace.Files) ([]string, error) {
	items, err := packageItems(files)
	return slices.DeleteFunc(items, func(item string) bool {
		src, err := packages.ParseSource(item)
		return err == nil && !src.Outside()
	}), err
}

// expected refuses a trust of l unless expect, the digest of what the user was
// shown, is empty or that of l.
func (w *Workspace) expected(l *loaded, expect string) error {
	if expect == "" {
		return nil
	}
	if now, err := trustDigest(l); err != nil || now == expect {
		return err
	}
	rec, ok, err := w.Config.Lookup(w.Dir)
	if err != nil {
		return err
	}
	return w.notTrusted(l, ok && rec.Lock != l.curDigest, "changed since you were asked whether you trust it")
}

// addresses returns where the items under packages of a workspace come from,
// without their versions. A local Package is part of the workspace, and an item
// that is no source stays as it is, as loading it says what is wrong.
func addresses(items []string) []string {
	var out []string
	for _, item := range items {
		src, err := packages.ParseSource(item)
		switch {
		case err != nil:
			out = append(out, item)
		case src.Kind != packages.Local:
			out = append(out, src.Address())
		}
	}
	return out
}

// writeLock writes the lock of l when it differs from the lock file, and
// records that the user trusts the workspace with it. What only a rule trusts is
// not recorded, so that it ends with the rule, or once its Packages do not match.
func (w *Workspace) writeLock(l *loaded) error {
	if l.lockDigest != l.curDigest {
		if err := lock.Write(l.root, l.lock); err != nil {
			return err
		}
	}
	if l.rule != "" && !l.recorded {
		return nil
	}
	sources, err := userconfig.SourcesDigest(l.outside)
	if err != nil {
		return err
	}
	return w.Config.Record(userconfig.TrustRecord{Path: w.Dir, Lock: l.lockDigest, Sources: sources, Profile: string(l.spec.ProfileOrDefault()), Agents: l.agents}, w.now())
}

// applyTx installs the Packages of l and applies the objects of the
// workspace in tx.
func (w *Workspace) applyTx(ctx context.Context, tx *store.Tx, l *loaded, req WorkspaceRequest, res *WorkspaceResult) error {
	before, err := listAll(ctx, tx)
	if err != nil {
		return err
	}
	a := &Applier{Store: w.Store, Catalog: l.cat, Project: l.project, Policies: l.set, Now: w.Now, Serve: w.Serve, Owner: w.Owner}
	// The Roles of before the apply judge it, not those it brings.
	rs, err := a.rightsOf(ctx, tx, Request{Principal: req.Principal, Surface: req.Surface, DryRun: req.DryRun})
	if err != nil {
		return err
	}
	layer, err := w.chooseLayer(ctx, tx, l, req.Layer, res)
	if err != nil {
		return err
	}
	var overlays []manifest.Manifest
	if layer != "" {
		if overlays, err = workspace.LoadLayer(l.root, layer); err != nil {
			return problems(err)
		}
	}
	by := &store.Author{Principal: req.Principal.String(), FieldManager: render.FieldManagerRootFiles}
	if err := w.install(ctx, tx, l, before, by, req, res); err != nil {
		return err
	}
	other, err := w.recordInstalled(ctx, tx, l, before, req)
	if err != nil {
		return err
	}
	// What is installed changed, so every object renders against it, also
	// one that nobody sends, and every one that it no longer fits is told. The
	// digest does not tell a server from a local kernel, whose profile templates
	// read; the Project of the latest apply does.
	var bad *invalidObjects
	if other || before[l.files.Project.Object.Key()].Object.Spec["profile"] != l.files.Project.Object.Spec["profile"] {
		bad = &invalidObjects{}
	}

	d := l.declarations(overlays)
	forget, prune, release := classify(before, d.keys)
	res.Prune = prune
	// What the apply deletes goes as it is, with the Overlays of before it.
	pruned, was, err := w.pruning(ctx, tx, a, req, prune)
	if err != nil {
		return err
	}
	overlaysForgotten, err := forgetAll(ctx, tx, forget, res)
	if err != nil {
		return err
	}

	var touched []render.ObjectRef
	converges := map[render.ObjectRef]*RunRef{}
	for _, p := range l.pkgs {
		objs := d.builtIns[p.Name()]
		if len(objs) == 0 {
			continue
		}
		r, err := a.apply(ctx, tx, Request{
			Objects: objs, FieldManager: FieldManagerPackagePrefix + p.Name(), Principal: req.Owner,
			Surface: req.Surface, SaveOnly: req.SaveOnly, DryRun: req.DryRun, NoSudoCache: req.NoSudoCache, applyID: res.ApplyID, alone: bad != nil, pruned: pruned, invalid: bad, rights: rs,
		})
		if err != nil {
			return err
		}
		touched = appendTargets(touched, converges, r.Changes)
		res.Runs = append(res.Runs, r.Runs...)
	}
	// The root files apply last, so that the objects from Packages render
	// again once without the Overlays forgotten.
	r, err := a.apply(ctx, tx, Request{
		Objects: d.root, FieldManager: render.FieldManagerRootFiles, Principal: req.Principal, Force: req.Force,
		release: release, renderAll: overlaysForgotten || bad != nil, pruned: pruned,
		Surface: req.Surface, SaveOnly: req.SaveOnly, DryRun: req.DryRun, NoSudoCache: req.NoSudoCache, applyID: res.ApplyID, invalid: bad, rights: rs,
	})
	if err != nil {
		return err
	}
	if err := bad.err(); err != nil {
		return err
	}
	touched = appendTargets(touched, converges, r.Changes)
	res.Runs = append(res.Runs, r.Runs...)
	if err := w.prune(ctx, tx, a, req, res, was); err != nil {
		return err
	}

	if err := recordLayer(ctx, tx, l.files.Project.Object.Key(), layer); err != nil {
		return err
	}
	changes, err := changesSince(ctx, tx, before, touched)
	if err != nil {
		return err
	}
	for i := range changes {
		changes[i].Converge = converges[changes[i].Target]
	}
	return finish(ctx, tx, a, l, before, changes, res)
}

// finish adds changes, those of an apply of a that found the records before, to res, with
// what to tell of them.
func finish(ctx context.Context, tx *store.Tx, a *Applier, l *loaded, before map[object.Key]store.Record, changes []Change, res *WorkspaceResult) error {
	if err := warnMissing(ctx, tx, changes); err != nil {
		return err
	}
	res.Changes = append(res.Changes, changes...)
	var err error
	if res.NoneActive, err = noneActive(ctx, tx, a, before); err != nil {
		return err
	}
	return labelChanges(ctx, tx, l, before, res.Changes)
}

// noneActive returns WorkspaceResult.NoneActive of an apply of a that found the records
// before and wrote what tx sees.
func noneActive(ctx context.Context, tx *store.Tx, a *Applier, before map[object.Key]store.Record) ([]string, error) {
	was := map[string]bool{}
	for key, rec := range before {
		if !deleting(rec) && a.activeSource(key, rec.Effective) {
			was[key.Kind] = true
		}
	}
	if len(was) == 0 {
		return nil, nil
	}
	after, err := listAll(ctx, tx)
	if err != nil {
		return nil, err
	}
	r, err := NewRenderer(ctx, tx, a.Catalog, a.Project)
	if err != nil {
		return nil, err
	}
	r = r.AsApplied()
	for key, rec := range after {
		if !was[key.Kind] || deleting(rec) || !a.activeSource(key, rec.Effective) {
			continue
		}
		if !render.IsChild(rec) || a.staysActive(ctx, r, after, rec) {
			delete(was, key.Kind)
		}
	}
	return slices.Sorted(maps.Keys(was)), ctx.Err()
}

// activeSource reports whether the plugin of the object at key, whose effective spec is
// spec, serves it as an event source, and it is not suspended.
func (a *Applier) activeSource(key object.Key, spec map[string]any) bool {
	k, err := a.Catalog.ForObject(key.APIVersion, key.Kind)
	return err == nil && run.SourcePlugin(k) != "" && spec[fieldSuspend] != true
}

// staysActive reports whether rec, an active child of a Composition, is still one once the
// Run on the Composition did what recs, the records that the apply leaves, declare: it
// changes only then.
func (a *Applier) staysActive(ctx context.Context, r *Renderer, recs map[object.Key]store.Record, rec store.Record) bool {
	root := rec
	for render.IsChild(root) {
		key, uid := render.ParentKey(root)
		parent, ok := recs[key]
		if !ok || parent.Object.Metadata.UID != uid || deleting(parent) {
			return false
		}
		root = parent
	}
	res, err := r.Render(ctx, root)
	if err != nil {
		return true // It stays as it is, and so do its children.
	}
	active := false
	eachChild(res, func(o object.Object, spec map[string]any) {
		active = active || o.Key() == rec.Object.Key() && a.activeSource(o.Key(), spec)
	})
	return active
}

// eachChild calls fn with each child that res renders, and its effective spec, those of
// Compositions within it too.
func eachChild(res *render.Result, fn func(o object.Object, spec map[string]any)) {
	for _, ch := range res.Children {
		if ch.Result != nil {
			fn(ch.Object, ch.Result.Spec)
			eachChild(ch.Result, fn)
		}
	}
}

// install is the function install that first forgets, in tx, the built-in
// objects that keep a Package or a kind from being removed when none of them
// needs a Run for that. It takes them out of before, and adds their changes to
// res.
func (w *Workspace) install(ctx context.Context, tx *store.Tx, l *loaded, before map[object.Key]store.Record, by *store.Author, req WorkspaceRequest, res *WorkspaceResult) error {
	for {
		// It writes nothing before it refuses to remove one in use.
		err := install(ctx, tx, l, before, by, w.now())
		ae, ok := errors.AsType[*Error](err)
		if !ok || ae.Reason != ReasonPackageInUse {
			return err
		}
		changes, err := w.removeBuiltIns(ctx, tx, l, req, res.ApplyID, ae)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(changes, func(ch Change) bool { return ch.Prune != nil }) {
			// The Runs outlive this apply, which fails: deleteBuiltIns makes them.
			return ae
		}
		res.Changes = append(res.Changes, changes...)
		left, err := listAll(ctx, tx)
		if err != nil {
			return err
		}
		maps.DeleteFunc(before, func(key object.Key, _ store.Record) bool {
			_, ok := left[key]
			return !ok
		})
	}
}

// recordInstalled records the digest and the entry file of l as what the store
// has installed, and reports whether that is something else than before. The audit log
// gets the rule that let req install something else, if one did.
func (w *Workspace) recordInstalled(ctx context.Context, tx *store.Tx, l *loaded, before map[object.Key]store.Record, req WorkspaceRequest) (bool, error) {
	recorded, _, err := tx.InstalledContent(ctx)
	if err != nil {
		return false, err
	}
	was, err := tx.InstalledUp1x(ctx)
	if err != nil {
		return false, err
	}
	up1x, err := w.up1x()
	if err != nil {
		return false, err
	}
	if was != up1x {
		added := w.addedPermissions(before)
		if len(added) > 0 && req.Principal.IsAgent() && l.spec.ProfileOrDefault() == kinds.ProfileServe {
			return false, errorf(jsonrpc.CodeDenied, ReasonAgentCannotTrust, "this up1x gives %s, which an agent cannot agree to; ask the owner to run up1x apply in their own terminal", tellPermissions(added))
		}
		if err := recordUp1x(ctx, tx, up1x, added, req.Principal, req.Surface); err != nil {
			return false, err
		}
	}
	if err := tx.SetInstalledContent(ctx, l.digest); err != nil {
		return false, err
	}
	if l.rule != "" && recorded != l.digest {
		if _, err := tx.AppendAudit(ctx, store.AuditEntry{
			Principal: req.Principal.String(), Surface: string(req.Surface), Trust: &store.AuditTrust{Rule: l.rule},
		}); err != nil {
			return false, err
		}
	}
	return recorded != l.digest || was != up1x, tx.SetInstalledEntry(ctx, l.entry)
}

// declarations are the objects that the root files and the Packages of a
// workspace declare.
type declarations struct {
	// root are the objects of the root files and of the active layer.
	root []object.Object
	// builtIns are the built-in objects of each Package for the security
	// profile of the Project, by Package.
	builtIns map[string][]object.Object
	// keys are the keys of all of them.
	keys map[object.Key]bool
}

// declarations returns what l declares, with the Overlays of the active
// layer.
func (l *loaded) declarations(overlays []manifest.Manifest) declarations {
	d := declarations{root: []object.Object{l.files.Project.Object}, builtIns: map[string][]object.Object{}, keys: map[object.Key]bool{}}
	for _, m := range l.files.Manifests {
		if m.Object.APIVersion == kinds.APIVersion {
			d.root = append(d.root, m.Object)
		}
	}
	for _, m := range slices.Concat(l.resolved, overlays) {
		d.root = append(d.root, m.Object)
	}
	for _, obj := range d.root {
		d.keys[obj.Key()] = true
	}
	profile := l.spec.ProfileOrDefault()
	for _, p := range l.pkgs {
		for _, m := range p.Objects(profile) {
			d.builtIns[p.Name()] = append(d.builtIns[p.Name()], m.Object)
			d.keys[m.Object.Key()] = true
		}
	}
	return d
}

// forgetAll removes the records from the store, adds a change for each to
// res, and reports whether an Overlay was among them.
func forgetAll(ctx context.Context, tx *store.Tx, recs []store.Record, res *WorkspaceResult) (bool, error) {
	overlays := false
	for _, rec := range recs {
		if err := tx.Delete(ctx, rec.Object.Key(), rec.Object.Metadata.ResourceVersion); err != nil {
			return false, fmt.Errorf("forget %s: %w", describe(rec.Object), err)
		}
		res.Changes = append(res.Changes, Change{Target: refOf(rec.Object), Op: OpDelete})
		overlays = overlays || rec.Object.Kind == kinds.Overlay
	}
	return overlays, nil
}

// appendTargets appends to refs the target of each change that refs does
// not hold yet, and puts the Run of its converge in converges.
func appendTargets(refs []render.ObjectRef, converges map[render.ObjectRef]*RunRef, changes []Change) []render.ObjectRef {
	for _, ch := range changes {
		if ch.Converge != nil {
			converges[ch.Target] = ch.Converge
		}
		if !slices.Contains(refs, ch.Target) {
			refs = append(refs, ch.Target)
		}
	}
	return refs
}

// changesSince returns the change of each object of refs, in their order,
// from what the store held before, as before says, to what it holds now. One
// that the prune forgot has its change already.
func changesSince(ctx context.Context, tx *store.Tx, before map[object.Key]store.Record, refs []render.ObjectRef) ([]Change, error) {
	out := make([]Change, 0, len(refs))
	for _, ref := range refs {
		key := object.Key{APIVersion: ref.APIVersion, Kind: ref.Kind, Namespace: object.DefaultNamespace, Name: ref.Name}
		now, err := tx.Get(ctx, key)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var cur *store.Record
		if rec, ok := before[key]; ok {
			cur = &rec
		}
		ch, _, err := changeOf(cur, now)
		if err != nil {
			return nil, err
		}
		out = append(out, ch)
	}
	return out, nil
}

// chooseLayer returns the layer the apply makes active: the one req
// names, or the one the store records for the Project. A store with no
// record of a layer, for a workspace with layer files, needs one named.
func (w *Workspace) chooseLayer(ctx context.Context, tx *store.Tx, l *loaded, req *Layer, res *WorkspaceResult) (string, error) {
	stored, recorded := "", false
	rec, err := tx.Get(ctx, l.files.Project.Object.Key())
	switch {
	case errors.Is(err, store.ErrNotFound):
	case err != nil:
		return "", err
	default:
		if m, ok := rec.Object.Status[statusLayer].(map[string]any); ok {
			stored, _ = m["name"].(string)
			recorded = true
		}
	}
	layers := l.files.Layers
	chosen := stored
	switch {
	case req == nil && !recorded && len(layers) > 0:
		e := errorf(jsonrpc.CodeInvalidInput, ReasonLayerRequired, "the store has no record of the active layer, and the workspace has layers (%s); name one with --layer, or apply with --no-layer", strings.Join(layers, ", "))
		e.Details = LayerDetails{Layers: layers}
		return "", e
	case req == nil:
	case req.None:
		chosen = ""
	default:
		chosen = req.Name
	}
	if chosen != "" && !slices.Contains(layers, chosen) {
		e := errorf(jsonrpc.CodeInvalidInput, ReasonLayerNotFound, "the workspace has no file for the layer %s; its layers are %s", chosen, listOr(layers, "none"))
		e.Details = LayerDetails{Layers: layers}
		return "", e
	}
	res.Layer = LayerChange{From: stored, To: chosen}
	return chosen, nil
}

func listOr(names []string, none string) string {
	if len(names) == 0 {
		return none
	}
	return strings.Join(names, ", ")
}

// recordLayer records layer, empty for none, as the active layer in the
// status of the Project with key.
func recordLayer(ctx context.Context, tx *store.Tx, key object.Key, layer string) error {
	rec, err := tx.Get(ctx, key)
	if err != nil {
		return fmt.Errorf("record the layer: %w", err)
	}
	status := map[string]any{}
	if rec.Object.Status != nil {
		status = value.Clone(rec.Object.Status).(map[string]any)
	}
	l := map[string]any{}
	if layer != "" {
		l["name"] = layer
	}
	status[statusLayer] = l
	rec.Object.Status = status
	if _, err := tx.Update(ctx, rec, nil); err != nil {
		return fmt.Errorf("record the layer: %w", err)
	}
	return nil
}

// listAll returns every object in the store as tx sees it, by key.
func listAll(ctx context.Context, tx *store.Tx) (map[object.Key]store.Record, error) {
	out := map[object.Key]store.Record{}
	opts := store.ListOptions{}
	for {
		page, err := tx.List(ctx, opts)
		if err != nil {
			return nil, err
		}
		for _, rec := range page.Items {
			out[rec.Object.Key()] = rec
		}
		if page.Continue == "" {
			return out, nil
		}
		opts.Continue = page.Continue
	}
}

// kernelWritten reports whether only the kernel writes objects of kind.
func kernelWritten(apiVersion, kind string) bool {
	if apiVersion != kinds.APIVersion {
		return false
	}
	switch kind {
	case kinds.Package, kinds.Definition, kinds.Plugin, kinds.Run, kinds.Input:
		return true
	}
	return false
}

// classify sorts the stored objects that nothing declares any more: those
// the root files or a Package declared, which are forgotten at once when
// they are of a kernel kind that acts on nothing outside the store, and
// otherwise pruned through a Run; and those written through the API, from
// which the root files take back the parts they still own.
func classify(before map[object.Key]store.Record, declared map[object.Key]bool) (forget []store.Record, prune []Prune, release []object.Object) {
	for _, k := range slices.SortedFunc(maps.Keys(before), compareKeys) {
		rec := before[k]
		if declared[k] || kernelWritten(rec.Object.APIVersion, rec.Object.Kind) {
			continue
		}
		owner := rec.Owners.Object
		var reason string
		switch {
		case owner == render.FieldManagerRootFiles:
			reason = PruneNotDeclared
		case strings.HasPrefix(owner, FieldManagerPackagePrefix):
			reason = PruneNotBuiltIn
		default:
			if ownsAny(rec.Owners, render.FieldManagerRootFiles) {
				release = append(release, object.Object{
					APIVersion: rec.Object.APIVersion, Kind: rec.Object.Kind,
					Metadata: object.Meta{Name: rec.Object.Metadata.Name, Namespace: rec.Object.Metadata.Namespace},
				})
			}
			continue
		}
		if rec.Object.APIVersion == kinds.APIVersion {
			switch rec.Object.Kind {
			case kinds.Project, kinds.Policy, kinds.Role, kinds.RoleBinding, kinds.Overlay:
				forget = append(forget, rec)
				continue
			}
		}
		prune = append(prune, Prune{Target: refOf(rec.Object), Reason: reason, Parts: partsOf(rec.Owners, owner)})
	}
	return forget, prune, release
}

// ownsAny reports whether the field manager m owns a part of an object.
func ownsAny(o store.Owners, m string) bool {
	for _, parts := range []map[string]string{o.Spec, o.Labels, o.Annotations} {
		for _, owner := range parts {
			if owner == m {
				return true
			}
		}
	}
	return o.Ownership == m
}

// partsOf returns the parts that field managers other than m own, sorted.
func partsOf(o store.Owners, m string) []Part {
	var out []Part
	add := func(prefix string, parts map[string]string) {
		for _, k := range slices.Sorted(maps.Keys(parts)) {
			if parts[k] != m {
				out = append(out, Part{Field: prefix + escape(k), Owner: parts[k]})
			}
		}
	}
	add("/metadata/annotations/", o.Annotations)
	add("/metadata/labels/", o.Labels)
	if o.Ownership != "" && o.Ownership != m {
		out = append(out, Part{Field: "/metadata/ownership", Owner: o.Ownership})
	}
	add("/spec/", o.Spec)
	return out
}

// labelChanges adds to each change of an object from a Package that
// existed before the apply the labels it lost and the Policies that no
// longer select it.
func labelChanges(ctx context.Context, tx *store.Tx, l *loaded, before map[object.Key]store.Record, changes []Change) error {
	for i := range changes {
		ch := &changes[i]
		if ch.Op != OpUpdate {
			continue
		}
		key := object.Key{APIVersion: ch.Target.APIVersion, Kind: ch.Target.Kind, Namespace: object.DefaultNamespace, Name: ch.Target.Name}
		old, ok := before[key]
		if !ok {
			continue
		}
		k, err := l.cat.ForObject(key.APIVersion, key.Kind)
		if err != nil || k.Origin != kinds.OriginPackage {
			continue
		}
		cur, err := tx.Get(ctx, key)
		if err != nil {
			return err
		}
		was, err := labelsOf(old)
		if err != nil {
			return err
		}
		is, err := labelsOf(cur)
		if err != nil {
			return err
		}
		for _, label := range slices.Sorted(maps.Keys(was)) {
			if _, kept := is[label]; !kept {
				ch.DroppedLabels = append(ch.DroppedLabels, label)
			}
		}
		now := l.set.Selects(k, key.Name, is)
		for _, p := range l.set.Selects(k, key.Name, was) {
			if !slices.Contains(now, p) {
				ch.UnmatchedPolicies = append(ch.UnmatchedPolicies, p)
			}
		}
		slices.Sort(ch.UnmatchedPolicies)
	}
	return nil
}

// labelsOf returns the labels of rec with the Overlays applied, or as
// declared when it has not been rendered.
func labelsOf(rec store.Record) (map[string]string, error) {
	r, ok, err := render.ReadRendered(rec)
	if err != nil {
		return nil, err
	}
	if !ok {
		return rec.Object.Metadata.Labels, nil
	}
	out := make(map[string]string, len(r.Labels))
	for k, e := range r.Labels {
		out[k] = e.Value
	}
	return out, nil
}

// pruning returns the keys of the objects of prune that the apply deletes, or the next one
// for SaveOnly and NoPrune, and the Overlays that tx has. When these do not load, they are
// nil, and the keys are those of all of prune.
func (w *Workspace) pruning(ctx context.Context, tx *store.Tx, a *Applier, req WorkspaceRequest, prune []Prune) (map[object.Key]bool, *overlay.Set, error) {
	if len(prune) == 0 {
		return nil, nil, nil
	}
	keys := map[object.Key]bool{}
	r, err := NewRenderer(ctx, tx, a.Catalog, a.Project)
	if _, invalid := errors.AsType[*Error](err); invalid {
		for _, p := range prune {
			keys[p.Target.Key()] = true
		}
		return keys, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	recs, err := a.proposed(ctx, tx, req, &WorkspaceResult{Prune: prune})
	if err != nil {
		return nil, nil, err
	}
	for _, rec := range recs {
		keys[rec.Object.Key()] = true
	}
	return keys, r.overlays, nil
}

// prune deletes, through Runs caused by the apply, the objects of
// res.Prune, except those held: a prune that a person rejected waits for
// RetryPrune, and one that a Policy denied stays while the Policy, judged
// again without a Run, still denies it. was are the Overlays of before the apply.
func (w *Workspace) prune(ctx context.Context, tx *store.Tx, a *Applier, req WorkspaceRequest, res *WorkspaceResult, was *overlay.Set) error {
	if len(res.Prune) == 0 {
		return nil
	}
	if req.SaveOnly || req.NoPrune {
		res.PrunePostponed = len(res.Prune)
		return nil
	}
	recs, err := a.proposed(ctx, tx, req, res)
	if err != nil || len(recs) == 0 {
		return err
	}
	c := cause{
		principal: req.Principal, surface: req.Surface, dryRun: req.DryRun, noSudoCache: req.NoSudoCache, overlays: was,
		causedBy: &kinds.CausedBy{Apply: &kinds.ApplyCause{ID: res.ApplyID, Principal: req.Principal.String()}},
	}
	out, err := a.delete(ctx, tx, recs, c, w.now())
	if err != nil {
		return err
	}
	res.Changes = append(res.Changes, out.Changes...)
	res.Runs = append(res.Runs, out.Runs...)
	return nil
}

// proposed returns the records of res.Prune whose prune is proposed, and adds to res those
// that are held.
func (a *Applier) proposed(ctx context.Context, tx *store.Tx, req WorkspaceRequest, res *WorkspaceResult) ([]store.Record, error) {
	r, err := NewRenderer(ctx, tx, a.Catalog, a.Project)
	if err != nil {
		return nil, err
	}
	r = r.ForDelete()
	var recs []store.Record
	for _, p := range res.Prune {
		rec, err := tx.Get(ctx, p.Target.Key())
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		held, err := a.held(ctx, tx, r, rec, req)
		if err != nil {
			return nil, err
		}
		if held != nil {
			res.Held = append(res.Held, *held)
			continue
		}
		recs = append(recs, rec)
	}
	return holdReferred(ctx, tx, recs, res)
}

// holdReferred returns recs, whose prune is proposed, without those that an object
// held in res refers to or calls, itself or through others. It adds these to those
// held, for the same reason: they stay as long as that one does.
func holdReferred(ctx context.Context, tx *store.Tx, recs []store.Record, res *WorkspaceResult) ([]store.Record, error) {
	for i := 0; i < len(res.Held); i++ {
		by := res.Held[i]
		rec, err := tx.Get(ctx, by.Target.Key())
		if err != nil {
			return nil, err
		}
		on := slices.Concat(rec.DependsOn, rec.Calls)
		recs = slices.DeleteFunc(recs, func(r store.Record) bool {
			if !slices.Contains(on, r.Object.Key()) {
				return false
			}
			res.Held = append(res.Held, HeldPrune{Target: refOf(r.Object), Condition: by.Condition, Policy: by.Policy})
			return true
		})
	}
	return recs, nil
}

// held returns why the prune of rec is not proposed, or nil.
func (a *Applier) held(ctx context.Context, tx *store.Tx, r *Renderer, rec store.Record, req WorkspaceRequest) (*HeldPrune, error) {
	ref := refOf(rec.Object)
	if hasCondition(rec.Object.Status, ConditionPruneRejected) {
		if !req.RetryPrune {
			return &HeldPrune{Target: ref, Condition: ConditionPruneRejected}, nil
		}
		return nil, nil
	}
	if !hasCondition(rec.Object.Status, ConditionPruneDenied) {
		return nil, nil
	}
	_, lc := lifecycleOf(a.Catalog, rec)
	res, err := r.Render(ctx, rec)
	if err != nil || lc == nil || lc.Delete == "" {
		return nil, nil //nolint:nilerr // A prune that cannot be judged again is proposed, and its Run tells.
	}
	env := r.Env(run.Env{Policies: a.Policies, Owner: req.Owner.Name, Catalog: a.Catalog})
	// Not as a dry run, which is judged as a read: the Run would be none.
	d, err := run.Evaluate(ctx, tx, env, rec, res, lc.Delete, policy.Request{Principal: req.Principal, Surface: req.Surface, Owner: req.Owner.Name, CreatedBy: principal.Kernel})
	if _, ok := errors.AsType[*run.Error](err); ok {
		return nil, nil
	}
	if _, ok := errors.AsType[*policy.Error](err); err != nil && !ok {
		return nil, err
	}
	if d.Denied {
		return &HeldPrune{Target: ref, Condition: ConditionPruneDenied, Policy: d.DeniedBy}, nil
	}
	return nil, nil
}

// hasCondition reports whether status has a condition of type typ.
func hasCondition(status map[string]any, typ string) bool {
	conds, _ := status["conditions"].([]any)
	for _, c := range conds {
		if m, _ := c.(map[string]any); m["type"] == typ {
			return true
		}
	}
	return false
}

// dropConditionType removes the conditions of type typ from status.
func dropConditionType(status map[string]any, typ string) map[string]any {
	conds, _ := status["conditions"].([]any)
	kept := slices.DeleteFunc(slices.Clone(conds), func(c any) bool {
		m, _ := c.(map[string]any)
		return m["type"] == typ
	})
	status = maps.Clone(status)
	if len(kept) == 0 {
		delete(status, "conditions")
	} else {
		status["conditions"] = kept
	}
	return status
}

// validate applies l as a dry run that finds the objects whose plugins
// validate them, asks the plugins, and returns the check of the apply
// that stores l, or nil without Validate. A Package in use is left to the
// apply that stores l, which handles it.
func (w *Workspace) validate(ctx context.Context, l *loaded, req WorkspaceRequest, res *WorkspaceResult) (context.Context, func(*store.Tx) error, error) {
	if w.Validate == nil {
		return ctx, nil, nil
	}
	c := checker{cat: l.cat, validate: w.Validate, fresh: func(p *packages.Package) bool {
		// Before its owner applies the workspace, nothing of its folder runs.
		return w.fresh(p) || req.DryRun && !l.known && l.rule == "" && p.Source.Kind == packages.Local
	}}
	dry := req
	dry.DryRun = true
	named, validated, err := c.first(ctx, w.Store, func(tx *store.Tx) error {
		tried := &WorkspaceResult{ApplyID: res.ApplyID}
		defer func() { res.Layer = tried.Layer }()
		return w.applyTx(ctx, tx, l, dry, tried)
	})
	if ae, ok := errors.AsType[*Error](err); ok && ae.Reason == ReasonPackageInUse {
		named, err = ctx, nil
	}
	if err != nil {
		return nil, nil, err
	}
	return named, func(tx *store.Tx) error { return c.check(ctx, w.Store, tx, validated) }, nil
}

// fresh reports whether an apply installs p or changes it: the kernel has
// not installed it as it is.
func (w *Workspace) fresh(p *packages.Package) bool {
	return w.Current == nil || !slices.ContainsFunc(w.Current.Packages, func(q *packages.Package) bool {
		return q.Name() == p.Name() && q.Digest == p.Digest
	})
}

// store applies l in one transaction, or for a dry run computes what it
// would do; check, when set, may refuse it before it commits. A Package that
// cannot be removed for built-in objects that Runs delete gets those Runs first.
func (w *Workspace) store(ctx context.Context, l *loaded, req WorkspaceRequest, res *WorkspaceResult, check func(*store.Tx) error) error {
	err := w.Store.Tx(ctx, func(tx *store.Tx) error {
		if err := w.applyTx(ctx, tx, l, req, res); err != nil {
			return err
		}
		if check != nil {
			if err := check(tx); err != nil {
				return err
			}
		}
		if req.DryRun {
			return errDryRun
		}
		res.Installed = l.installed()
		if w.Stored != nil {
			tx.OnCommit(func() { w.Stored(res.Installed) })
		}
		return nil
	})
	if ae, ok := errors.AsType[*Error](err); ok && ae.Reason == ReasonPackageInUse {
		err = w.deleteBuiltIns(ctx, l, req, res, ae)
	}
	if errors.Is(err, errDryRun) {
		return nil
	}
	return err
}

// deleteBuiltIns deletes, through Runs of the kinds of what previous returns,
// the objects that keep the Package of ae from being removed, when each is a
// built-in object that only that Package declares. It returns ae, naming
// the Runs: the Package goes on the apply after them, which need what they were
// made with installed. A dry run instead puts the deletes in into, with a
// warning that the rest waits for them.
func (w *Workspace) deleteBuiltIns(ctx context.Context, l *loaded, req WorkspaceRequest, into *WorkspaceResult, ae *Error) error {
	d, _ := ae.Details.(InUseDetails)
	var forgotten []string
	err := w.Store.Tx(ctx, func(tx *store.Tx) error {
		changes, err := w.removeBuiltIns(ctx, tx, l, req, into.ApplyID, ae)
		if err != nil {
			return err
		}
		for _, ch := range changes {
			if ch.Prune != nil {
				d.Runs = append(d.Runs, ch.Prune.Name)
			} else if !slices.Contains(ch.Warnings, warnLater) {
				forgotten = append(forgotten, fmt.Sprintf("%s/%s (%s)", ch.Target.Kind, ch.Target.Name, strings.Join(ch.Warnings, ", ")))
			}
		}
		if req.DryRun {
			into.Changes = changes
			into.Warnings = append(into.Warnings, fmt.Sprintf("Package %s drops a kind that its built-in objects still use: they are deleted first, and nothing else changes until the command runs again after that", d.Package))
			return errDryRun
		}
		return nil
	})
	if err != nil {
		return err
	}
	if len(d.Runs) > 0 && w.Current == nil {
		d.Installed = l.previous
	}
	ae.Details = d
	if len(forgotten) > 0 {
		ae.Message += "; already gone: " + strings.Join(forgotten, ", ")
	}
	return ae
}

// removeBuiltIns deletes, within tx, the objects that keep the Package of ae
// from being removed, as the kinds of what previous returns say, when each is a
// built-in object that only that Package declares, and returns ae otherwise.
func (w *Workspace) removeBuiltIns(ctx context.Context, tx *store.Tx, l *loaded, req WorkspaceRequest, applyID string, ae *Error) ([]Change, error) {
	d, ok := ae.Details.(InUseDetails)
	if !ok || req.SaveOnly || req.NoPrune {
		return nil, ae
	}
	recs := make([]store.Record, 0, len(d.Objects))
	for _, ref := range d.Objects {
		rec, err := tx.Get(ctx, ref.Key())
		if err != nil {
			return nil, err
		}
		if !builtInOf(rec, d.Package) {
			return nil, ae
		}
		recs = append(recs, rec)
	}
	in, err := w.previous(ctx, tx, l)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		e := *ae
		e.Message += fmt.Sprintf("; what the latest apply installed cannot be loaded to delete them (%v): put Package %s back in the files as it was, run up1x apply, and take it out again", err, d.Package)
		return nil, &e
	}
	a := &Applier{Store: w.Store, Catalog: in.Catalog, Project: in.Project, Policies: in.Policies, Now: w.Now}
	res, err := a.delete(ctx, tx, recs, cause{
		principal: req.Owner, surface: req.Surface, dryRun: req.DryRun, noSudoCache: req.NoSudoCache,
		causedBy: &kinds.CausedBy{Apply: &kinds.ApplyCause{ID: applyID, Principal: req.Principal.String()}},
	}, w.now())
	if err != nil {
		return nil, err
	}
	return res.Changes, nil
}

// builtInOf reports whether rec is a built-in object that only the Package
// pkg declares.
func builtInOf(rec store.Record, pkg string) bool {
	owner := FieldManagerPackagePrefix + pkg
	return rec.Owners.Object == owner && !ownsAnyOther(rec.Owners, owner)
}

// ownsAnyOther reports whether a field manager other than m owns a part of
// an object.
func ownsAnyOther(o store.Owners, m string) bool {
	for _, parts := range []map[string]string{o.Spec, o.Labels, o.Annotations} {
		for _, owner := range parts {
			if owner != m {
				return true
			}
		}
	}
	return false
}
