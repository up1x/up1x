package run

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/policy"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/rbac"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
)

// Defaults of an Executor.
const (
	// DefaultLockWait is how long a Run waits for its lease before it
	// fails.
	DefaultLockWait = 5 * time.Minute
	// DefaultTick is how often the Executor looks at the Runs that wait.
	DefaultTick = time.Second
	// DefaultKillWait is how long the Executor waits, when it starts, for
	// the plugin processes of a previous kernel to die.
	DefaultKillWait = 5 * time.Second
	// DefaultArgvTimeout is how long RootActions waits for a plugin to say
	// which program an action runs as root, and DefaultArgvTotal how long
	// for all the answers and the starts of their plugins.
	DefaultArgvTimeout = 5 * time.Second
	DefaultArgvTotal   = 30 * time.Second
	// PruneEvery is how often finished Runs past their retention go, and what
	// the store no longer has to keep.
	PruneEvery = time.Hour
)

// Reasons of Runs that the Executor ends.
const (
	// ReasonPluginNotStarted fails a Run whose plugin could not be
	// started; nothing was invoked.
	ReasonPluginNotStarted = "PluginNotStarted"
	// ReasonFinished refuses to cancel a Run that has ended.
	ReasonFinished = "Finished"
	// ReasonNotCancellable refuses to cancel an Unknown Run, whose outcome
	// the kernel has not resolved yet.
	ReasonNotCancellable = "NotCancellable"
)

// ErrWorkspaceNotLoaded is wrapped by the error an EnvFunc returns while
// the kernel has nothing installed, because the workspace files differ
// from what the latest apply installed. The Runs that need judging or
// invoking wait, with the condition ConditionWorkspaceNotLoaded, and do not
// keep the kernel alive.
var ErrWorkspaceNotLoaded = errors.New("the workspace is not loaded")

// ConditionWorkspaceNotLoaded is the condition of a Pending Run that waits
// for the workspace to be applied.
const ConditionWorkspaceNotLoaded = "WorkspaceNotLoaded"

// StatusDeletionRequested is the member of the status of an object that
// names the Run that deletes it, or for an object that is only forgotten, a Run
// that deletes what refers to it.
const StatusDeletionRequested = "deletionRequested"

// HolderPrefix starts the holder of the lease a Run takes, which is
// followed by the name of the Run.
const HolderPrefix = "run/"

// RenderFunc renders a stored object.
type RenderFunc func(ctx context.Context, rec store.Record) (*render.Result, error)

// RewriteFunc renders a stored object again and writes that into rec. j, nil on
// a local kernel, judges the Secrets that it comes to use.
type RewriteFunc func(ctx context.Context, rec *store.Record, j *rbac.Judge, now time.Time) error

// Env is what the Executor judges Runs by and computes their digests with,
// as the kernel has the workspace loaded now.
type Env struct {
	// Policies are the Policies. Runs must be created with their digest.
	Policies *policy.Set
	// Render renders a stored object with the store as it is now.
	Render RenderFunc
	// RenderDelete is Render for a Run of the delete of the lifecycle, which
	// takes the children of a Composition as they are stored. Nil is Render.
	RenderDelete RenderFunc
	// Stored returns Render and Rewrite with the object of the UID uid as it is
	// stored when it is a child of a Composition, rather than as its parent gives
	// it now. Nil is Render and Rewrite.
	Stored func(uid string) (RenderFunc, RewriteFunc)
	// Judged returns an Env whose Render, RenderDelete, Rewrite, Stored and Judged take the
	// objects of the UIDs in was as they were as a Run on them was judged. Nil is e itself.
	Judged func(was map[string]*kinds.RunJudged) Env
	// Rewrite writes into rec what Render gives, or that it does not render, as
	// after every change of what rec depends on.
	Rewrite RewriteFunc
	// Overlays returns who wrote the Overlays that patch rec as Render gives it, as
	// store.Record.OverlayWriters, or nil when nothing tells. A nil func is none.
	Overlays func(ctx context.Context, rec store.Record) (map[string]map[string]store.Writer, error)
	// Owner is the name of the owner in local mode.
	Owner string
	// Catalog holds the kinds of the objects that Runs wait for.
	Catalog *catalog.Catalog
	// Rights are, on a server, the Roles that the origin principal of each
	// Run is judged by. A local kernel has none and judges none.
	Rights *rbac.Set
	// TrustAgents reports that the user has an agent at the command line judged as
	// themselves: what it asks for there, and what it applied from the files. A server
	// and the profile serve never do.
	TrustAgents bool
}

// on returns e for a Run on the object with the UID uid that no Run on the
// Composition whose child it is made, and for all that such a Run makes in turn:
// its target is as it is stored, which is what a plugin gets.
func (e Env) on(uid string) Env {
	if e.Stored != nil {
		e.Render, e.Rewrite = e.Stored(uid)
	}
	return e
}

// renderOf returns what renders the target of the Run c, below the Run root on the
// Composition that it is in, if any: for a delete, and for the steps of one on the children,
// as the store holds them.
func (e Env) renderOf(c, root Created) RenderFunc {
	if e.RenderDelete != nil && (c.Lifecycle() == LifecycleDelete || root.Lifecycle() == LifecycleDelete) {
		return e.RenderDelete
	}
	return e.Render
}

// ofStep returns e for the child Run of the step id of the Run c. When that is a step of
// finally, or c is below one, the targets of c and of the Runs above it render as they were
// judged, not as they are now. With finally set, that holds whatever id is.
func (e Env) ofStep(ctx context.Context, tx *store.Tx, c Created, id string, finally bool) (Env, error) {
	was := map[string]*kinds.RunJudged{}
	for {
		t := c.Spec.Target
		if k, err := e.Catalog.ForObject(t.APIVersion, t.Kind); err == nil {
			if comp := k.Composition(); comp != nil {
				finally = finally || ofFinally(comp.Actions[c.Spec.Action], id)
			}
		}
		if finally && c.keepsSpec() {
			was[t.UID] = c.Status.Judged
		}
		parent := c.Record.Object.Metadata.Labels[LabelParentRun]
		if parent == "" {
			break
		}
		id, _ = stepOf(c.Spec)
		var err error
		if c, err = Get(ctx, tx, parent); err != nil {
			return e, err
		}
	}
	if len(was) > 0 && e.Judged != nil {
		j := e.Judged(was)
		e.Render, e.RenderDelete, e.Rewrite, e.Stored, e.Judged = j.Render, j.RenderDelete, j.Rewrite, j.Stored, j.Judged
	}
	return e, nil
}

// owner returns the name that the group owner is matched by for p: the owner
// of a local kernel or, on a server, p when a RoleBinding makes it one.
func (e Env) owner(p principal.Principal) string {
	if e.Rights == nil {
		return e.Owner
	}
	return e.Rights.OwnerName(p)
}

// SettleFunc writes the outcome of the Run c, a step of the lifecycle of
// its target that has ended, into its target within tx, and returns the
// Runs that it made, for the Executor to take up.
type SettleFunc func(ctx context.Context, tx *store.Tx, c Created) ([]string, error)

// EnvFunc returns the Env for the store as tx sees it.
type EnvFunc func(ctx context.Context, tx *store.Tx) (Env, error)

