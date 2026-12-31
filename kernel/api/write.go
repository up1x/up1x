package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/packages"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
)

// ReasonFieldManager refuses an api/apply that names a field manager the
// kernel keeps for itself.
const ReasonFieldManager = "FieldManagerReserved"

// ApplyParams are the params of api/apply.
type ApplyParams struct {
	Objects []object.Object `json:"objects"`
	// FieldManager is the field manager that writes; empty is the surface
	// of the caller. The field managers of the kernel are refused.
	FieldManager string `json:"fieldManager,omitzero"`
	Force        bool   `json:"force,omitzero"`
	DryRun       bool   `json:"dryRun,omitzero"`
	// SaveOnly stores the specs without a converge.
	SaveOnly bool `json:"saveOnly,omitzero"`
	// Expect, when set, is the digest that a dry run returned: an apply that
	// would no longer do the same is refused.
	Expect string `json:"expect,omitzero"`
	// NoSudoCache is that of ApplyWorkspaceParams.
	NoSudoCache bool `json:"noSudoCache,omitzero"`
}

func (s *Server) apply(ctx context.Context, c Caller, p ApplyParams) (*apply.Result, error) {
	fm := p.FieldManager
	if fm == "" {
		fm = string(c.Surface)
	}
	if apply.ReservedManager(fm) {
		return nil, jsonrpc.NewError(jsonrpc.CodeDenied, ReasonFieldManager, "the field manager "+fm+" is kept for the kernel")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	in, err := s.installed()
	if err != nil {
		return nil, err
	}
	a := &apply.Applier{Store: s.Store, Catalog: in.Catalog, Project: in.Project, Policies: in.Policies, Now: s.Now, Serve: s.Serve, Owner: s.Owner, Validate: s.Validate}
	res, err := whileStale(func() (*apply.Result, error) {
		return a.Apply(ctx, apply.Request{
			Objects: p.Objects, FieldManager: fm, Principal: c.Principal, Surface: c.Surface,
			Force: p.Force, DryRun: p.DryRun, SaveOnly: p.SaveOnly, Expect: p.Expect, NoSudoCache: p.NoSudoCache,
		})
	})
	if err != nil {
		return nil, err
	}
	s.submit(p.DryRun, append(slices.Clip(res.Runs), res.Hidden...))
	return res, nil
}

// maxStale bounds how often a call applies what changes each time that plugins validate it.
const maxStale = 3

// whileStale calls do, an apply, again when objects changed while their plugins validated
// them, as when a Run that goes on gives an output that they read.
func whileStale[R any](do func() (R, error)) (R, error) {
	for n := 1; ; n++ {
		res, err := do()
		if ae, ok := errors.AsType[*apply.Error](err); !ok || ae.Reason != apply.ReasonValidationStale || n == maxStale {
			return res, err
		}
	}
}

// RevertParams are the params of api/revert.
type RevertParams struct {
	Ref
	// Revision is the number of the revision to go back to.
	Revision int64 `json:"revision"`
	// SaveOnly is that of ApplyParams.
	SaveOnly bool `json:"saveOnly,omitzero"`
}

// revert applies the declared spec of an earlier revision of an object. It
// holds s.mu as an apply of the workspace does, so they go one at a time.
func (s *Server) revert(ctx context.Context, c Caller, p RevertParams) (*apply.Result, error) {
	key, err := p.key()
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	in, err := s.installed()
	if err != nil {
		return nil, err
	}
	a := &apply.Applier{Store: s.Store, Catalog: in.Catalog, Project: in.Project, Policies: in.Policies, Now: s.Now, Serve: s.Serve, Owner: s.Owner, Validate: s.Validate}
	res, err := whileStale(func() (*apply.Result, error) {
		return a.Revert(ctx, apply.RevertRequest{
			Target: key, Revision: p.Revision, Principal: c.Principal, Surface: c.Surface, SaveOnly: p.SaveOnly,
		})
	})
	if err != nil {
		return nil, err
	}
	s.submit(false, append(slices.Clip(res.Runs), res.Hidden...))
	return res, nil
}

// ApplyWorkspaceParams are the params of api/applyWorkspace. The kernel
// reads the workspace files itself; a client never sends them.
type ApplyWorkspaceParams struct {
	// Entry is that of ExpandParams.
	Entry string `json:"entry,omitzero"`
	// Layer, when set, makes it the active layer; NoLayer leaves none.
	Layer   string `json:"layer,omitzero"`
	NoLayer bool   `json:"noLayer,omitzero"`
	Locked  bool   `json:"locked,omitzero"`
	// Offline fetches no Package: what the cache lacks is an error.
	Offline bool `json:"offline,omitzero"`
	// Confirm is the digest of the install table the user confirmed.
	Confirm    string `json:"confirm,omitzero"`
	Force      bool   `json:"force,omitzero"`
	DryRun     bool   `json:"dryRun,omitzero"`
	SaveOnly   bool   `json:"saveOnly,omitzero"`
	NoPrune    bool   `json:"noPrune,omitzero"`
	RetryPrune bool   `json:"retryPrune,omitzero"`
	// NoSudoCache keeps the passwords of the privileges of the Runs the
	// apply causes out of the cache of the kernel.
	NoSudoCache bool `json:"noSudoCache,omitzero"`
}

func (s *Server) applyWorkspace(ctx context.Context, c Caller, p ApplyWorkspaceParams) (*apply.WorkspaceResult, error) {
	layer, err := layerOf(p.Layer, p.NoLayer)
	if err != nil {
		return nil, err
	}
	req := apply.WorkspaceRequest{
		Entry: p.Entry, Principal: c.Principal, Owner: s.owner(c), Surface: c.Surface, Layer: layer,
		Locked: p.Locked, Offline: p.Offline, Confirm: p.Confirm, Force: p.Force, DryRun: p.DryRun,
		SaveOnly: p.SaveOnly, NoPrune: p.NoPrune, RetryPrune: p.RetryPrune, NoSudoCache: p.NoSudoCache,
	}
	return fetchFirst(ctx, s, apply.FetchRequest{Entry: p.Entry, Principal: c.Principal, Offline: p.Offline}, func(found map[string]packages.Fetched) (*apply.WorkspaceResult, error) {
		req.Fetched = found
		return s.applyFetched(ctx, req)
	})
}

// layerOf returns the layer that a call names, or nil when it keeps the
// active one.
func layerOf(name string, none bool) (*apply.Layer, error) {
	switch {
	case name != "" && none:
		return nil, invalid("layer and noLayer cannot both be set")
	case name == "" && !none:
		return nil, nil
	}
	return &apply.Layer{Name: name, None: none}, nil
}

// UpdateLockParams are the params of api/updateLock.
type UpdateLockParams struct {
	// Entry is that of ExpandParams.
	Entry string `json:"entry,omitzero"`
	// Package is the name of the one Package to update; empty is all.
	Package string `json:"package,omitzero"`
	// Confirm, DryRun, SaveOnly and NoSudoCache are those of
	// ApplyWorkspaceParams.
	Confirm     string `json:"confirm,omitzero"`
	DryRun      bool   `json:"dryRun,omitzero"`
	SaveOnly    bool   `json:"saveOnly,omitzero"`
	NoSudoCache bool   `json:"noSudoCache,omitzero"`
}

// updateLock applies the workspace with its Packages from git resolved again.
func (s *Server) updateLock(ctx context.Context, c Caller, p UpdateLockParams) (*apply.WorkspaceResult, error) {
	req := apply.WorkspaceRequest{
		Entry: p.Entry, Principal: c.Principal, Owner: s.owner(c), Surface: c.Surface, Update: &apply.Update{Package: p.Package},
		Confirm: p.Confirm, DryRun: p.DryRun, SaveOnly: p.SaveOnly, NoSudoCache: p.NoSudoCache,
	}
	return fetchFirst(ctx, s, apply.FetchRequest{Entry: p.Entry, Principal: c.Principal, Update: req.Update}, func(found map[string]packages.Fetched) (*apply.WorkspaceResult, error) {
		req.Fetched = found
		return s.applyFetched(ctx, req)
	})
}

// maxFetches bounds how often a call fetches again for files that changed.
const maxFetches = 3

// fetchFirst fetches what req needs while other calls go on, as that may take
// minutes, and then calls do, with what it found, as the only call that
// changes what is installed. It starts over when the files changed meanwhile.
func fetchFirst[R any](ctx context.Context, s *Server, req apply.FetchRequest, do func(map[string]packages.Fetched) (R, error)) (R, error) {
	for n := 1; ; n++ {
		found, err := s.Workspace.Fetch(ctx, req)
		if err != nil {
			var zero R
			return zero, err
		}
		res, err := func() (R, error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			return do(found)
		}()
		if ae, ok := errors.AsType[*apply.Error](err); !ok || ae.Reason != apply.ReasonWorkspaceChanged || n == maxFetches {
			return res, err
		}
	}
}

// applyFetched applies the workspace, with s.mu held: applies go one at a
// time, each with what the previous one installed.
func (s *Server) applyFetched(ctx context.Context, req apply.WorkspaceRequest) (*apply.WorkspaceResult, error) {
	res, err := whileStale(func() (*apply.WorkspaceResult, error) { return s.Workspace.Apply(ctx, req) })
	if err != nil {
		// The Runs that delete the built-in objects of a Package are stored
		// though the apply waits for them.
		if ae, ok := errors.AsType[*apply.Error](err); ok {
			if d, ok := ae.Details.(apply.InUseDetails); ok {
				if d.Installed != nil {
					if ierr := s.Install(ctx, d.Installed); ierr != nil {
						// The client gets the message of ae alone.
						ae.Message += fmt.Sprintf("; its Runs may wait until the next apply, as installing what they need failed: %v", ierr)
					}
				}
				s.submit(req.DryRun, d.Runs)
			}
		}
		return nil, err
	}
	// The install comes first, so that the Runs go to the plugins it
	// brings. They are stored, so they are taken up even when it fails.
	if res.Installed != nil {
		err = s.Install(ctx, res.Installed)
	}
	s.submit(req.DryRun, res.Runs)
	if err != nil {
		return nil, fmt.Errorf("the workspace was applied, but installing what it gives failed: %w", err)
	}
	return res, nil
}

// TrustParams are the params of api/trust.
type TrustParams struct {
	// Entry is that of ExpandParams.
	Entry string `json:"entry,omitzero"`
	// Offline fetches no Package: what the cache lacks is an error.
	Offline bool `json:"offline,omitzero"`
	// Agents, when set, changes whether an agent at the command line is judged as
	// the user in the workspace.
	Agents *bool `json:"agents,omitzero"`
	// Expect, when set, is the digest in the details of the WorkspaceNotTrusted
	// that the user was asked about: a workspace that is no longer so is refused
	// with those of now.
	Expect string `json:"expect,omitzero"`
}

// trust reads the workspace files, writes up1x.lock, and records in the
// configuration of the user that the user trusts what the files install.
// It shows the install table of what it trusted. An agent cannot trust.
func (s *Server) trust(ctx context.Context, c Caller, p TrustParams) (*apply.TrustResult, error) {
	return fetchFirst(ctx, s, apply.FetchRequest{Entry: p.Entry, Principal: c.Principal, Trust: true, Expect: p.Expect, Offline: p.Offline}, func(found map[string]packages.Fetched) (*apply.TrustResult, error) {
		return s.Workspace.Trust(ctx, apply.TrustRequest{Entry: p.Entry, Principal: c.Principal, Surface: c.Surface, Agents: p.Agents, Expect: p.Expect, Fetched: found})
	})
}

// DeleteParams are the params of api/delete.
type DeleteParams struct {
	Targets []render.ObjectRef `json:"targets"`
	DryRun  bool               `json:"dryRun,omitzero"`
	// Expect, when set, is the digest that a dry run returned: a delete that
	// would no longer do the same is refused.
	Expect string `json:"expect,omitzero"`
}

func (s *Server) delete(ctx context.Context, c Caller, p DeleteParams) (*apply.Result, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	in, err := s.installed()
	if err != nil {
		return nil, err
	}
	a := &apply.Applier{Store: s.Store, Catalog: in.Catalog, Project: in.Project, Policies: in.Policies, Now: s.Now, Serve: s.Serve, Owner: s.Owner}
	res, err := a.Delete(ctx, apply.DeleteRequest{Targets: p.Targets, Principal: c.Principal, Surface: c.Surface, DryRun: p.DryRun, Expect: p.Expect})
	if err != nil {
		return nil, err
	}
	s.submit(p.DryRun, append(slices.Clip(res.Runs), res.Hidden...))
	return res, nil
}

// AdoptParams are the params of api/adopt.
type AdoptParams struct {
	Targets []render.ObjectRef `json:"targets,omitzero"`
	// FromScope is the fencingScope of the Store whose marks the Runs take
	// over; without targets, every object whose kind has an adopt is
	// adopted.
	FromScope   string `json:"fromScope,omitzero"`
	NoSudoCache bool   `json:"noSudoCache,omitzero"`
}

func (s *Server) adopt(ctx context.Context, c Caller, p AdoptParams) (*apply.AdoptResult, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	in, err := s.installed()
	if err != nil {
		return nil, err
	}
	a := &apply.Applier{Store: s.Store, Catalog: in.Catalog, Project: in.Project, Policies: in.Policies, Now: s.Now, Serve: s.Serve, Owner: s.Owner}
	res, err := a.Adopt(ctx, apply.AdoptRequest{
		Targets: p.Targets, FromScope: p.FromScope, Principal: c.Principal, Surface: c.Surface, NoSudoCache: p.NoSudoCache,
	})
	if err != nil {
		return nil, err
	}
	s.submit(false, res.Runs)
	return res, nil
}

// submit hands the Runs that a call made to the Executor.
func (s *Server) submit(dryRun bool, runs []string) {
	if dryRun {
		return
	}
	for _, name := range runs {
		s.Executor.Submit(name)
	}
}

// RunParams are the params of api/run.
type RunParams struct {
	Target         Ref            `json:"target"`
	Action         string         `json:"action"`
	Inputs         map[string]any `json:"inputs,omitzero"`
	DryRun         bool           `json:"dryRun,omitzero"`
	IdempotencyKey string         `json:"idempotencyKey,omitzero"`
	// NoSudoCache keeps the password of the privilege of the Run out of
	// the cache of the kernel.
	NoSudoCache bool `json:"noSudoCache,omitzero"`
	// Args are the arguments after -- on the command line. They go to the
	// input that x-up1x-args marks; an action without one refuses them.
	// Absent means none were given, and empty means -- alone.
	Args []string `json:"args,omitzero"`
	// RetryOf names a Run to retry, which ended other than Succeeded, in
	// place of a target, action and inputs. FromStart runs every step of a
	// Run of an orchestrator, or on a Composition, again, rather than reuse
	// those that succeeded.
	RetryOf   string `json:"retryOf,omitzero"`
	FromStart bool   `json:"fromStart,omitzero"`
	// CallerDir is the absolute path of the folder that the client works in, for a
	// target that asks for it; any other Run leaves it out. A server takes none.
	CallerDir string `json:"callerDir,omitzero"`
}

// RunResult is the result of api/run and api/cancel.
type RunResult struct {
	// Run is the Run as it stands once the call is stored.
	Run object.Object `json:"run"`
	// Existing reports a Run that was already there, which the
	// idempotency key named.
	Existing bool `json:"existing,omitzero"`
}

func (s *Server) run(ctx context.Context, c Caller, p RunParams) (RunResult, error) {
	if p.RetryOf != "" {
		return s.retry(ctx, c, p)
	}
	if p.FromStart {
		return RunResult{}, invalid("fromStart goes with retryOf")
	}
	if p.CallerDir != "" && s.Serve {
		return RunResult{}, invalid("callerDir is a folder of the machine of the kernel, which a server runs nothing in for its callers")
	}
	key, err := p.Target.key()
	if err != nil {
		return RunResult{}, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	in, err := s.installed()
	if err != nil {
		return RunResult{}, err
	}
	k, err := in.Catalog.ForObject(key.APIVersion, key.Kind)
	if err != nil {
		return RunResult{}, invalid("%v", err)
	}
	if p.Action == "" {
		if k.Spec == nil || k.Spec.DefaultAction == "" {
			return RunResult{}, invalid("%s has no default action; name the action", k.Name())
		}
		p.Action = k.Spec.DefaultAction
	}
	var created run.Created
	var sealer *secret.Sealer
	for {
		err = s.Store.Tx(ctx, func(tx *store.Tx) error {
			return s.createRun(ctx, tx, c, in, key, k, p, sealer, &created)
		})
		// A sensitive input needs the key of the store, which is read, or
		// made, outside the transaction.
		if !errors.Is(err, run.ErrNeedsSealer) || sealer != nil {
			break
		}
		if sealer, err = s.sealer(ctx); err != nil {
			return RunResult{}, err
		}
	}
	if err != nil {
		return RunResult{}, err
	}
	if !created.Existing {
		s.Executor.Submit(created.Record.Object.Metadata.Name)
	}
	return RunResult{Run: created.Record.Object, Existing: created.Existing}, nil
}

// createRun makes the Run that p asks for, within tx.
func (s *Server) createRun(ctx context.Context, tx *store.Tx, c Caller, in *apply.Installed, key object.Key, k *catalog.Kind, p RunParams, sealer *secret.Sealer, created *run.Created) error {
	j, err := s.judge(ctx, tx, c)
	if err != nil {
		return err
	}
	target, err := tx.Get(ctx, key)
	if err := may(j, kinds.VerbRun, key, run.ActionName(k, p.Action), target, err); err != nil {
		return err
	}
	if err != nil {
		return err
	}
	r, err := apply.NewRenderer(ctx, tx, in.Catalog, in.Project)
	if err != nil {
		return err
	}
	res, renderErr := r.AsStored(target.Object.Metadata.UID).Render(ctx, target)
	renderErr = hideRender(j, target, renderErr)
	if p.Inputs, err = withArgs(k, res, p); err != nil {
		return err
	}
	if res != nil && p.CallerDir != "" && res.Actions[run.ActionName(k, p.Action)].CallerDir {
		if p.CallerDir, err = callerDir(p.CallerDir); err != nil {
			return err
		}
	}
	*created, err = run.Create(ctx, tx, run.Request{
		CallerDir: p.CallerDir,
		Target:    target, Render: res, RenderErr: renderErr, Action: p.Action, Inputs: p.Inputs,
		DryRun: p.DryRun, Key: p.IdempotencyKey, NoSudoCache: p.NoSudoCache,
		Principal: c.Principal, CreatedBy: c.Principal.String(), Surface: c.Surface,
		Direct: true, PolicyDigest: in.Policies.Digest(), Now: s.now(), Sealer: sealer,
	})
	if err == nil && created.Existing {
		// The Run of an earlier call says how it went.
		return mayRead(ctx, tx, j, kinds.VerbGet, created.Record.Object.Key(), created.Record, nil)
	}
	return err
}

// callerDir returns the folder at dir without symbolic links, so that it stays the one that
// an approval shows.
func callerDir(dir string) (string, error) {
	if !filepath.IsAbs(dir) {
		return "", invalid("callerDir %q is not an absolute path", dir)
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", invalid("callerDir: %v", err)
	}
	if info, err := os.Stat(resolved); err != nil || !info.IsDir() {
		return "", invalid("callerDir %q is not a folder", dir)
	}
	return resolved, nil
}

// retry makes the Run that retries the Run p.RetryOf.
func (s *Server) retry(ctx context.Context, c Caller, p RunParams) (RunResult, error) {
	if p.Target != (Ref{}) || p.Action != "" || p.Inputs != nil || p.Args != nil || p.DryRun || p.IdempotencyKey != "" || p.CallerDir != "" {
		return RunResult{}, invalid("a retry takes the target, action, inputs and folder of the Run it retries")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	in, err := s.installed()
	if err != nil {
		return RunResult{}, err
	}
	var created run.Created
	var obj object.Object
	err = s.Store.Tx(ctx, func(tx *store.Tx) error {
		j, err := s.judge(ctx, tx, c)
		if err != nil {
			return err
		}
		if err := s.mayOnRun(ctx, tx, c, kinds.VerbRun, p.RetryOf, runKey(kinds.Run, p.RetryOf)); err != nil {
			return err
		}
		old, err := run.Get(ctx, tx, p.RetryOf)
		if err != nil {
			return err
		}
		t := old.Spec.Target
		target, err := tx.Get(ctx, object.Key{APIVersion: t.APIVersion, Kind: t.Kind, Namespace: object.DefaultNamespace, Name: t.Name})
		if err != nil {
			return err
		}
		r, err := apply.NewRenderer(ctx, tx, in.Catalog, in.Project)
		if err != nil {
			return err
		}
		res, renderErr := r.AsStored(target.Object.Metadata.UID).Render(ctx, target)
		req := run.Request{
			Target: target, Render: res, RenderErr: hideRender(j, target, renderErr), NoSudoCache: p.NoSudoCache,
			Principal: c.Principal, CreatedBy: c.Principal.String(), Surface: c.Surface,
			Direct: true, PolicyDigest: in.Policies.Digest(), Now: s.now(),
		}
		if err := req.Retry(ctx, tx, r.Env(run.Env{Policies: in.Policies, Catalog: in.Catalog}), old, p.FromStart); err != nil {
			return err
		}
		if created, err = run.Create(ctx, tx, req); err != nil {
			return err
		}
		// Its inputs are those of the Run it retries, which may be another's.
		obj, err = s.seen(ctx, tx, c, created.Record)
		return err
	})
	if err != nil {
		return RunResult{}, err
	}
	if !created.Existing {
		s.Executor.Submit(created.Record.Object.Metadata.Name)
	}
	return RunResult{Run: obj, Existing: created.Existing}, nil
}

// AnswerParams are the params of api/answer.
type AnswerParams struct {
	// Input is the name of the Input.
	Input string `json:"input"`
	// Value is the answer: approve or reject for an approval, an option for
	// a choice, the text of a text Input, or the secret of a secret Input.
	Value string `json:"value,omitzero"`
	// Reject rejects an Input that a plugin asked for, which denies its
	// Run.
	Reject bool `json:"reject,omitzero"`
	// ResourceVersion, when set, is the resource version of the Input that
	// the answer was given to.
	ResourceVersion string `json:"resourceVersion,omitzero"`
	// DryRun only tells whether the caller may answer, and an approval of theirs
	// would count: nothing is recorded, and Value is not read.
	DryRun bool `json:"dryRun,omitzero"`
}

// mayAnswer returns the Input of p when an answer of c to it would count.
func (s *Server) mayAnswer(ctx context.Context, c Caller, p AnswerParams) (obj object.Object, err error) {
	dry := errors.New("dry run")
	err = s.Store.Tx(ctx, func(tx *store.Tx) error {
		groups, err := s.answerer(ctx, tx, c, p.Input)
		if err != nil {
			return err
		}
		in, err := run.GetInput(ctx, tx, p.Input)
		if err != nil {
			return err
		}
		if obj, err = s.seen(ctx, tx, c, in.Record); err != nil {
			return err
		}
		if in.Spec.Type == kinds.InputApproval {
			_, err = run.Answer(ctx, tx, run.AnswerRequest{
				Input: p.Input, By: c.Principal, Surface: c.Surface, Value: kinds.AnswerApprove, Owner: s.Owner, Now: s.now(), Shared: s.Serve, Groups: groups,
			})
			if err != nil {
				return s.notAsked(ctx, tx, c, p.Input, err)
			}
		}
		return dry
	})
	if errors.Is(err, dry) {
		err = nil
	}
	return obj, err
}

func (s *Server) answer(ctx context.Context, c Caller, p AnswerParams) (object.Object, error) {
	if p.Input != "" && p.DryRun {
		return s.mayAnswer(ctx, c, p)
	}
	if p.Input == "" || (p.Value == "" && !p.Reject) {
		return object.Object{}, invalid("input and value are both needed")
	}
	var in run.Input
	var obj object.Object
	var sealer *secret.Sealer
	var err error
	for {
		err = s.Store.Tx(ctx, func(tx *store.Tx) error {
			if s.Executor.Ended() {
				return stopping()
			}
			groups, err := s.answerer(ctx, tx, c, p.Input)
			if err != nil {
				return err
			}
			in, err = run.Answer(ctx, tx, run.AnswerRequest{
				Input: p.Input, ResourceVersion: p.ResourceVersion, By: c.Principal, Surface: c.Surface,
				Value: p.Value, Reject: p.Reject, Sealer: sealer, Owner: s.Owner, Passwords: s.Passwords, Now: s.now(),
				Shared: s.Serve, Groups: groups,
			})
			if err != nil {
				return s.notAsked(ctx, tx, c, p.Input, err)
			}
			obj, err = s.seen(ctx, tx, c, in.Record)
			return err
		})
		// A secret answer needs the key of the store, which is read, or
		// made, outside the transaction.
		if !errors.Is(err, run.ErrNeedsSealer) || sealer != nil {
			break
		}
		if sealer, err = s.sealer(ctx); err != nil {
			return object.Object{}, err
		}
	}
	if err != nil {
		return object.Object{}, err
	}
	// The Run goes on with the answer.
	s.Executor.Submit(in.Spec.RunRef)
	return obj, nil
}

// withArgs returns the inputs of p with its arguments in the input that
// x-up1x-args marks.
func withArgs(k *catalog.Kind, res *render.Result, p RunParams) (map[string]any, error) {
	if p.Args == nil {
		return p.Inputs, nil
	}
	name := k.ArgsInput(p.Action)
	if res != nil {
		if a, ok := res.Actions[p.Action]; ok && len(a.Inputs) > 0 {
			name = catalog.ArgsInputOf(a.Inputs)
		}
	}
	if name == "" {
		allow := ""
		if a := k.Action(p.Action); a != nil && a.InputsFrom != nil {
			allow = fmt.Sprintf("; to allow them, add an input to %s, such as args: { type: array, items: { type: string }, %s: true }", a.InputsFrom.Path, catalog.KeywordArgs)
		}
		return nil, invalid("action %s of %s takes no arguments after --%s", p.Action, k.Name(), allow)
	}
	if _, ok := p.Inputs[name]; ok {
		return nil, invalid("input %s is given both with the inputs and after --", name)
	}
	out := maps.Clone(p.Inputs)
	if out == nil {
		out = map[string]any{}
	}
	args := make([]any, len(p.Args))
	for i, a := range p.Args {
		args[i] = a
	}
	out[name] = args
	return out, nil
}

// CancelParams are the params of api/cancel.
type CancelParams struct {
	// Run is the name of the Run.
	Run string `json:"run"`
}

func (s *Server) cancel(ctx context.Context, c Caller, p CancelParams) (RunResult, error) {
	if p.Run == "" {
		return RunResult{}, invalid("run is needed")
	}
	err := s.Store.Tx(ctx, func(tx *store.Tx) error {
		return s.mayOnRun(ctx, tx, c, kinds.VerbCancel, p.Run, runKey(kinds.Run, p.Run))
	})
	if err != nil {
		return RunResult{}, err
	}
	created, err := s.Executor.Cancel(ctx, p.Run)
	if err != nil {
		return RunResult{}, err
	}
	var obj object.Object
	err = s.Store.Tx(ctx, func(tx *store.Tx) error {
		obj, err = s.seen(ctx, tx, c, created.Record)
		return err
	})
	return RunResult{Run: obj}, err
}