// ExecutorOptions configure an Executor.
type ExecutorOptions struct {
	Store   *store.Store
	Invoker *Invoker
	Env     EnvFunc
	// Settle writes the outcome of each Run of the lifecycle of an object
	// once it ends. Nil writes nothing.
	Settle SettleFunc
	// Followed, when not nil, holds what Runs with ephemeral logs write. The
	// Executor lets go of it some time after each Run has ended.
	Followed *Followed
	Now      func() time.Time
	Logger   *slog.Logger
	// LockWait, Tick and KillWait default to DefaultLockWait, DefaultTick
	// and DefaultKillWait.
	LockWait time.Duration
	Tick     time.Duration
	KillWait time.Duration
	// Backoff is the wait before the automatic retry of an attempt; it
	// defaults to RetryBackoff.
	Backoff func(attempt int) time.Duration
	// ArgvTimeout and ArgvTotal bound the questions of RootActions to
	// plugins, one and all of them; they default to DefaultArgvTimeout and
	// DefaultArgvTotal.
	ArgvTimeout time.Duration
	ArgvTotal   time.Duration
}

// Executor moves Runs from Pending to a final phase: it judges each one by
// Policy once, waits for its Inputs, takes its lease, checks its digest
// again, and invokes it. It also cancels Runs, recovers those that a
// previous kernel left, and prunes finished ones.
type Executor struct {
	opts ExecutorOptions
	wake chan struct{}

	mu sync.Mutex
	// active holds the Runs that have not ended, as last seen.
	active   map[string]State
	inflight map[string]bool
	// left holds those that are the next kernel's to go on with, as they need a plugin
	// that is of another up1x than this one, and those that wait for them.
	left map[string]bool
	// notBefore holds when a Run that waits for a backoff may go on.
	notBefore map[string]time.Time
	// unsettled holds the Runs that ended and whose outcome Settle has not
	// written yet, each with its parent when it waits for that to end first.
	unsettled map[string]string
	lastPrune time.Time
	// notLoaded is set while the Env says the workspace is not loaded.
	notLoaded bool

	// recovered is set once Recover succeeded, before Run or within it, and
	// began is when.
	recovered bool
	began     time.Time

	// drain is closed once Drain was called.
	drain     chan struct{}
	drainOnce sync.Once
	// ended is what Ended reports.
	ended atomic.Bool

	invokes sync.WaitGroup
}

// NewExecutor returns an Executor.
func NewExecutor(opts ExecutorOptions) *Executor {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.LockWait == 0 {
		opts.LockWait = DefaultLockWait
	}
	if opts.Tick == 0 {
		opts.Tick = DefaultTick
	}
	if opts.KillWait == 0 {
		opts.KillWait = DefaultKillWait
	}
	if opts.Backoff == nil {
		opts.Backoff = RetryBackoff
	}
	if opts.ArgvTimeout == 0 {
		opts.ArgvTimeout = DefaultArgvTimeout
	}
	if opts.ArgvTotal == 0 {
		opts.ArgvTotal = DefaultArgvTotal
	}
	return &Executor{
		opts: opts, wake: make(chan struct{}, 1), drain: make(chan struct{}),
		active: map[string]State{}, inflight: map[string]bool{}, left: map[string]bool{}, notBefore: map[string]time.Time{}, unsettled: map[string]string{},
	}
}

// Run recovers the Runs that a previous kernel left, unless Recover did
// already, then moves Runs on until ctx ends. It then waits for the invokes
// under way, whose outcome becomes unknown. After Drain, it returns by itself
// once no Run is Running.
func (x *Executor) Run(ctx context.Context) error {
	if !x.recovered {
		if err := x.Recover(ctx); err != nil {
			if ctx.Err() != nil {
				// Stopped before it began.
				return nil
			}
			return err
		}
	}
	defer x.invokes.Wait()
	t := time.NewTicker(x.opts.Tick)
	defer t.Stop()
	for {
		x.Sweep(ctx)
		if x.Draining() && !x.Running() {
			// Once more, for the outcome of the Run that ended last, and for an
			// answer that was given since: none is from here on.
			x.ended.Store(true)
			x.invokes.Wait()
			x.Sweep(ctx)
			if !x.Running() {
				return nil
			}
			x.ended.Store(false)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		case <-x.wake:
		}
	}
}

// Drain makes Run return once no Run is Running, as when the kernel is asked to
// stop. Until then no other Run starts or goes on, but for those that one that is
// Running waits for, its child Runs and theirs: the next kernel takes the rest up.
func (x *Executor) Drain() {
	x.drainOnce.Do(func() { close(x.drain) })
	x.wakeUp()
}

// Draining reports whether Drain was called.
func (x *Executor) Draining() bool {
	select {
	case <-x.drain:
		return true
	default:
		return false
	}
}

// Ended reports whether a Run that becomes Running by an answer now would be
// invoked no more, as Run returns after Drain. The answer has to ask within its
// transaction: Run looks at the Runs once more after those that were told false.
func (x *Executor) Ended() bool { return x.ended.Load() }

// wakeUp makes Run look at the Runs now.
func (x *Executor) wakeUp() {
	select {
	case x.wake <- struct{}{}:
	default:
	}
}

// Recover kills the plugin processes that a previous kernel left, makes
// its Running Runs Unknown and resolves them, and takes up every Run that
// has not ended. It comes before anything else starts a plugin: it would
// take the program for one that a previous kernel left.
func (x *Executor) Recover(ctx context.Context) error {
	if _, err := plugin.KillLeftovers(ctx, x.opts.Store, x.opts.KillWait); err != nil {
		return err
	}
	now := x.opts.Now()
	err := x.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		opts := store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Run}
		for {
			page, err := tx.List(ctx, opts)
			if err != nil {
				return fmt.Errorf("list runs: %w", err)
			}
			for _, rec := range page.Items {
				if err := x.recoverRun(ctx, tx, rec, now); err != nil {
					return err
				}
			}
			if page.Continue == "" {
				return nil
			}
			opts.Continue = page.Continue
		}
	})
	if err != nil {
		return fmt.Errorf("recover runs: %w", err)
	}
	x.recovered, x.began = true, now
	return nil
}

// recoverRun takes up the Run of rec, left by a previous kernel: a Run
// that was Running becomes Unknown and is resolved. A child Run that
// resolves a value for another Run is cancelled: the secret/resolve that
// waited for it ended with that kernel.
func (x *Executor) recoverRun(ctx context.Context, tx *store.Tx, rec store.Record, now time.Time) error {
	c, err := Decode(rec)
	if err != nil {
		return err
	}
	if c.Status.Phase.Final() {
		if c.Unsettled() || c.changedOutputs() {
			x.see(c, now)
		}
		return nil
	}
	if isResolveChild(c) {
		return endResolveChild(ctx, tx, &c, Cancel, "", "the kernel stopped while the Run resolved a value", now)
	}
	// Nothing of a Run on a Composition itself was invoked: it finds its child Runs again.
	if c.Status.Phase == kinds.PhaseRunning && StateOf(c.Status).Condition != WaitingForChildren && !c.Status.Composition {
		if err := c.Advance(Lost, "", "the kernel stopped during the invoke", now); err != nil {
			return err
		}
	}
	if c.Status.Phase == kinds.PhaseUnknown {
		if err := ResolveUnknown(ctx, tx, &c, now); err != nil {
			return err
		}
	}
	if c.Status.Phase == kinds.PhaseAwaitingInput {
		// The passwords the previous kernel held are gone with it.
		if err := renewPasswords(ctx, tx, &c, now); err != nil {
			return err
		}
	}
	x.see(c, now)
	return nil
}

// Submit tells the Executor about a Run that was created, or whose Inputs
// were answered.
func (x *Executor) Submit(name string) {
	x.mu.Lock()
	if _, ok := x.active[name]; !ok {
		x.active[name] = State{Phase: kinds.PhasePending}
	}
	x.mu.Unlock()
	x.wakeUp()
}

// Busy reports whether a Run keeps the kernel alive: one that is Pending,
// Running, or Unknown. A Run that waits only for a person does not.
func (x *Executor) Busy() bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	if len(x.inflight) > 0 {
		return true
	}
	for _, s := range x.active {
		switch s.Phase {
		case kinds.PhasePending:
			// A Pending Run cannot go on while the workspace is not
			// loaded: it waits for the user, as an Input does.
			if !x.notLoaded {
				return true
			}
		case kinds.PhaseRunning:
			// An orchestrator that waits for other Runs alone waits as a
			// person does; one with a time to wake does not.
			if s.Condition != WaitingForChildren || s.Timer {
				return true
			}
		case kinds.PhaseUnknown:
			return true
		default:
		}
	}
	return false
}

// Running reports whether a Run is being invoked or is Running, so that a
// kernel asked to stop waits for it. An orchestrator that waits for its children
// is not among them, as nothing of it is invoked then, nor is any Run that would
// be invoked while the workspace is not loaded, which only an apply changes, or that
// was left to the next kernel.
func (x *Executor) Running() bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	if len(x.inflight) > 0 {
		return true
	}
	if x.notLoaded {
		return false
	}
	for name, s := range x.active {
		if s.running() && !x.left[name] {
			return true
		}
	}
	return false
}

// Sweep moves every Run that has not ended as far as it can go now, lets
// Inputs past their time expire, and prunes finished Runs and the store once in a
// while.
func (x *Executor) Sweep(ctx context.Context) {
	now := x.opts.Now()
	if err := x.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		_, err := ExpireInputs(ctx, tx, now)
		return err
	}); err != nil {
		x.opts.Logger.ErrorContext(ctx, "expire inputs", "err", err)
	}
	if now.Sub(x.lastPrune) >= PruneEvery {
		if err := x.prune(ctx, now); err != nil {
			x.opts.Logger.ErrorContext(ctx, "prune", "err", err)
		} else {
			x.lastPrune = now
		}
	}
	if err := x.opts.Invoker.SweepMaskers(ctx); err != nil && ctx.Err() == nil {
		x.opts.Logger.ErrorContext(ctx, "sweep masks", "err", err)
	}
	if err := x.opts.Invoker.SweepPasswords(ctx); err != nil && ctx.Err() == nil {
		x.opts.Logger.ErrorContext(ctx, "sweep passwords", "err", err)
	}
	if x.opts.Followed != nil {
		if err := x.opts.Followed.sweep(ctx, x.opts.Store); err != nil && ctx.Err() == nil {
			x.opts.Logger.ErrorContext(ctx, "sweep followed logs", "err", err)
		}
	}
	x.mu.Lock()
	var ended []string
	for name, parent := range x.unsettled {
		if _, active := x.active[parent]; !active {
			ended = append(ended, name)
		}
	}
	x.mu.Unlock()
	slices.Sort(ended)
	for _, name := range ended {
		if err := x.settle(ctx, name); err != nil && ctx.Err() == nil {
			x.opts.Logger.ErrorContext(ctx, "settle run", "run", name, "err", err)
		}
	}
	x.mu.Lock()
	names := make([]string, 0, len(x.active))
	for name := range x.active {
		names = append(names, name)
	}
	x.mu.Unlock()
	slices.Sort(names)
	for _, name := range names {
		if ctx.Err() != nil {
			return
		}
		if err := x.step(ctx, name); err != nil {
			x.opts.Logger.ErrorContext(ctx, "move run on", "run", name, "err", err)
		}
	}
}

// prune deletes the finished Runs past their retention at now, and then what
// the store no longer has to keep: a blob that only such a Run referred to
// starts its grace period first.
func (x *Executor) prune(ctx context.Context, now time.Time) error {
	if err := x.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		_, err := PruneRuns(ctx, tx, now)
		return err
	}); err != nil {
		return err
	}
	return x.opts.Store.Prune(ctx)
}

// see records where the Run c stands. One that stands elsewhere than before is looked
// at again at once, as is what waited for one that ended: its outcome to be written,
// its parent, and the Runs that want its lease.
func (x *Executor) see(c Created, now time.Time) {
	name := c.Record.Object.Metadata.Name
	x.mu.Lock()
	defer x.mu.Unlock()
	if c.Status.Phase.Final() {
		delete(x.active, name)
		delete(x.notBefore, name)
		x.opts.Invoker.forgetMasker(name)
		x.opts.Invoker.passwords.forget(name)
		if c.Unsettled() {
			x.unsettled[name] = ""
		} else if c.changedOutputs() {
			x.unsettled[name] = c.Spec.ParentRun
		}
		x.wakeUp()
		return
	}
	prev := x.active[name]
	x.active[name] = StateOf(c.Status)
	if x.active[name] != prev {
		x.wakeUp()
	}
	// A Run on a Composition that runs again touches no tool, as its child
	// Runs are found again: it needs no backoff. Nor does a Run whose
	// plugin asked for an Input that was just answered.
	answered := prev.Phase == kinds.PhaseAwaitingInput && prev.Awaiting == AwaitingRequest
	waiting := x.active[name].Condition == WaitingForChildren
	if c.Status.Phase == kinds.PhaseRunning && c.Status.Attempt > 1 && !c.Status.Composition && !answered && !waiting && x.notBefore[name].IsZero() {
		x.notBefore[name] = now.Add(x.opts.Backoff(c.Status.Attempt))
	}
}

// waits reports whether the Run named name is being invoked, or waits for
// a backoff at now.
func (x *Executor) waits(name string, now time.Time) bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.inflight[name] || now.Before(x.notBefore[name])
}

func (x *Executor) step(ctx context.Context, name string) error {
	now := x.opts.Now()
	if orphan, err := x.orphaned(ctx, name); err != nil || orphan {
		if orphan {
			x.cancelAll(ctx, []string{name})
		}
		return err
	}
	draining, left := x.Draining(), false
	waits := x.waits(name, now)
	x.mu.Lock()
	skip := x.left[name] || x.inflight[name]
	x.mu.Unlock()
	if skip || waits && !draining {
		return nil
	}
	var c Created
	if err := x.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		var err error
		if c, err = Get(ctx, tx, name); err == nil && draining {
			left, err = nothingWaits(ctx, tx, c)
		}
		return err
	}); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			x.mu.Lock()
			delete(x.active, name)
			x.mu.Unlock()
			return nil
		}
		return err
	}
	x.see(c, now)
	if left {
		return nil
	}
	s := StateOf(c.Status)
	if waits {
		if s.Phase == kinds.PhasePending {
			// Its plugin waits for a backoff, which may take minutes: the next kernel's.
			return x.leave(ctx, c)
		}
		return nil
	}
	var err error
	switch {
	case s.Phase == kinds.PhasePending && s.Condition == WaitingForRefs:
		err = x.refs(ctx, name)
	case s.Phase == kinds.PhasePending && s.Condition == "":
		err = x.judgeUntilDrain(ctx, name, draining)
	case s.Phase == kinds.PhasePending && s.Condition == WaitingForLock:
		err = x.start(ctx, name)
	case s.Phase == kinds.PhaseRunning && c.Status.Composition:
		var rests bool
		if rests, err = x.compose(ctx, name); rests && x.Draining() {
			// Its next try may be hours away: the next kernel makes it.
			err = x.leave(ctx, c)
		}
	case s.Phase == kinds.PhaseRunning && s.Condition == WaitingForChildren:
		err = x.resume(ctx, name)
	case s.Phase == kinds.PhaseAwaitingInput && s.Awaiting == AwaitingRequest && c.Status.Orchestrator:
		err = x.bound(ctx, name)
	case isResolveChild(c):
		// The secret/resolve that made it invokes it; nothing else does.
		return nil
	case s.Phase == kinds.PhaseRunning:
		x.invoke(ctx, name)
		return nil
	default:
		return nil
	}
	if errors.Is(err, plugin.ErrReplaced) {
		err = x.leave(ctx, c)
	}
	if errors.Is(err, ErrWorkspaceNotLoaded) {
		err = x.markNotLoaded(ctx, name, err)
	}
	return errors.Join(err, x.refresh(ctx, name))
}

// leave leaves c, and the Runs that wait for it, to the next kernel, which
// plugin.ErrReplaced makes this one stop for.
func (x *Executor) leave(ctx context.Context, c Created) error {
	for {
		x.mu.Lock()
		x.left[c.Record.Object.Metadata.Name] = true
		x.mu.Unlock()
		if c.Spec.ParentRun == "" {
			return nil
		}
		if err := x.opts.Store.Tx(ctx, func(tx *store.Tx) (err error) {
			c, err = Get(ctx, tx, c.Spec.ParentRun)
			return err
		}); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil
			}
			return err
		}
	}
}

// nothingWaits reports whether neither c nor a Run it descends from is Running, so
// that a kernel that is asked to stop does not wait for c.
func nothingWaits(ctx context.Context, tx *store.Tx, c Created) (bool, error) {
	for !StateOf(c.Status).running() {
		if c.Spec.ParentRun == "" {
			return true, nil
		}
		parent, err := Get(ctx, tx, c.Spec.ParentRun)
		if errors.Is(err, store.ErrNotFound) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		c = parent
	}
	return false, nil
}

// markNotLoaded gives the Pending Run named name the condition
// ConditionWorkspaceNotLoaded, which says why it waits, unless it has it.
// Its next transition removes it.
func (x *Executor) markNotLoaded(ctx context.Context, name string, why error) error {
	return x.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		c, err := Get(ctx, tx, name)
		if err != nil {
			return err
		}
		if c.Status.Phase != kinds.PhasePending || hasCondition(c.Status, ConditionWorkspaceNotLoaded) {
			return nil
		}
		m, err := toMap(object.Condition{
			Type: ConditionWorkspaceNotLoaded, Status: object.ConditionTrue, Reason: ConditionWorkspaceNotLoaded,
			Message: why.Error(), LastTransitionTime: x.opts.Now().UTC(),
		})
		if err != nil {
			return err
		}
		c.Status.Conditions = append(slices.Clone(c.Status.Conditions), m)
		return c.Save(ctx, tx)
	})
}

// refresh records where the Run named name stands in the store.
func (x *Executor) refresh(ctx context.Context, name string) error {
	return x.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		c, err := Get(ctx, tx, name)
		if err != nil {
			return err
		}
		x.see(c, x.opts.Now())
		return nil
	})
}

// view is a Run with what judging it and checking its digest need.
type view struct {
	env Env
	rec store.Record
	res *render.Result
	// target is rec as Policy judges it.
	target  policy.Target
	digest  string
	subject Subject
	// changed explains why the digest of the Run cannot be computed again
	// or differs, when it does.
	changed string
	// sealer keeps the sensitive inputs of the child Runs that the Run makes, or is nil.
	sealer *secret.Sealer
}

// look reads the target of c and computes the digest of c again.
func (x *Executor) look(ctx context.Context, tx *store.Tx, c Created) (view, error) {
	env, err := x.opts.Env(ctx, tx)
	x.mu.Lock()
	x.notLoaded = errors.Is(err, ErrWorkspaceNotLoaded)
	x.mu.Unlock()
	if err != nil {
		return view{}, err
	}
	return lookIn(ctx, tx, env, c)
}

// lookIn is look in env.
func lookIn(ctx context.Context, tx *store.Tx, env Env, c Created) (view, error) {
	_, _, root, err := nodePath(ctx, tx, env, c)
	if err != nil {
		return view{}, err
	}
	if parent := c.Record.Object.Metadata.Labels[LabelParentRun]; parent != "" {
		p, err := Get(ctx, tx, parent)
		if err != nil {
			return view{}, err
		}
		id, _ := stepOf(c.Spec)
		if env, err = env.ofStep(ctx, tx, p, id, false); err != nil {
			return view{}, err
		}
	}
	env = env.on(root.Spec.Target.UID)
	v := view{env: env}
	ref := c.Spec.Target
	rec, err := tx.Get(ctx, object.Key{APIVersion: ref.APIVersion, Kind: ref.Kind, Namespace: object.DefaultNamespace, Name: ref.Name})
	switch {
	case errors.Is(err, store.ErrNotFound) || (err == nil && rec.Object.Metadata.UID != ref.UID):
		v.changed = fmt.Sprintf("%s %s is gone", ref.Kind, ref.Name)
		return v, nil
	case err != nil:
		return view{}, fmt.Errorf("read target of run %s: %w", c.Record.Object.Metadata.Name, err)
	}
	v.rec = rec
	res, err := env.renderOf(c, root)(ctx, rec)
	if err != nil {
		v.changed = fmt.Sprintf("%s %s does not render: %v", ref.Kind, ref.Name, err)
		return v, nil
	}
	v.res = res
	if v.target, err = policyTarget(ctx, tx, env, rec, res); err != nil {
		return view{}, err
	}
	if v.subject, err = SubjectOf(rec, res, c.Spec.Action, c.Spec.Inputs, c.Spec.FromScope, env.Policies.Digest()); err != nil {
		v.changed = err.Error()
		return v, nil
	}
	v.subject.CallerDir = c.Spec.CallerDir
	if isStep(c) && isComposedChild(c) {
		// What the action of the target leaves open is as the kind with the step said when
		// it made c.
		v.subject.Traits = v.subject.Traits.Filled(c.Status.Traits)
	}
	if v.digest, err = v.subject.Digest(); err != nil {
		return view{}, err
	}
	if v.digest != c.Status.Digest {
		v.changed = "what the Run was judged by changed"
	}
	return v, nil
}

// stale makes c Stale for v.changed, with its Pending Inputs.
func stale(ctx context.Context, tx *store.Tx, c *Created, v view, now time.Time) error {
	if v.digest != "" {
		_, err := CheckDigest(ctx, tx, c, v.digest, now)
		return err
	}
	if err := c.Advance(DigestChanged, "", v.changed, now); err != nil {
		return err
	}
	if err := staleInputs(ctx, tx, c.Record.Object.Metadata.Name); err != nil {
		return err
	}
	return c.Save(ctx, tx)
}

// judgeUntilDrain is judge, which the call of Drain ends: a plugin may take
// minutes to say what a Run would do. The Run then stays as it is, and is judged
// again by the next kernel, or by this one when a Run that is Running waits for it.
// That is so when draining is set, as Drain was called before the Executor looked
// whether one does.
func (x *Executor) judgeUntilDrain(ctx context.Context, name string, draining bool) error {
	if draining {
		return x.judge(ctx, name)
	}
	jctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-x.drain:
			cancel()
		case <-jctx.Done():
		}
	}()
	err := x.judge(jctx, name)
	if jctx.Err() != nil && ctx.Err() == nil && !errors.Is(err, plugin.ErrReplaced) {
		return nil
	}
	return err
}

// judge judges the Pending Run named name by Policy once. An approval of
// an action with a dry run is about the plan the plugin gives for it;
// asking for that plan happens outside a transaction, and the Run is then
// judged again against what it sees then.
func (x *Executor) judge(ctx context.Context, name string) error {
	if err := x.learnCalls(ctx, name); err != nil {
		return err
	}
	var needDiff bool
	err := x.withPlugin(ctx, func(check func(Created) error, unstarted error) error {
		err := x.opts.Store.Tx(ctx, func(tx *store.Tx) error {
			var err error
			if needDiff, err = x.judgeIn(ctx, tx, name, nil, false); err != nil || needDiff {
				return err
			}
			// Judged by a kernel of one up1x, it would be Stale for that of another.
			c, err := Get(ctx, tx, name)
			if err != nil || StateOf(c.Status).Condition != WaitingForLock {
				return err
			}
			return check(c)
		})
		if err != nil || unstarted == nil {
			return err
		}
		return x.startChecked(ctx, name, check, unstarted)
	})
	if err != nil || !needDiff {
		return err
	}
	plan, planErr := x.opts.Invoker.Plan(ctx, name)
	if be, ok := errors.AsType[*plugin.BackoffError](planErr); ok {
		x.mu.Lock()
		x.notBefore[name] = be.Until
		x.mu.Unlock()
		return nil
	}
	if errors.Is(planErr, plugin.ErrReplaced) {
		return planErr // The next kernel judges it.
	}
	return x.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		if planErr != nil {
			return x.failDiff(ctx, tx, name, planErr)
		}
		// The content of the plan is kept for the Run before the Input
		// binds its digest; it goes when the Run ends. A Run that moved on
		// while the plugin planned, such as one cancelled, is not judged
		// again, so nothing of its plan is kept.
		c, err := Get(ctx, tx, name)
		if err != nil {
			return err
		}
		if s := StateOf(c.Status); s.Phase != kinds.PhasePending || s.Condition != "" {
			return nil
		}
		if err := plan.Keep(ctx, tx, false); err != nil {
			return err
		}
		_, err = x.judgeIn(ctx, tx, name, plan.Doc, true)
		return err
	})
}

// judgeIn judges the Run named name within tx. With withDiff, plan is the
// diff of its approval; without, a Run whose approval needs one is left
// as it is, and judgeIn reports that it does.
func (x *Executor) judgeIn(ctx context.Context, tx *store.Tx, name string, plan map[string]any, withDiff bool) (bool, error) {
	now := x.opts.Now()
	c, err := Get(ctx, tx, name)
	if err != nil {
		return false, err
	}
	if s := StateOf(c.Status); s.Phase != kinds.PhasePending || s.Condition != "" {
		return false, nil
	}
	v, err := x.look(ctx, tx, c)
	if err != nil {
		return false, err
	}
	if v.changed != "" {
		return false, stale(ctx, tx, &c, v, now)
	}
	if msg := notSupported(c, v.res.Kind); msg != "" {
		if err := c.Advance(NotSupported, "", msg, now); err != nil {
			return false, err
		}
		return false, c.Save(ctx, tx)
	}
	if msg := noCallerDir(c, v.res); msg != "" {
		if err := c.Advance(PlanFailed, "", msg, now); err != nil {
			return false, err
		}
		c.Status.Error.Code, c.Status.Error.Reason = CodeInvalidInput, ReasonNoCallerDir
		return false, c.Save(ctx, tx)
	}
	// A Run that raises its privileges asks for the password with its
	// approvals, unless the kernel has one for it.
	if c.password, err = x.opts.Invoker.needPassword(ctx, tx, c, v); err != nil {
		return false, err
	}
	if c.Status.Composition && c.Status.Orchestrator {
		// Who wrote its steps counts as it is judged, not as it starts or makes one.
		if c.Status.Judged, err = judgedAs(ctx, tx, c, v); err != nil {
			return false, err
		}
	}
	switch {
	case isComposedChild(c):
		return false, x.inherit(ctx, tx, &c, v, now)
	case c.Status.Composition && !c.Status.Orchestrator:
		return false, x.judgeTree(ctx, tx, &c, v, now)
	default:
	}
	pd, err := x.evaluate(ctx, tx, c, v)
	if err != nil {
		if _, ok := errors.AsType[*policy.Error](err); !ok {
			return false, err
		}
	}
	needsDiff := !c.Spec.DryRun && c.Status.Traits.DryRun != nil && *c.Status.Traits.DryRun
	switch {
	case pd.Denied || len(pd.Obligations) == 0:
	case needsDiff && !withDiff:
		return true, nil
	case !needsDiff:
		if plan, err = Summary(c, v.res.Spec, c.Status.Traits, v.subject.Refs, previewNote(v.res.Kind)); err != nil {
			return false, err
		}
	default:
	}
	_, err = Judge(ctx, tx, &c, pd, plan, now)
	return false, err
}

// evaluate judges the Run c, whose target v holds, by Policy.
func (x *Executor) evaluate(ctx context.Context, tx *store.Tx, c Created, v view) (policy.Decision, error) {
	s, err := policy.SubjectOf(v.target, c.Spec.Action, c.Spec.Implements)
	if err != nil {
		return policy.Decision{}, err
	}
	req, err := requestOf(ctx, tx, c, v.env)
	if err != nil {
		return policy.Decision{}, err
	}
	return v.env.Policies.Evaluate(s, req)
}

// notSupported returns why the kernel cannot run c on an object of kind k
// yet, or an empty message.
func notSupported(c Created, k *catalog.Kind) string {
	if k.Spec == nil || (k.Spec.Owner.Plugin == "" && k.Composition() == nil) {
		return fmt.Sprintf("running %s of %s, which no plugin runs, is not supported yet", c.Spec.Action, k.Name())
	}
	return ""
}

// previewNote returns the note of a summary of intent for an object of the kind k.
func previewNote(k *catalog.Kind) string {
	if k.Spec == nil || k.Spec.Owner.Plugin == "" {
		return ""
	}
	return NoPreview
}

// failDiff fails the Run named name, Pending, whose plugin did not give the
// diff of its approval: no Input is made.
func (x *Executor) failDiff(ctx context.Context, tx *store.Tx, name string, planErr error) error {
	now := x.opts.Now()
	c, err := Get(ctx, tx, name)
	if err != nil {
		return err
	}
	if s := StateOf(c.Status); s.Phase != kinds.PhasePending || s.Condition != "" {
		return nil
	}
	code, reason, msg := 0, ReasonPluginError, "the plugin gave no diff for the approval: "+planErr.Error()
	if e, ok := errors.AsType[*jsonrpc.Error](planErr); ok {
		code = int(e.Code)
		if e.Data != nil && e.Data.Reason != "" {
			reason = cutText(e.Data.Reason)
		}
	}
	if e, ok := errors.AsType[*Error](planErr); ok {
		code, reason = e.Code, e.Reason
	}
	if se, ok := errors.AsType[*StartError](planErr); ok {
		var why string
		if reason, why = se.failure(); reason == ReasonPrivilegeDropFailed {
			msg = why
		}
	}
	if err := c.Advance(PlanFailed, "", msg, now); err != nil {
		return err
	}
	c.Status.Error.Code, c.Status.Error.Reason = code, reason
	return c.Save(ctx, tx)
}

// withPlugin runs write, which lets the Run named name go on, after the plugin of the
// Run has started when only that tells whether it is of the same up1x as the kernel:
// write gets a function that says so, whose error it returns to store nothing. When
// the plugin is of another one, the Run stays as it is and the error is
// plugin.ErrReplaced. When it waits for a backoff, so does the Run, as it is. When it does
// not start, write gets why, to fail the Run without another start.
func (x *Executor) withPlugin(ctx context.Context, write func(check func(Created) error, unstarted error) error) error {
	var c Created
	err := write(func(cur Created) error {
		if x.opts.Invoker.unchecked(cur) {
			c = cur
			return errUnchecked
		}
		return nil
	}, nil)
	if !errors.Is(err, errUnchecked) {
		return err
	}
	unstarted := x.opts.Invoker.startPlugin(ctx, c)
	if errors.Is(unstarted, plugin.ErrReplaced) {
		return unstarted
	}
	if ctx.Err() != nil {
		return nil
	}
	if be, ok := errors.AsType[*plugin.BackoffError](unstarted); ok {
		x.mu.Lock()
		x.notBefore[c.Record.Object.Metadata.Name] = be.Until
		x.mu.Unlock()
		return nil
	}
	return write(func(Created) error { return nil }, unstarted)
}

// start takes the lease of the Run named name, which waits for it, checks
// its digest again, and starts it.
func (x *Executor) start(ctx context.Context, name string) error {
	return x.withPlugin(ctx, func(check func(Created) error, unstarted error) error {
		return x.startChecked(ctx, name, check, unstarted)
	})
}

// startChecked is start, unless check refuses once the Run has its lease. With
// unstarted, why its plugin did not start just now, the Run fails for that.
func (x *Executor) startChecked(ctx context.Context, name string, check func(Created) error, unstarted error) error {
	now := x.opts.Now()
	started := false
	err := x.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		c, err := Get(ctx, tx, name)
		if err != nil {
			return err
		}
		if s := StateOf(c.Status); s.Phase != kinds.PhasePending || s.Condition != WaitingForLock {
			return nil
		}
		v, ok, err := x.startable(ctx, tx, &c, now)
		if err != nil || !ok {
			return err
		}
		lease, ok, err := x.take(ctx, tx, &c, v.res.Kind, now)
		if err != nil || !ok {
			return err
		}
		if err := check(c); err != nil {
			return err
		}
		if c.deletes() {
			if err := markDeleting(ctx, tx, v.rec, now); err != nil {
				return err
			}
		}
		if c.Status.Composition && !c.Status.Orchestrator && needsJudged(v.res.Steps(c.Spec.Action)) {
			if c.Status.Judged, err = judgedAs(ctx, tx, c, v); err != nil {
				return err
			}
		}
		if err := Begin(ctx, tx, &c, lease, now); err != nil {
			return err
		}
		// A Run on a Composition is not invoked: it makes its first child Run at the next
		// look.
		started = !c.Status.Composition
		x.see(c, now)
		return nil
	})
	if err != nil || !started {
		return err
	}
	return x.first(ctx, name, unstarted)
}

// deletes reports whether c deletes its target.
func (c Created) deletes() bool {
	return c.Lifecycle() == LifecycleDelete && !c.Spec.DryRun
}

// startable returns the view of c, which waits for its lease, and true while c may still
// run by the decision about it. Else it writes c as it ends then.
func (x *Executor) startable(ctx context.Context, tx *store.Tx, c *Created, now time.Time) (view, bool, error) {
	v, err := x.look(ctx, tx, *c)
	if err != nil {
		return view{}, false, err
	}
	if v.changed != "" {
		return view{}, false, stale(ctx, tx, c, v, now)
	}
	if stop, err := inheritedChanged(ctx, tx, c, v, now); err != nil || stop {
		return view{}, false, err
	}
	if marked, _ := v.rec.Object.Status[StatusDeletionRequested].(string); c.deletes() && marked != c.Record.Object.Metadata.Name && !isComposedChild(*c) {
		return view{}, false, redeclared(ctx, tx, c, now)
	}
	return v, true, nil
}

// first invokes the Run named name, which just started, or fails it for unstarted.
func (x *Executor) first(ctx context.Context, name string, unstarted error) error {
	if se, ok := errors.AsType[*StartError](unstarted); ok {
		_, err := x.failStart(ctx, name, se)
		return err
	}
	x.invoke(ctx, name)
	return nil
}

// redeclared makes the delete c Stale: its object is declared again.
func redeclared(ctx context.Context, tx *store.Tx, c *Created, now time.Time) error {
	if err := c.Advance(Redeclared, LifecycleDelete, "the object is declared again", now); err != nil {
		return err
	}
	return c.Save(ctx, tx)
}

// take takes the lease that c needs on its target, of kind k, if any, and
// reports whether c may start. A Run that may not start yet, or never, is
// written as it is then.
func (x *Executor) take(ctx context.Context, tx *store.Tx, c *Created, k *catalog.Kind, now time.Time) (*store.Lease, bool, error) {
	key, check := leaseOf(*c, k)
	switch {
	case key != "":
		l, err := tx.Acquire(ctx, key, HolderPrefix+c.Record.Object.Metadata.Name, 0)
		if le, ok := errors.AsType[*store.LockedError](err); ok {
			return nil, false, x.locked(ctx, tx, c, le.Holder, now)
		}
		if err != nil {
			return nil, false, err
		}
		return &l, true, nil
	case check:
		busy, by, err := lifecycleHeld(ctx, tx, *c, k)
		if err != nil || !busy {
			return nil, err == nil, err
		}
		msg := fmt.Sprintf("%s %s is held by the %s Run %s", c.Spec.Target.Kind, c.Spec.Target.Name, by.Spec.Action, by.Record.Object.Metadata.Name)
		if err := c.Advance(LockTimeout, "", msg, now); err != nil {
			return nil, false, err
		}
		return nil, false, c.Save(ctx, tx)
	default:
		return nil, true, nil
	}
}

// locked fails c once it has waited for its lease, held by holder, for
// longer than the Executor waits. Until then c says whom it waits for.
func (x *Executor) locked(ctx context.Context, tx *store.Tx, c *Created, holder string, now time.Time) error {
	ancestor, err := heldByAncestor(ctx, tx, *c, holder)
	if err != nil {
		return err
	}
	if ancestor != "" {
		// The ancestor waits for this Run, so waiting would never end.
		msg := fmt.Sprintf("the lease on %s %s is held by Run %s, which this Run descends from", c.Spec.Target.Kind, c.Spec.Target.Name, ancestor)
		if err := c.Advance(HeldByAncestor, "", msg, now); err != nil {
			return err
		}
		return c.Save(ctx, tx)
	}
	since := conditionTime(c.Status, WaitingForLock)
	if !since.IsZero() && since.Before(x.began) {
		// No kernel let it start while the last one stopped, nor since.
		since = x.began
	}
	if since.IsZero() || now.Sub(since) < x.opts.LockWait {
		return sayHolder(ctx, tx, c, holder)
	}
	msg := fmt.Sprintf("waited %s for the lease on %s %s, held by %s", x.opts.LockWait, c.Spec.Target.Kind, c.Spec.Target.Name, holder)
	if err := c.Advance(LockTimeout, "", msg, now); err != nil {
		return err
	}
	return c.Save(ctx, tx)
}

// sayHolder writes into the condition of c, which waits for its lease, that holder has it.
// It writes only when that is another one than before, as c is looked at again whenever
// something else moves.
func sayHolder(ctx context.Context, tx *store.Tx, c *Created, holder string) error {
	waits := "waits for " + holder + ", "
	if strings.HasPrefix(ConditionMessage(c.Status, WaitingForLock), waits) {
		return nil
	}
	what := "which runs on the same object"
	if name, ok := strings.CutPrefix(holder, HolderPrefix); ok {
		by, err := Get(ctx, tx, name)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if t := by.Spec.Target; err == nil && t.UID != c.Spec.Target.UID {
			what = fmt.Sprintf("which runs on %s/%s, and this action runs on one %s at a time", t.Kind, t.Name, t.Kind)
		}
	}
	c.Status.Conditions = slices.Clone(c.Status.Conditions)
	for i, cond := range c.Status.Conditions {
		if m, _ := cond.(map[string]any); m["type"] == WaitingForLock {
			m = maps.Clone(m)
			m["message"] = waits + what
			c.Status.Conditions[i] = m
		}
	}
	return c.Save(ctx, tx)
}

// heldByAncestor returns the name of the Run that c descends from, through
// its parents, which holder, the holder of a lease, names, or "".
func heldByAncestor(ctx context.Context, tx *store.Tx, c Created, holder string) (string, error) {
	name, ok := strings.CutPrefix(holder, HolderPrefix)
	if !ok {
		return "", nil
	}
	for parent := c.Spec.ParentRun; parent != ""; {
		if parent == name {
			return name, nil
		}
		p, err := Get(ctx, tx, parent)
		if errors.Is(err, store.ErrNotFound) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		parent = p.Spec.ParentRun
	}
	return "", nil
}

// leaseOf returns the key of the lease that c takes on an object of kind
// k, or an empty key for a Run that takes none, and then whether it must
// not run while a Run of the lifecycle of the object holds it.
//
// A step of the lifecycle always takes the lease on its object. Another
// Run that writes takes the one its concurrency names: on the object, on
// the kind, or none. A dry run and a Run that only reads take none.
func leaseOf(c Created, k *catalog.Kind) (store.LeaseKey, bool) {
	if c.Spec.DryRun {
		return "", false
	}
	if isLifecycle(c.Spec.Action, k) {
		return store.ObjectKey(c.Spec.Target.UID), false
	}
	if c.Status.Traits.Complete().Effect != kinds.EffectWrite {
		return "", false
	}
	conc := kinds.ConcurrencyObject
	if a := k.Action(c.Spec.Action); a != nil {
		conc = a.ConcurrencyOrDefault()
	}
	switch conc {
	case kinds.ConcurrencyKind:
		return store.KindKey(k.Group, k.Names.Kind), false
	case kinds.ConcurrencyNone:
		return "", true
	default:
		return store.ObjectKey(c.Spec.Target.UID), false
	}
}

func isLifecycle(action string, k *catalog.Kind) bool {
	lc := k.Lifecycle()
	return action != "" && (action == lc.Converge || action == lc.Delete || action == lc.Adopt)
}

// lifecycleHeld reports whether a Run of the lifecycle of the target of c,
// of kind k, holds the lease on it, and which.
func lifecycleHeld(ctx context.Context, tx *store.Tx, c Created, k *catalog.Kind) (bool, Created, error) {
	l, ok, err := tx.Lease(ctx, store.ObjectKey(c.Spec.Target.UID))
	if err != nil || !ok {
		return false, Created{}, err
	}
	name, isRun := strings.CutPrefix(l.Holder, HolderPrefix)
	if !isRun {
		return false, Created{}, nil
	}
	by, err := Get(ctx, tx, name)
	if errors.Is(err, store.ErrNotFound) {
		return false, Created{}, nil
	}
	if err != nil {
		return false, Created{}, err
	}
	return isLifecycle(by.Spec.Action, k), by, nil
}

// conditionTime returns when the condition typ of st was set, or zero.
func conditionTime(st kinds.RunStatus, typ string) time.Time {
	for _, c := range st.Conditions {
		m, _ := c.(map[string]any)
		if m["type"] != typ {
			continue
		}
		s, _ := m["lastTransitionTime"].(string)
		t, err := time.Parse(time.RFC3339Nano, s)
		if err == nil {
			return t
		}
	}
	return time.Time{}
}

// invoke invokes the Running Run named name in the background, unless it
// is being invoked already.
func (x *Executor) invoke(ctx context.Context, name string) {
	x.mu.Lock()
	if x.inflight[name] {
		x.mu.Unlock()
		return
	}
	x.inflight[name] = true
	delete(x.notBefore, name)
	x.mu.Unlock()
	x.invokes.Go(func() {
		defer func() {
			x.mu.Lock()
			delete(x.inflight, name)
			x.mu.Unlock()
			x.Submit(name)
		}()
		c, err := x.opts.Invoker.Invoke(ctx, name)
		x.mu.Lock()
		x.notLoaded = errors.Is(err, ErrWorkspaceNotLoaded)
		x.mu.Unlock()
		now := x.opts.Now()
		if se, ok := errors.AsType[*StartError](err); ok {
			if be, ok := errors.AsType[*plugin.BackoffError](se); ok {
				x.mu.Lock()
				x.notBefore[name] = be.Until
				x.mu.Unlock()
				return
			}
			c, err = x.failStart(ctx, name, se)
			if err == nil && errors.Is(se, plugin.ErrReplaced) && !c.Status.Phase.Final() {
				err = x.leave(ctx, c)
			}
		}
		if err != nil {
			if ctx.Err() == nil {
				x.opts.Logger.ErrorContext(ctx, "invoke run", "run", name, "err", err)
				x.mu.Lock()
				x.notBefore[name] = now.Add(x.opts.Tick)
				x.mu.Unlock()
			}
			return
		}
		x.see(c, now)
	})
}

// failStart fails the Running Run named name, whose plugin could not be
// started, or makes it Stale when it is not what it was judged as any more. For
// plugin.ErrReplaced, an orchestrator waits for the next kernel to go on with it, and
// any other Run becomes Stale. It returns the Run as written.
func (x *Executor) failStart(ctx context.Context, name string, se *StartError) (c Created, err error) {
	err = x.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		if c, err = Get(ctx, tx, name); err != nil || c.Status.Phase != kinds.PhaseRunning {
			return err
		}
		changed := ""
		if ce, ok := errors.AsType[*changedError](se); ok {
			changed = ce.why
		} else if errors.Is(se, plugin.ErrReplaced) {
			if c.Status.Orchestrator {
				return waitForNext(ctx, tx, &c, x.opts.Now())
			}
			changed = "up1x was updated"
		}
		if changed != "" {
			why := "nothing was invoked: " + changed + " before the plugin was asked"
			if c.Status.Attempt > 1 {
				why = fmt.Sprintf("it was not invoked again after attempt %d: %s", c.Status.Attempt-1, changed)
			} else if c.Status.Invoked {
				why = "it was not invoked again: " + changed
			}
			return staleContext(ctx, tx, &c, why, x.opts.Now())
		}
		reason, msg := se.failure()
		if err := c.Advance(Failed, "", msg, x.opts.Now()); err != nil {
			return err
		}
		c.Status.Error.Reason = reason
		return c.Save(ctx, tx)
	})
	return c, err
}

// Cancel cancels the Run named name. A Run that is Pending, AwaitingInput,
// or Running between attempts becomes Cancelled, and its Inputs can no
// longer be answered; a plugin that plans it for its approval is asked to stop,
// and what it plans is dropped. A Run being invoked is asked to stop, and ends
// Cancelled, or Unknown when its plugin had to be killed. A Run of which a step
// ran stays Running until that has stopped and its finally steps ran; cancelled
// again, it is Cancelled at once. A Run that has
// ended is not changed: that is a conflict. Cancel returns the Run as it
// stands afterwards.
func (x *Executor) Cancel(ctx context.Context, name string) (Created, error) {
	return x.cancel(ctx, name, cancelAsked)
}

// cancelBy is who cancels a Run, which matters for one that lets its finally steps run.
type cancelBy int

const (
	// cancelAsked is a caller: a second time ends the Run at once.
	cancelAsked cancelBy = iota
	// cancelFollows is the kernel, for a Run above it that was cancelled or ended. It may do so
	// again and again, so a Run that was cancelled already is left as it is.
	cancelFollows
	// cancelAtOnce is the kernel too, for a Run above it that was cancelled a second time: the Run
	// ends at once.
	cancelAtOnce
)

// cancel is Cancel by who.
func (x *Executor) cancel(ctx context.Context, name string, who cancelBy) (Created, error) {
	var c Created
	var children []string
	below, stopping := cancelFollows, false
	err := x.opts.Invoker.Stop(ctx, name, func(tx *store.Tx, attempt int) error {
		var err error
		if c, err = Get(ctx, tx, name); err != nil {
			return err
		}
		if c.Status.Phase.Final() {
			return errorf(CodeConflict, ReasonFinished, "run %s is %s already", name, c.Status.Phase)
		}
		// An invoke whose outcome is written, which is about to end, leaves the Run
		// at its next attempt, or waiting.
		if s := StateOf(c.Status); s.Phase == kinds.PhaseRunning && s.Condition != WaitingForChildren && attempt == c.Status.Attempt {
			return nil
		}
		children = waitedFor(c)
		ran, open, err := stepRuns(ctx, tx, c)
		switch {
		case err != nil:
			return err
		case ran && who == cancelFollows && c.Status.Cancelling:
			return nil
		case ran && who != cancelAtOnce && !c.Status.Cancelling:
			if err := staleInputs(ctx, tx, name); err != nil {
				return err
			}
			if err := c.unask(x.opts.Now()); err != nil {
				return err
			}
			c.Status.Cancelling, stopping = true, true
			return c.Save(ctx, tx)
		case ran:
			children, below = open, cancelAtOnce
		default:
		}
		if err := c.Advance(Cancel, "", "cancelled", x.opts.Now()); err != nil {
			if _, ok := errors.AsType[*TransitionError](err); ok {
				return errorf(CodeConflict, ReasonNotCancellable, "run %s is %s; cancel it once its outcome is resolved", name, c.Status.Phase)
			}
			return err
		}
		if err := staleInputs(ctx, tx, name); err != nil {
			return err
		}
		return c.Save(ctx, tx)
	})
	if err != nil {
		return c, err
	}
	x.see(c, x.opts.Now())
	if stopping {
		// The Executor looks at the Run too, but may be busy with another one. It also
		// meets again whatever goes wrong here.
		x.Submit(name)
		_, _ = x.compose(ctx, name)
		return c, nil
	}
	// An orchestrator that waited takes the Runs it waited for with it.
	x.cancelEach(ctx, children, below)
	return c, nil
}

// Recheck computes again the digest of every Run that has been judged but
// not invoked yet, and makes those whose digest changed Stale. The kernel
// calls it after anything that may change digests: an apply, a render, a
// change of the Policies, an upgrade of a plugin.
func (x *Executor) Recheck(ctx context.Context) error {
	x.mu.Lock()
	var names []string
	for name := range x.active {
		if !x.inflight[name] {
			names = append(names, name)
		}
	}
	x.mu.Unlock()
	slices.Sort(names)
	var errs []error
	for _, name := range names {
		err := x.opts.Store.Tx(ctx, func(tx *store.Tx) error {
			now := x.opts.Now()
			c, err := Get(ctx, tx, name)
			if err != nil {
				return err
			}
			// A Run whose plugin asked for an Input is invoked again once
			// it is answered: what it was judged by must not change
			// meanwhile either.
			st := StateOf(c.Status)
			if !judgedNotInvoked(st) && (st.Phase != kinds.PhaseAwaitingInput || (st.Awaiting != AwaitingRequest && st.Awaiting != AwaitingPassword)) {
				return nil
			}
			v, err := x.look(ctx, tx, c)
			if err != nil || v.changed == "" {
				return err
			}
			if err := endChanged(ctx, tx, &c, v, now); err != nil {
				return err
			}
			x.see(c, now)
			return nil
		})
		if err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// endChanged makes the Run c Stale, as what it was judged by changed, which v tells, after its
// finally if that is to run.
func endChanged(ctx context.Context, tx *store.Tx, c *Created, v view, now time.Time) error {
	stops, err := stopSteps(ctx, tx, c, DigestChanged, v.changed, now)
	if err != nil {
		return err
	}
	if !stops {
		return stale(ctx, tx, c, v, now)
	}
	if err := staleInputs(ctx, tx, c.Record.Object.Metadata.Name); err != nil {
		return err
	}
	return c.Save(ctx, tx)
}

// judgedNotInvoked reports whether a Run in state s has been judged and
// waits for its Inputs or its lease.
func judgedNotInvoked(s State) bool {
	return (s.Phase == kinds.PhasePending && s.Condition == WaitingForLock) ||
		(s.Phase == kinds.PhaseAwaitingInput && s.Awaiting == AwaitingObligations)
}

// settle writes the outcome of the Run named name, which has ended, into
// its target, once, and takes up the Runs that this made.
func (x *Executor) settle(ctx context.Context, name string) error {
	var made []string
	waits := false
	err := x.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		c, err := Get(ctx, tx, name)
		if err != nil || !c.Unsettled() && !c.changedOutputs() {
			return err
		}
		if c.changedOutputs() {
			if waits, err = settlesLater(ctx, tx, c); err != nil || waits {
				return err
			}
		}
		tx.MadeBy(name)
		if x.opts.Settle != nil {
			if made, err = x.opts.Settle(ctx, tx, c); err != nil {
				return err
			}
		}
		rec := c.Record
		rec.Object.Metadata.Labels = maps.Clone(rec.Object.Metadata.Labels)
		delete(rec.Object.Metadata.Labels, LabelSettle)
		_, err = tx.Update(ctx, rec, nil)
		return err
	})
	if waits || err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	x.mu.Lock()
	delete(x.unsettled, name)
	x.mu.Unlock()
	for _, m := range made {
		x.Submit(m)
	}
	return nil
}

// refs moves on the Run named name, which waits for the objects around its
// target, once they are ready, or fails it when they will not be. A
// converge that goes on is judged with the outputs that its target reads
// now, as it has not been judged yet.
func (x *Executor) refs(ctx context.Context, name string) error {
	return x.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		now := x.opts.Now()
		c, err := Get(ctx, tx, name)
		if err != nil {
			return err
		}
		if s := StateOf(c.Status); s.Phase != kinds.PhasePending || s.Condition != WaitingForRefs {
			return nil
		}
		v, err := x.look(ctx, tx, c)
		if err != nil {
			return err
		}
		if v.rec.Object.Metadata.UID != c.Spec.Target.UID {
			if err := c.Advance(RefsFailed, "", v.changed, now); err != nil {
				return err
			}
			return c.Save(ctx, tx)
		}
		state, why, err := CheckRefs(ctx, tx, v.env, v.rec, v.res, c.Lifecycle())
		switch {
		case err != nil:
			return err
		case state == RefsWait:
			return nil
		case state == RefsBroken:
			if err := c.Advance(RefsFailed, "", why, now); err != nil {
				return err
			}
			return c.Save(ctx, tx)
		case v.digest == "":
			// The target does not render yet: it waits on.
			return nil
		case c.Lifecycle() == LifecycleConverge && v.rec.Object.Metadata.Generation != c.Status.Generation:
			if err := c.Advance(Superseded, LifecycleConverge, "the object changed while the Run waited", now); err != nil {
				return err
			}
			return c.Save(ctx, tx)
		default:
		}
		c.Status.Digest = v.digest
		if c.Status.EffectiveDigest != "" {
			if c.Status.EffectiveDigest, err = effectiveDigest(v.res); err != nil {
				return err
			}
		}
		if err := c.Advance(RefsReady, "", "", now); err != nil {
			return err
		}
		return c.Save(ctx, tx)
	})
}

// markDeleting records on rec that the Run that deletes it starts.
func markDeleting(ctx context.Context, tx *store.Tx, rec store.Record, now time.Time) error {
	if rec.Object.Metadata.DeletionTimestamp != nil {
		return nil
	}
	at := now.UTC()
	rec.Object.Metadata.DeletionTimestamp = &at
	if _, err := tx.Update(ctx, rec, nil); err != nil {
		return fmt.Errorf("mark %s %s as being deleted: %w", rec.Object.Kind, rec.Object.Metadata.Name, err)
	}
	return nil
}
