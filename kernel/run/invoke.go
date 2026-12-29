package run

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/tools"
	"github.com/up1x/up1x/kernel/value"
)

// Reasons of Runs that an invoke ends.
const (
	// ReasonInvalidOutput fails a Run whose plugin returned outputs that
	// break the number rule or the outputs schema of the action.
	ReasonInvalidOutput = "InvalidOutput"
	// ReasonPluginError fails a Run whose plugin answered with an error
	// that names no reason.
	ReasonPluginError = "PluginError"
)

// MaxAutomaticAttempts is how many attempts a Run whose outcome is unknown
// gets before the kernel stops retrying it by itself.
const MaxAutomaticAttempts = 3

// DefaultCancelGrace is how long a plugin has to stop an action after
// action/cancel before its process group is killed.
const DefaultCancelGrace = 10 * time.Second

// UnknownExpiry is how long an Input about an unknown outcome waits for an
// answer.
const UnknownExpiry = 7 * 24 * time.Hour

// Plugins gives the running instance of a plugin, starting it if needed.
// *plugin.Manager is one.
type Plugins interface {
	// Get returns the instance that serves every call but a Run with
	// privilege root.
	Get(ctx context.Context, name string) (*plugin.Instance, error)
	// GetRoot returns the instance that serves a Run with privilege root.
	GetRoot(ctx context.Context, name string) (*plugin.Instance, error)
	// Unchecked reports whether only a start would tell that the plugin is of
	// another up1x than the kernel. root asks of the instance of GetRoot.
	Unchecked(name string, root bool) bool
}

// Follower gets what an ephemeral Run writes, instead of the Store: its
// log, its text outputs and its progress. stream is stdout, stderr,
// outputs or progress.
type Follower func(run, stream, data string)

// InvokerOptions configure an Invoker.
type InvokerOptions struct {
	Store *store.Store
	// Catalog is the catalog the Invoker starts with; SetCatalog replaces
	// it after an apply. Nil means none: no Run can be invoked.
	Catalog *catalog.Catalog
	// OutsideRun, when not nil, is called within the transaction in which
	// a plugin writes the status of key outside a Run, and returns the Runs
	// that the change of its outputs makes; Submit is then given each once
	// the write is stored.
	OutsideRun func(ctx context.Context, tx *store.Tx, key object.Key) ([]string, error)
	Submit     func(name string)
	Plugins    Plugins
	// Workspace is the live workspace folder, sent to host-env plugins.
	Workspace string
	// Follow gets what ephemeral Runs write; nil drops it.
	Follow Follower
	// Secrets opens the values of Secrets for secret/resolve; nil refuses
	// every resolve.
	Secrets SecretValues
	// Env gives what a child Run needs that resolves the value of a Secret
	// from a secret source; nil refuses every such resolve.
	Env EnvFunc
	// Serve is set for the kernel of a server: a Secret is then only read for
	// an object that was granted it. The Env judges rights exactly then.
	Serve bool
	// Privilege gives the settings the kernel handles the passwords of
	// privileges with; nil keeps the defaults and lists no place without a
	// password.
	Privilege func() PrivilegeSettings
	// Tools checks the tools of the Package of a plugin before an action
	// of the plugin is invoked or planned; nil checks none.
	Tools       *tools.Checker
	Now         func() time.Time
	CancelGrace time.Duration
	// SourceRetry is how long a source/start that failed waits before it
	// is sent again; DefaultSourceRetry by default.
	SourceRetry time.Duration
	// WebhookTimeout is how long the body of a request for a webhook may take
	// to arrive, and then the plugin to take it; DefaultWebhookTimeout by
	// default.
	WebhookTimeout time.Duration
	// Resync is how long an object of a controller goes without a
	// reconcile at most; DefaultResync by default.
	Resync time.Duration
	// FirstReconcile bounds AwaitReconciled; DefaultFirstReconcile by default.
	FirstReconcile time.Duration
}

// Invoker runs the actions of Running Runs on their plugins, and answers
// what plugins call during a Run.
type Invoker struct {
	opts    InvokerOptions
	catalog atomic.Pointer[catalog.Catalog]

	// mu is taken within transactions of the Store, so no transaction begins
	// while it is held.
	mu     sync.Mutex
	tokens map[string]*binding
	byRun  map[string]*binding
	// maskers holds the Masker of each Run that is invoked or may be
	// invoked again.
	maskers map[string]*secret.Masker
	// sourced holds, by the name of each child Run that resolves a value
	// from a secret source while a secret/resolve waits for it, the value
	// it gave.
	sourced map[string]*sourced
	// reconciling holds, by object, the reconcile that its plugin works on, so
	// that its own writes are told from those of others.
	reconciling map[object.Key]*reconciling
	// passwords holds the passwords of privileges, in memory only.
	passwords *Passwords
	// wakeSources asks KeepSources to look at the sources again.
	wakeSources chan struct{}
	// wakeControllers asks KeepControllers to look at the objects again.
	wakeControllers chan struct{}
	// reconciled is closed once AwaitReconciled has nothing left to wait for.
	reconciled chan struct{}
	// setReconciled closes reconciled, once.
	setReconciled func()
	// webhooks are those that event sources take requests for.
	webhooks webhooks
}

// binding ties a runToken to one Run and one instance.
type binding struct {
	token  string
	run    string
	runUID string
	// attempt is the attempt of the Run that the binding is for.
	attempt  int
	instance *plugin.Instance
	logs     kinds.Logs
	// target is the target of the Run as the invoke sent it.
	target target
	// timeout is how long the invoke may take, and timeoutBy what sets that, or ""
	// when only the Definition does.
	timeout   time.Duration
	timeoutBy string
	// masker masks the secrets of the Run in all it writes.
	masker *secret.Masker
	// resolves is set for a child Run that resolves the value of a Secret
	// from a secret source: its log is held until the invoke ends, its
	// progress dropped, and the value is never written.
	resolves bool
	// learned is set once the Masker of a Run that resolves a value knows
	// the value it gave.
	learned bool
	// privilege is what the invoke of a Run that runs with privilege root
	// is given for its password.
	privilege *grant

	mu        sync.Mutex
	cancelled string // the reason sent with action/cancel, if any
	// unwanted is set once the Run is cancelled, also when the action was asked
	// to stop for another reason before.
	unwanted bool
	// gone is set once the invoke takes no cancel any more: whoever finds the
	// binding all the same writes the Run themselves.
	gone bool
	// killed is set when the instance was killed as the action did not
	// stop after action/cancel.
	killed bool
	// closed is set once the invoke has ended and the password of its
	// privilege is cleared: secret/resolve and privilege/accepted are
	// refused from then on.
	closed bool
	// passwordGiven is set once secret/resolve gave the Run the password
	// of its privilege, which privilege/accepted may then cache.
	passwordGiven bool
	progress      plugin.ProgressParams
	// partial holds, per stream, the end of the log after its last line
	// end, which is masked and written once its line is complete.
	partial map[string]string
	// answered is closed once the plugin answered action/invoke or the
	// call ended.
	answered chan struct{}
	// release lets go of the instance, which is held until unbind.
	release func()
}

// stopping returns the reason the action was asked to stop with, if it was.
func (b *binding) stopping() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.cancelled
}

// isUnwanted reports whether the Run was cancelled.
func (b *binding) isUnwanted() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.unwanted
}

// cancelRun notes that the Run is cancelled, for the invoke that is under way, and returns
// what takes that back. first reports whether the action was not asked to stop before. An
// invoke that has ended takes no cancel: taken is false.
func (b *binding) cancelRun() (undo func(), first, taken bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.gone {
		return func() {}, false, false
	}
	reason, unwanted := b.cancelled, b.unwanted
	b.unwanted = true
	if first = reason == ""; first {
		b.cancelled = plugin.ReasonCancelled
	}
	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.cancelled, b.unwanted = reason, unwanted
	}, first, true
}

// makesNoChild returns the refusal of a child Run of the Run of b, c as it is now, once c
// ended or is about to.
func (b *binding) makesNoChild(c Created) error {
	if c.Status.Phase.Final() || b.stopping() != "" {
		return errorf(CodeConflict, ReasonParentEnding, "run %s is ending; it makes no child Run", b.run)
	}
	return nil
}

// NewInvoker returns an Invoker.
func NewInvoker(opts InvokerOptions) *Invoker {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.CancelGrace == 0 {
		opts.CancelGrace = DefaultCancelGrace
	}
	if opts.SourceRetry == 0 {
		opts.SourceRetry = DefaultSourceRetry
	}
	if opts.WebhookTimeout == 0 {
		opts.WebhookTimeout = DefaultWebhookTimeout
	}
	if opts.Resync == 0 {
		opts.Resync = DefaultResync
	}
	if opts.FirstReconcile == 0 {
		opts.FirstReconcile = DefaultFirstReconcile
	}
	if opts.Follow == nil {
		opts.Follow = func(string, string, string) {}
	}
	iv := &Invoker{opts: opts, tokens: map[string]*binding{}, byRun: map[string]*binding{}, maskers: map[string]*secret.Masker{}, sourced: map[string]*sourced{}, reconciling: map[object.Key]*reconciling{}, passwords: NewPasswords(), wakeSources: make(chan struct{}, 1), wakeControllers: make(chan struct{}, 1), reconciled: make(chan struct{}), webhooks: webhooks{byPath: map[string]*webhook{}, busy: map[string]int{}}}
	iv.setReconciled = sync.OnceFunc(func() { close(iv.reconciled) })
	iv.catalog.Store(opts.Catalog)
	return iv
}

// SetCatalog makes cat the catalog of the kinds of the targets, after an
// apply installed it.
func (iv *Invoker) SetCatalog(cat *catalog.Catalog) {
	iv.catalog.Store(cat)
	iv.WakeSources()
	iv.WakeControllers()
}

// target is what an invoke needs to know about the target of a Run.
type target struct {
	rec    store.Record
	kind   *catalog.Kind
	action render.Action
	plugin string
	// holder is TopParent of rec as rec was read, on a server: it says which
	// Secrets the Run is given, whatever is applied while it runs.
	holder store.Record
}

func (iv *Invoker) target(ctx context.Context, tx *store.Tx, c Created) (target, error) {
	ref := c.Spec.Target
	rec, err := tx.Get(ctx, object.Key{APIVersion: ref.APIVersion, Kind: ref.Kind, Namespace: object.DefaultNamespace, Name: ref.Name})
	if err != nil {
		return target{}, fmt.Errorf("read target of run %s: %w", c.Record.Object.Metadata.Name, err)
	}
	if rec.Object.Metadata.UID != ref.UID {
		return target{}, fmt.Errorf("read target of run %s: %s/%s is another object now", c.Record.Object.Metadata.Name, ref.Kind, ref.Name)
	}
	cat := iv.catalog.Load()
	if cat == nil {
		return target{}, ErrWorkspaceNotLoaded
	}
	k, err := cat.ForObject(ref.APIVersion, ref.Kind)
	if err != nil {
		return target{}, err
	}
	if k.Spec == nil || k.Spec.Owner.Plugin == "" {
		return target{}, fmt.Errorf("invoke run %s: kind %s has no plugin", c.Record.Object.Metadata.Name, k.Name())
	}
	rendered, ok, err := render.ReadRendered(rec)
	if err != nil {
		return target{}, err
	}
	a, found := rendered.Actions[c.Spec.Action]
	if !ok || !found {
		return target{}, fmt.Errorf("invoke run %s: %s/%s has no rendering of action %s", c.Record.Object.Metadata.Name, ref.Kind, ref.Name, c.Spec.Action)
	}
	tg := target{rec: rec, kind: k, action: a, plugin: k.Spec.Owner.Plugin}
	if iv.opts.Serve {
		if tg.holder, err = TopParent(ctx, tx, rec); err != nil {
			return target{}, fmt.Errorf("read who applied the target of run %s: %w", c.Record.Object.Metadata.Name, err)
		}
	}
	return tg, nil
}

// StartError reports a plugin that could not be started for a Run, so
// that nothing was invoked.
type StartError struct {
	Run string
	// Root reports that the action runs with privilege root already: it is
	// its plan or its dry run that the plugin could not be started for.
	Root bool
	Err  error
}

func (e *StartError) Error() string { return fmt.Sprintf("invoke run %s: %v", e.Run, e.Err) }

func (e *StartError) Unwrap() error { return e.Err }

// ReasonPrivilegeDropFailed fails a Run whose plugin a kernel running as
// root could not run as its runAs user; nothing was invoked.
const ReasonPrivilegeDropFailed = "PrivilegeDropFailed"

// ReasonDirsNotCopied fails a Run for which the kernel could not copy the
// folders of its target for the plugin; nothing was invoked.
const ReasonDirsNotCopied = "DirsNotCopied"

// dirsError reports folders that could not be copied for an invoke.
type dirsError struct{ err error }

func (e *dirsError) Error() string { return e.err.Error() }

func (e *dirsError) Unwrap() error { return e.err }

// dirsNotCopied returns the error with which the invoke of c ends when the
// folders of its target could not be copied: a *StartError that fails the
// Run, unless ctx ended.
func dirsNotCopied(ctx context.Context, c Created, err error) error {
	if ctx.Err() != nil {
		return err
	}
	return &StartError{Run: c.Record.Object.Metadata.Name, Root: c.Status.Traits.Complete().Privilege == kinds.PrivilegeRoot, Err: &dirsError{err}}
}

// failure returns the reason and the message a Run fails with when its
// plugin could not be started, a tool of its Package failed its check, or the
// folders of its target were not copied.
func (e *StartError) failure() (reason, msg string) {
	if te, ok := errors.AsType[*tools.Error](e.Err); ok {
		return te.Reason, te.Msg
	}
	if _, ok := errors.AsType[*dirsError](e.Err); ok {
		return ReasonDirsNotCopied, "the folders of the target could not be copied for the plugin: " + e.Err.Error()
	}
	if _, ok := errors.AsType[*plugin.DropError](e.Err); ok {
		msg = "the kernel runs as root and could not drop root for the plugin: " + e.Err.Error() + "; fix runAs in the user configuration"
		if !e.Root {
			msg += ", or give the action privilege: root with traits in the root file to run it as root"
		}
		return ReasonPrivilegeDropFailed, msg
	}
	return ReasonPluginNotStarted, "the plugin could not be started: " + e.Err.Error()
}

// Invoke runs one attempt of the Running Run named name on its plugin and
// writes how it ended: Succeeded, Failed, Cancelled, or Unknown and then
// what Unknown leads to (ResolveUnknown). A Run with spec.dryRun asks the
// plugin for its plan instead, and ends Succeeded with it in status.plan,
// or Failed. It returns the Run as written.
//
// When the plugin cannot be started, nothing is invoked: Invoke returns a
// *StartError and leaves the Run as it is.
func (iv *Invoker) Invoke(ctx context.Context, name string) (c Created, err error) {
	running := func(c Created) error {
		if c.Status.Phase != kinds.PhaseRunning {
			return fmt.Errorf("invoke run %s: it is %s, not Running", name, c.Status.Phase)
		}
		return nil
	}
	c, tg, err := iv.read(ctx, name, running)
	if err != nil {
		return Created{}, err
	}
	if c, done, err := iv.ownWay(ctx, c, tg, running); done {
		return c, err
	}
	g, waits, err := iv.grantOf(ctx, name, tg, running)
	if err != nil || waits != nil {
		// A Run that waits for its password again is not invoked.
		if waits != nil {
			c = *waits
		}
		return c, err
	}
	asked := false
	inst, b, err := iv.open(ctx, c, tg, raisesPrivilege(c, tg.kind), running)
	if b != nil {
		defer func() { c, err = iv.letGo(ctx, b, asked, c, err) }()
	}
	if err != nil {
		return c, err
	}
	b.privilege = g
	// The password of the invoke is needed no longer than the invoke.
	defer b.closePrivilege()
	params, timeout, hostEnv := iv.params(c, tg, b, inst)
	params.Privilege = privilegeParams(g)
	dirs, removeDirs, err := iv.copyDirs(ctx, tg.rec, inst)
	if err != nil {
		return c, dirsNotCopied(ctx, c, err)
	}
	defer removeDirs()
	params.Dirs = dirs
	if err := iv.opts.Store.Tx(ctx, func(tx *store.Tx) error { return iv.invokeExtras(ctx, tx, c, &params) }); err != nil {
		return c, err
	}
	// The messages of the invoke carry the trace of the request that made
	// the Run.
	if c.Spec.Traceparent != "" {
		ctx = jsonrpc.WithTraceparent(ctx, c.Spec.Traceparent)
	}
	// A cancel from now on reaches the plugin as action/cancel.
	if b.stopping() != "" {
		return c, errStopped
	}
	asked = true
	if c.Spec.DryRun {
		plan, callErr := iv.callPlan(ctx, b, params, timeout)
		iv.flushLog(ctx, b)
		iv.logLongError(ctx, b, callErr)
		err = iv.opts.Store.Tx(ctx, func(tx *store.Tx) error {
			var err error
			if c, err = Get(ctx, tx, name); err != nil {
				return err
			}
			if err := running(c); err != nil {
				return err
			}
			return iv.finishPlan(ctx, tx, &c, b, plan, callErr)
		})
		iv.forgetEnded(c, err)
		return c, err
	}
	res, callErr := iv.call(ctx, b, params, timeout)
	iv.learnValue(b, res, callErr)
	// Sensitive outputs are kept in Secrets, and masked in the log that
	// is written next.
	var held heldOutputs
	if callErr == nil && !b.resolves {
		res.Outputs, held = iv.holdOutputs(ctx, tg.kind.Outputs(c.Spec.Action), tg.rec.Object.Kind, tg.rec.Object.Metadata.Name, res.Outputs, b.masker)
	}
	withholdLog(b)
	iv.flushLog(ctx, b)
	iv.logLongError(ctx, b, callErr)

	var forwarded []string
	if hostEnv {
		forwarded = inst.Process().Forwarded
	}
	err = iv.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		var err error
		if c, err = Get(ctx, tx, name); err != nil {
			return err
		}
		if c.Status.Phase != kinds.PhaseRunning {
			return fmt.Errorf("finish run %s: it is %s, not Running", name, c.Status.Phase)
		}
		c.Status.ForwardedEnv = forwarded
		return iv.finish(ctx, tx, &c, tg, b, res, held, callErr)
	})
	if err != nil && ctx.Err() == nil {
		// The outcome could not be written. The Run must not stay Running,
		// or it would be invoked again as though it never was.
		c, err = iv.unrecorded(ctx, name, c, b, err)
	}
	iv.forgetEnded(c, err)
	return c, err
}

// errStopped reports a plugin that was not asked, as the Run was cancelled before.
var errStopped = errors.New("the Run was cancelled before its plugin was asked")

// letGo unbinds b, whose invoke ended with c and err. When that was before the plugin was
// asked for anything, and the Run was cancelled meanwhile, it makes the Run Cancelled.
func (iv *Invoker) letGo(ctx context.Context, b *binding, asked bool, c Created, err error) (Created, error) {
	// From here on Stop does not leave the Run to this invoke any more, even
	// when it has found b already.
	b.mu.Lock()
	b.gone = true
	unwanted := b.unwanted
	b.mu.Unlock()
	iv.unbind(b)
	if err == nil || asked || !unwanted {
		return c, err
	}
	// A kernel that stops still writes it, as the next one knows of no cancel.
	ctx = context.WithoutCancel(ctx)
	err = iv.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		var err error
		if c, err = Get(ctx, tx, b.run); err != nil || c.Status.Phase != kinds.PhaseRunning {
			return err
		}
		if err := staleInputs(ctx, tx, b.run); err != nil {
			return err
		}
		if err := c.Advance(Cancel, "", "cancelled", iv.opts.Now()); err != nil {
			return err
		}
		return c.Save(ctx, tx)
	})
	iv.forgetEnded(c, err)
	return c, err
}

// planOrchestrator ends the dry run of the orchestrator named name, on the
// target tg, with its calls as its plan, which the kernel holds.
func (iv *Invoker) planOrchestrator(ctx context.Context, name string, tg target, running func(Created) error) (Created, error) {
	var c Created
	err := iv.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		var err error
		if c, err = Get(ctx, tx, name); err != nil {
			return err
		}
		if err := running(c); err != nil {
			return err
		}
		return planCalls(ctx, tx, &c, tg.rec, iv.catalog.Load(), iv.opts.Now())
	})
	return c, err
}

// ownWay ends, without its plugin, the Run c of an orchestrator on tg
// whose invoke the kernel answers itself: a dry run, or one past the bound
// of its whole Run. It reports whether it did.
func (iv *Invoker) ownWay(ctx context.Context, c Created, tg target, running func(Created) error) (Created, bool, error) {
	name := c.Record.Object.Metadata.Name
	switch {
	case !c.Status.Orchestrator:
		return c, false, nil
	case c.Spec.DryRun:
		c, err := iv.planOrchestrator(ctx, name, tg, running)
		return c, true, err
	case remaining(c, tg.action.TotalTimeoutMs, iv.opts.Now()) <= 0:
		c, err := iv.timeOut(ctx, name, running)
		return c, true, err
	}
	return c, false, nil
}

// timeOut fails the orchestrator named name, which ran past the bound of
// its whole Run before an invoke.
func (iv *Invoker) timeOut(ctx context.Context, name string, running func(Created) error) (Created, error) {
	var c Created
	err := iv.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		var err error
		if c, err = Get(ctx, tx, name); err != nil {
			return err
		}
		if err := running(c); err != nil {
			return err
		}
		if err := c.Advance(TimedOut, "", "the Run ran past the bound of its whole run", iv.opts.Now()); err != nil {
			return err
		}
		return c.Save(ctx, tx)
	})
	return c, err
}

// invokeExtras adds to params what an invoke of c carries besides the
// Run: the answers to the Inputs the plugin asked for, after the first
// attempt, the digest of the planRef the Run was approved with, and whether what it
// runs comes from an agent. A dry run carries none of them.
func (iv *Invoker) invokeExtras(ctx context.Context, tx *store.Tx, c Created, params *plugin.InvokeParams) error {
	if c.Spec.DryRun {
		return nil
	}
	var err error
	if params.FromAgent, err = iv.fromAgent(ctx, tx, c); err != nil {
		return err
	}
	if c.Status.Attempt > 1 {
		if params.Answers, err = answers(ctx, tx, c.Record.Object.Metadata.Name); err != nil {
			return err
		}
	}
	params.ApprovedPlan, err = approvedPlan(ctx, tx, c)
	return err
}

// unrecorded makes the Run named name Unknown when the outcome of its
// invoke could not be written because of err, and it is still Running. It
// returns the Run as written, or c and err when it was not.
func (iv *Invoker) unrecorded(ctx context.Context, name string, c Created, b *binding, err error) (Created, error) {
	var out Created
	var marked bool
	ferr := iv.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		cur, gerr := Get(ctx, tx, name)
		if gerr != nil || cur.Status.Phase != kinds.PhaseRunning {
			return gerr
		}
		// What the plugin asked for goes with the outcome that was not recorded.
		if serr := staleInputs(ctx, tx, name); serr != nil {
			return serr
		}
		msg := b.masker.Text("the outcome of the invoke could not be recorded: " + err.Error())
		if uerr := unkept(ctx, tx, &cur, b, ReasonOutcomeNotRecorded, msg, iv.opts.Now()); uerr != nil {
			return uerr
		}
		out, marked = cur, true
		return nil
	})
	if ferr != nil || !marked {
		return c, errors.Join(err, ferr)
	}
	return out, nil
}

// ConditionOutcomeNotKept is the condition of a Run whose plugin ended an
// action, but whose outcome the kernel could not keep: the Run went
// Unknown. Its reason says why: ReasonSecretKeyUnavailable or
// ReasonOutcomeNotRecorded.
const ConditionOutcomeNotKept = "OutcomeNotKept"

// ReasonOutcomeNotRecorded is the reason of ConditionOutcomeNotKept when
// the store failed to write the outcome of an invoke.
const ReasonOutcomeNotRecorded = "OutcomeNotRecorded"

// unkept makes the Running Run c of b Unknown, as the kernel could not keep the
// outcome of its invoke for reason, and resolves what Unknown leads to. The
// condition ConditionOutcomeNotKept says why.
func unkept(ctx context.Context, tx *store.Tx, c *Created, b *binding, reason, msg string, now time.Time) error {
	m, err := toMap(object.Condition{
		Type: ConditionOutcomeNotKept, Status: object.ConditionTrue, Reason: reason, Message: msg, LastTransitionTime: now.UTC(),
	})
	if err != nil {
		return err
	}
	c.Status.Conditions = append(slices.DeleteFunc(slices.Clone(c.Status.Conditions), func(v any) bool {
		cm, _ := v.(map[string]any)
		return cm["type"] == ConditionOutcomeNotKept
	}), m)
	return lost(ctx, tx, c, Lost, b.isUnwanted(), msg, now, "", "")
}

// lost makes the Running Run c Unknown through event, as msg says, and resolves what
// Unknown leads to, whose Input says why and note. When c was cancelled, it does not
// run again by itself, and one that changes nothing is Cancelled: nothing about it is
// unknown.
func lost(ctx context.Context, tx *store.Tx, c *Created, event Event, cancelled bool, msg string, now time.Time, why, note string) error {
	if cancelled && c.Status.Traits.Complete().Effect != kinds.EffectWrite {
		if err := c.Advance(Cancel, "", "cancelled", now); err != nil {
			return err
		}
		return c.Save(ctx, tx)
	}
	if err := c.Advance(event, "", msg, now); err != nil {
		return err
	}
	return resolveUnknown(ctx, tx, c, now, !cancelled, why, note)
}

// forgetEnded drops the Masker of the Run c once an invoke left it final.
func (iv *Invoker) forgetEnded(c Created, err error) {
	if err == nil && c.Status.Phase.Final() {
		iv.forgetMasker(c.Record.Object.Metadata.Name)
	}
}

// Plan asks the plugin of the Run named name, which has not ended, what its
// action would change, for the diff of an approval. It returns the plan,
// checked against its schema, and writes nothing; Plan.Keep keeps the
// content of its planRef and blobs. A plugin that answers
// with an error returns it as a *jsonrpc.Error; one that cannot be started
// returns a *StartError.
func (iv *Invoker) Plan(ctx context.Context, name string) (*Plan, error) {
	open := func(c Created) error {
		if c.Status.Phase.Final() {
			return fmt.Errorf("plan run %s: it is %s", name, c.Status.Phase)
		}
		return nil
	}
	c, tg, err := iv.read(ctx, name, open)
	if err != nil {
		return nil, err
	}
	// The plan of a Run with privilege root comes from the instance that
	// serves every other call: the Run is not approved yet, so no code of
	// the plugin runs as root for it.
	inst, b, err := iv.open(ctx, c, tg, false, open)
	if b != nil {
		defer iv.unbind(b)
	}
	if err != nil {
		return nil, err
	}
	params, timeout, _ := iv.params(c, tg, b, inst)
	dirs, removeDirs, err := iv.copyDirs(ctx, tg.rec, inst)
	if err != nil {
		return nil, dirsNotCopied(ctx, c, err)
	}
	defer removeDirs()
	params.Dirs = dirs
	plan, err := iv.callPlan(ctx, b, params, timeout)
	iv.flushLog(ctx, b)
	iv.logLongError(ctx, b, err)
	if err != nil {
		return nil, maskError(b.masker, err)
	}
	if plan.sensitive() {
		if plan.sealer, err = iv.sealer(ctx); err != nil {
			return nil, fmt.Errorf("plan run %s: %w", name, err)
		}
	}
	return plan, nil
}

// maskError returns err with the secrets of the Run masked in what the
// plugin wrote into it.
func maskError(m *secret.Masker, err error) error {
	if e, ok := errors.AsType[*jsonrpc.Error](err); ok {
		return maskRPC(m, e)
	}
	if e, ok := errors.AsType[*Error](err); ok {
		out := *e
		out.Reason, out.Message = m.String(e.Reason), m.Text(e.Message)
		return &out
	}
	return &maskedError{msg: m.Text(err.Error()), err: err}
}

// maskedError is an error whose text had secrets masked. It is still the
// error it was for errors.Is, but its text is never given out.
type maskedError struct {
	msg string
	err error
}

func (e *maskedError) Error() string { return e.msg }

func (e *maskedError) Is(target error) bool { return errors.Is(e.err, target) }

// maskRPC returns a copy of e with the secrets masked in its message, its
// reason and its details.
func maskRPC(m *secret.Masker, e *jsonrpc.Error) *jsonrpc.Error {
	out := *e
	out.Message = m.Text(e.Message)
	if e.Data != nil {
		d := *e.Data
		d.Reason = m.String(d.Reason)
		if d.Details != nil {
			d.Details = maskNames(m, detailsNode(), d.Details)
		}
		out.Data = &d
	}
	return &out
}

// read reads the Run named name and its target, and checks the Run with
// ok.
func (iv *Invoker) read(ctx context.Context, name string, ok func(Created) error) (Created, target, error) {
	var c Created
	var tg target
	err := iv.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		var err error
		if c, err = Get(ctx, tx, name); err != nil {
			return err
		}
		if err := ok(c); err != nil {
			return err
		}
		tg, err = iv.target(ctx, tx, c)
		return err
	})
	return c, tg, err
}

// open starts the plugin of the target tg of c, its instance for Runs with
// privilege root when root is set, and gives the Run its runToken. It
// reads the Run again once it holds the token, so that a Run cancelled
// meanwhile is not invoked: after that, Stop finds the token. One whose
// plugin or spec changed meanwhile is not invoked either (stillJudged). The
// caller unbinds the binding, which comes with some errors too.
func (iv *Invoker) open(ctx context.Context, c Created, tg target, root bool, ok func(Created) error) (*plugin.Instance, *binding, error) {
	name := c.Record.Object.Metadata.Name
	if p := tg.kind.Package; p != nil {
		problems, err := iv.opts.Tools.Problems(ctx, p.Spec.Tools)
		if err != nil {
			return nil, nil, err
		}
		if len(problems) > 0 {
			return nil, nil, &StartError{Run: name, Root: c.Status.Traits.Complete().Privilege == kinds.PrivilegeRoot, Err: problems[0]}
		}
	}
	get := iv.opts.Plugins.Get
	if root {
		get = iv.opts.Plugins.GetRoot
	}
	inst, err := get(ctx, tg.plugin)
	if err != nil {
		return nil, nil, &StartError{Run: name, Root: c.Status.Traits.Complete().Privilege == kinds.PrivilegeRoot, Err: err}
	}
	// From here on, not only once it is called, the instance is not idle.
	release := inst.Hold()
	b, err := iv.bind(name, c.Record.Object.Metadata.UID, c.Status.Attempt, inst, tg, isResolveChild(c))
	if err != nil {
		release()
		return nil, nil, err
	}
	b.release = release
	err = iv.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		now, err := Get(ctx, tx, name)
		if err != nil {
			return err
		}
		if err := ok(now); err != nil {
			return err
		}
		if err := iv.stillJudged(ctx, tx, now, inst); err != nil {
			return err
		}
		if b.logs != kinds.LogsEphemeral || now.Status.Logs == b.logs {
			return nil
		}
		// A kernel that did not note this yet made the Run.
		now.Status.Logs = b.logs
		return now.Save(ctx, tx)
	})
	if err != nil {
		return nil, b, err
	}
	return inst, b, nil
}

// errUnchecked reports a Run whose plugin has to start before the Run may.
var errUnchecked = errors.New("the plugin has not started")

// kindOf returns the kind of the target of c when a plugin runs c, else nil.
func (iv *Invoker) kindOf(c Created) *catalog.Kind {
	cat := iv.catalog.Load()
	if cat == nil || c.Status.Composition {
		return nil
	}
	k, err := cat.ForObject(c.Spec.Target.APIVersion, c.Spec.Target.Kind)
	if err != nil || k.Spec == nil || k.Spec.Owner.Plugin == "" {
		return nil
	}
	return k
}

// unchecked reports whether the plugin that c needs may be of another up1x than the
// kernel, which only its start tells.
func (iv *Invoker) unchecked(c Created) bool {
	k := iv.kindOf(c)
	return k != nil && iv.opts.Plugins.Unchecked(k.Spec.Owner.Plugin, raisesPrivilege(c, k))
}

// startPlugin starts the plugin that c needs. The error is that of its invoke.
func (iv *Invoker) startPlugin(ctx context.Context, c Created) error {
	k := iv.kindOf(c)
	if k == nil {
		return nil
	}
	get := iv.opts.Plugins.Get
	if raisesPrivilege(c, k) {
		get = iv.opts.Plugins.GetRoot
	}
	_, err := get(ctx, k.Spec.Owner.Plugin)
	if err == nil {
		return nil
	}
	return &StartError{Run: c.Record.Object.Metadata.Name, Root: c.Status.Traits.Complete().Privilege == kinds.PrivilegeRoot, Err: err}
}

// changedError reports a Run that is not what it was judged as any more.
type changedError struct{ why string }

func (e *changedError) Error() string { return e.why }

// stillJudged returns a *StartError when c, Running, is about to be invoked, or
// invoked again, as something else than it was judged as: the plugin was
// upgraded, or its target or what that refers to changed, while the Run waited
// for inst or between two attempts.
func (iv *Invoker) stillJudged(ctx context.Context, tx *store.Tx, c Created, inst *plugin.Instance) error {
	if c.Status.Phase != kinds.PhaseRunning || iv.opts.Env == nil {
		return nil
	}
	env, err := iv.opts.Env(ctx, tx)
	if err != nil {
		return err
	}
	v, err := lookIn(ctx, tx, env, c)
	if err != nil {
		return err
	}
	if v.changed == "" && inst.Outdated() {
		v.changed = "the plugin was upgraded"
	}
	if v.changed == "" && isComposedChild(c) {
		if v.changed, err = contextChanged(ctx, tx, c, v); err != nil {
			return err
		}
	}
	if v.changed == "" {
		return nil
	}
	return &StartError{Run: c.Record.Object.Metadata.Name, Err: &changedError{v.changed}}
}

// timeoutOf returns how long one invoke of c on tg may take, and what sets that, or "" when
// only the Definition does.
func timeoutOf(c Created, tg target) (d time.Duration, by string) {
	d = time.Duration(tg.action.TimeoutMs) * time.Millisecond
	if d <= 0 {
		d = kinds.DefaultTimeout
	}
	if own := time.Duration(c.Spec.TimeoutMs) * time.Millisecond; own > 0 && own < d {
		if c.Spec.ParentRun == "" {
			return own, "the plugin that started it"
		}
		return own, "the step that started it"
	}
	// The field of an orchestrator bounds its whole Run instead.
	if a := tg.kind.Action(c.Spec.Action); a != nil && a.TimeoutFrom != nil && !a.Orchestrates {
		by = a.TimeoutFrom.Path
	}
	return d, by
}

// late says that the invoke of b took longer than its timeout, with more after that, and
// what sets another.
func (b *binding) late(more string) string {
	limit := b.timeout.String()
	for _, zero := range []string{"m0s", "h0m"} {
		if strings.HasSuffix(limit, zero) {
			limit = limit[:len(limit)-2]
		}
	}
	text := "ran longer than its timeout of " + limit + more
	if b.timeoutBy != "" {
		text += "; " + b.timeoutBy + " sets another"
	}
	return text
}

// params returns the params of action/invoke or action/dryRun for the Run
// c, its timeout, and whether the plugin gets the user's environment.
func (iv *Invoker) params(c Created, tg target, b *binding, inst *plugin.Instance) (plugin.InvokeParams, time.Duration, bool) {
	timeout, by := timeoutOf(c, tg)
	if c.Status.Orchestrator {
		// No invoke runs past the bound of the whole Run.
		timeout = min(timeout, remaining(c, tg.action.TotalTimeoutMs, iv.opts.Now()))
	}
	b.timeout, b.timeoutBy = timeout, by
	deadline := iv.opts.Now().Add(timeout)
	params := plugin.InvokeParams{
		RunToken: b.token, Run: b.run, Action: c.Spec.Action, Attempt: c.Status.Attempt,
		IdempotencyKey: c.Spec.IdempotencyKey, Deadline: deadline.UTC().Format(time.RFC3339Nano),
		Object:     effective(tg.rec),
		Traits:     c.Status.Traits,
		Inputs:     c.Spec.Inputs,
		Checkpoint: c.Status.Checkpoint,
		FromScope:  c.Spec.FromScope,
		CallerDir:  c.Spec.CallerDir,
	}
	if params.Inputs == nil {
		params.Inputs = map[string]any{}
	}
	if l := c.Status.Lease; l != nil {
		params.FencingToken, params.FencingScope = l.Fencing, l.FencingScope
	}
	if params.IdempotencyKey == "" {
		params.IdempotencyKey = "run/" + b.run
	}
	hostEnv := slices.Contains(inst.Spec().Permissions, plugin.PermissionHostEnv)
	if hostEnv {
		params.Workspace = iv.opts.Workspace
	}
	return params, timeout, hostEnv
}

// callPlan sends action/dryRun and returns the plan, checked against its
// schema and masked; the content of its planRef and blobs is left as it
// is, and only its address is in the plan. The plugin has until the
// timeout of the action.
func (iv *Invoker) callPlan(ctx context.Context, b *binding, params plugin.InvokeParams, timeout time.Duration) (*Plan, error) {
	if b.stopping() != "" {
		return nil, errStopped
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var plan map[string]any
	err := b.instance.Call(cctx, plugin.MethodDryRun, params, &plan)
	close(b.answered)
	if err != nil {
		return nil, err
	}
	if plan == nil {
		plan = map[string]any{}
	}
	if err := CheckPlan(plan); err != nil {
		return nil, err
	}
	rest, blobs, err := splitPlan(plan)
	if err != nil {
		return nil, err
	}
	// A blob the plugin did not mark sensitive but that holds a secret of
	// the Run is kept as a sensitive one: its bytes, and so its digest,
	// stay as they are.
	for i := range blobs {
		if !blobs[i].sensitive && holdsSecret(b.masker, blobs[i].content) {
			blobs[i].sensitive = true
		}
	}
	s, err := planSchema()
	if err != nil {
		return nil, err
	}
	masked, _ := maskNames(b.masker, s.Root(), rest).(map[string]any)
	_, hadRef := plan[planRefField].(map[string]any)
	return &Plan{Doc: joinPlan(masked, blobs, hadRef), owner: b.runUID, blobs: blobs}, nil
}

// finishPlan writes how the dry run of c ended.
func (iv *Invoker) finishPlan(ctx context.Context, tx *store.Tx, c *Created, b *binding, plan *Plan, callErr error) error {
	now, cancelled := iv.opts.Now(), b.stopping()
	rpcErr, isRPC := errors.AsType[*jsonrpc.Error](callErr)
	if isRPC {
		rpcErr = maskRPC(b.masker, rpcErr)
	}
	kerr, isKernel := errors.AsType[*Error](callErr)
	switch {
	case callErr == nil:
		// The Run ends with its plan, and its sensitive content would go
		// with it at once, so only the rest is kept.
		if err := plan.Keep(ctx, tx, true); err != nil {
			return err
		}
		c.Status.Plan = plan.Doc
		if err := c.Advance(Succeeded, "", "", now); err != nil {
			return err
		}
		return c.Save(ctx, tx)
	case cancelled == plugin.ReasonCancelled:
		if err := c.Advance(Cancel, "", "cancelled", now); err != nil {
			return err
		}
		return c.Save(ctx, tx)
	case isRPC:
		return failWith(ctx, tx, c, rpcErr, now)
	case isKernel:
		if err := c.Advance(Failed, "", b.masker.Text(kerr.Message), now); err != nil {
			return err
		}
		c.Status.Error.Code, c.Status.Error.Reason = kerr.Code, kerr.Reason
		return c.Save(ctx, tx)
	}
	// A dry run changes nothing, so one that did not finish simply failed.
	if err := c.Advance(Failed, "", b.masker.Text("the dry run did not finish: "+callErr.Error()), now); err != nil {
		return err
	}
	return c.Save(ctx, tx)
}

// call sends action/invoke and waits for the answer, the end of the
// instance, or the deadline; at the deadline it cancels the action and
// waits for the plugin to stop.
func (iv *Invoker) call(ctx context.Context, b *binding, params plugin.InvokeParams, timeout time.Duration) (plugin.InvokeResult, error) {
	var res plugin.InvokeResult
	answer := make(chan error, 1)
	// The deadline is enforced here, with action/cancel. The call itself waits for
	// longer than the grace after it: given up before that ends, it would pass for
	// answered, and the plugin that did not stop would not be killed.
	callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout+2*iv.opts.CancelGrace)
	defer cancel()
	go func() {
		err := b.instance.Call(callCtx, plugin.MethodInvoke, params, &res)
		close(b.answered)
		answer <- err
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case err := <-answer:
		return res, err
	case <-timer.C:
		iv.cancel(ctx, b, plugin.ReasonTimeout)
		return res, errors.Join(errTimedOut, <-answer)
	case <-ctx.Done():
		// The kernel is stopping: the outcome of the action is unknown.
		return res, errors.Join(ctx.Err(), <-answer)
	}
}

// errTimedOut reports an invoke that ran past its deadline.
var errTimedOut = errors.New("action ran past its timeout")

// Cancel asks the plugin to stop the action of the Running Run named name,
// and kills the plugin's process group when it does not stop within the
// grace period. Invoke then writes the outcome: Cancelled when the plugin
// stopped, Unknown when it was killed. It reports whether the Run was
// being invoked.
func (iv *Invoker) Cancel(ctx context.Context, name string) bool {
	iv.mu.Lock()
	b := iv.byRun[name]
	iv.mu.Unlock()
	if b == nil {
		return false
	}
	iv.cancel(ctx, b, plugin.ReasonCancelled)
	return true
}

// Stop cancels the Run named name. write is called within a transaction, with
// the attempt that the plugin is being asked to run, or 0: it writes the Run as
// cancelled, unless it leaves that to the invoke that is under way, whose
// outcome then counts as that of a Run that was cancelled. The plugin is then
// asked to stop, in the background.
func (iv *Invoker) Stop(ctx context.Context, name string, write func(tx *store.Tx, attempt int) error) error {
	var b *binding
	undo, first := func() {}, false
	err := iv.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		// An invoke has its binding before it reads the Run in a transaction
		// (open), so either it is seen here, or it sees the Run cancelled. mu is
		// not held around the transaction: others take mu within theirs.
		iv.mu.Lock()
		b = iv.byRun[name]
		iv.mu.Unlock()
		if b == nil {
			return write(tx, 0)
		}
		// The transaction that writes the outcome of the invoke comes after this
		// one, so it knows of the cancel, however soon the plugin answers, and so
		// does an invoke that ends before the plugin is asked (letGo).
		var taken bool
		if undo, first, taken = b.cancelRun(); !taken {
			b = nil
			return write(tx, 0)
		}
		return write(tx, b.attempt)
	})
	if err != nil {
		undo()
		return err
	}
	if b == nil {
		// The Run is cancelled: it is never invoked again.
		iv.forgetMasker(name)
		return nil
	}
	if first {
		go iv.askToStop(context.WithoutCancel(ctx), b, plugin.ReasonCancelled)
	}
	return nil
}

// cancel is askToStop, unless the action was asked already.
func (iv *Invoker) cancel(ctx context.Context, b *binding, reason string) {
	b.mu.Lock()
	b.unwanted = b.unwanted || reason == plugin.ReasonCancelled
	if b.cancelled != "" {
		b.mu.Unlock()
		return
	}
	b.cancelled = reason
	b.mu.Unlock()
	iv.askToStop(ctx, b, reason)
}

// askToStop sends action/cancel and kills the instance when the invoke has
// not ended after the grace period.
func (iv *Invoker) askToStop(ctx context.Context, b *binding, reason string) {
	cctx, stop := context.WithTimeout(context.WithoutCancel(ctx), iv.opts.CancelGrace)
	defer stop()
	_ = b.instance.Call(cctx, plugin.MethodCancel, plugin.CancelParams{RunToken: b.token, Reason: reason}, nil)
	select {
	case <-b.answered:
	case <-cctx.Done():
		b.mu.Lock()
		b.killed = true
		b.mu.Unlock()
		if b.privilege != nil {
			_ = iv.writeLog(context.WithoutCancel(ctx), b, "stderr", "\n"+rootLeftNote+"\n")
		}
		b.instance.Kill(fmt.Sprintf("action of run %s did not stop after action/cancel", b.run))
	}
}

// finish writes how one invoke ended.
func (iv *Invoker) finish(ctx context.Context, tx *store.Tx, c *Created, tg target, b *binding, res plugin.InvokeResult, held heldOutputs, callErr error) error {
	now := iv.opts.Now()
	b.mu.Lock()
	cancelled, unwanted, killed := b.cancelled, b.unwanted, b.killed
	b.mu.Unlock()
	rpcErr, isRPC := errors.AsType[*jsonrpc.Error](callErr)
	if isRPC {
		rpcErr = maskRPC(b.masker, rpcErr)
	}
	// A plugin that stopped at the deadline of the invoke, before the
	// kernel sent action/cancel, also answers Cancelled: that is a timeout.
	stopped := isRPC && rpcErr.Data != nil && rpcErr.Data.Reason == plugin.ReasonCancelled
	late := cancelled == plugin.ReasonTimeout || stopped && cancelled == "" && !errors.Is(callErr, context.Canceled)
	ended := endedLate(callErr)
	awaits := isRPC && rpcErr.Code == jsonrpc.CodeAwaitingInput && cancelled == "" && !c.Spec.DryRun
	waits := isRPC && rpcErr.Code == jsonrpc.CodeWaiting && cancelled == "" && c.Status.Orchestrator
	// What a cancelled Run would go on after ends it: the plugin answered, so
	// nothing is unknown.
	goesOn := isRPC && rpcErr.Code != jsonrpc.CodeTimeout && (rpcErr.Code == jsonrpc.CodeAwaitingInput || rpcErr.Code == jsonrpc.CodeWaiting || rpcErr.Data != nil && rpcErr.Data.Retryable)
	if !awaits {
		// The Inputs the plugin asked for go stale unless it waits for
		// them.
		if err := staleInputs(ctx, tx, c.Record.Object.Metadata.Name); err != nil {
			return err
		}
	}
	switch {
	case awaits:
		return awaitRequest(ctx, tx, c, rpcErr, now)
	case waits:
		return wait(ctx, tx, c, rpcErr, now)
	case callErr == nil:
		return iv.succeed(ctx, tx, c, tg, b, res, held, now)
	case (stopped || goesOn) && cancelled == plugin.ReasonCancelled, ended && unwanted:
		if err := c.Advance(Cancel, "", "cancelled", now); err != nil {
			return err
		}
		return c.Save(ctx, tx)
	case isRPC && !stopped && rpcErr.Code != jsonrpc.CodeTimeout && cancelled != plugin.ReasonTimeout:
		return failWith(ctx, tx, c, rpcErr, now)
	case ended:
		if err := c.Advance(TimedOut, "", "the action "+b.late(" and was stopped"), now); err != nil {
			return err
		}
		return c.Save(ctx, tx)
	}
	// The instance died, the call timed out, the action was killed, or the
	// kernel is stopping: nobody knows what the action did.
	msg := "the outcome of the invoke is unknown"
	if callErr != nil {
		msg += ": " + b.masker.Text(callErr.Error())
	}
	event := Lost
	if cancelled == plugin.ReasonCancelled {
		event = CancelKilled
	}
	why, note := "", ""
	if late {
		why = "it " + b.late("")
	}
	if killed && b.privilege != nil {
		note = " " + rootLeftNote
	}
	return lost(ctx, tx, c, event, unwanted, msg, now, why, note)
}

// endedLate reports whether err, the answer of a plugin to an invoke, says that the action
// ran past its deadline and that nothing of it runs any more. The end of a call of the
// plugin or the kernel that timed out has the same code, without that detail.
func endedLate(err error) bool {
	e, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok || e.Code != jsonrpc.CodeTimeout || e.Data == nil {
		return false
	}
	details, _ := e.Data.Details.(map[string]any)
	return details["ended"] == true
}

// rootLeftNote says that a program of a Run with privilege root may still
// run once its plugin was killed: it runs as root in a process group of
// its own, which the plugin alone could stop.
const rootLeftNote = "The plugin was killed before it stopped the program that the Run ran as root, which may still run."

// succeed writes the outputs of the action of c, which ended without an
// error: c Succeeded, or Failed when its outputs are not valid.
func (iv *Invoker) succeed(ctx context.Context, tx *store.Tx, c *Created, tg target, b *binding, res plugin.InvokeResult, held heldOutputs, now time.Time) error {
	if held.err != nil {
		// The action took effect, but its sensitive outputs cannot be
		// kept: the plugin is not to blame.
		return unkept(ctx, tx, c, b, ReasonSecretKeyUnavailable,
			b.masker.Text("the sensitive outputs cannot be kept: "+held.err.Error()), now)
	}
	err := checkOutputs(res.Outputs, tg.kind.Outputs(c.Spec.Action), held.refs)
	if err == nil {
		if err = checkGivenRefs(ctx, tx, tg.kind, tg.rec, held.given); err == nil {
			err = keepSecrets(ctx, tx, held.sealer, tg.rec.Object, "/outputs", "", held.held)
		}
		if _, ok := errors.AsType[*Error](err); !ok && err != nil {
			// Invoke records the outcome as unknown in a transaction of
			// its own.
			return err
		}
	}
	if err != nil {
		msg := b.masker.Text(fmt.Sprintf("plugin returned invalid outputs: %v; the action may already have taken effect in the tool, so the Run is not retried", err))
		if err := c.Advance(Failed, "", msg, now); err != nil {
			return err
		}
		c.Status.Error.Reason = ReasonInvalidOutput
		c.Status.Error.Code = int(jsonrpc.CodeInvalidInput)
		return c.Save(ctx, tx)
	}
	outputs := res.Outputs
	if b.resolves {
		outputs = iv.keepValue(b, outputs)
	}
	c.Status.Outputs = iv.storedOutputs(b, maskOutputs(b.masker, tg.kind.Outputs(c.Spec.Action), outputs))
	if err := c.Advance(Succeeded, "", "", now); err != nil {
		return err
	}
	if a := tg.kind.Action(c.Spec.Action); a != nil && a.KeepResult {
		if err := keepResult(ctx, tx, tg.rec.Object.Key(), c, now); err != nil {
			return err
		}
	}
	return c.Save(ctx, tx)
}

// failWith fails c with the error the plugin answered with.
func failWith(ctx context.Context, tx *store.Tx, c *Created, e *jsonrpc.Error, now time.Time) error {
	if err := c.Advance(Failed, "", e.Message, now); err != nil {
		return err
	}
	c.Status.Error.Code = int(e.Code)
	c.Status.Error.Reason = ReasonPluginError
	if e.Data != nil {
		if e.Data.Reason != "" {
			c.Status.Error.Reason = cutText(e.Data.Reason)
		}
		c.Status.Error.Retryable = e.Data.Retryable
		// Details the kernel cannot store as they are, or that are too long, are
		// left out.
		if d := e.Data.Details; d != nil && checkNumbers(d, "") == nil {
			if b, err := jcs.Marshal(d); err == nil && len(b) <= maxErrorText {
				c.Status.Error.Details = value.Clone(d)
			}
		}
	}
	return c.Save(ctx, tx)
}

// storedOutputs returns the outputs to store: all of them, or for an
// ephemeral Run only those that are not text, the text going to followers.
func (iv *Invoker) storedOutputs(b *binding, outputs map[string]any) map[string]any {
	if b.logs != kinds.LogsEphemeral {
		return outputs
	}
	kept := map[string]any{}
	for _, k := range slices.Sorted(maps.Keys(outputs)) {
		if s, ok := outputs[k].(string); ok {
			iv.opts.Follow(b.run, "outputs", k+": "+s+"\n")
			continue
		}
		kept[k] = outputs[k]
	}
	return kept
}

// checkOutputs checks the outputs of an action: every number must keep its
// value in canonical form and be a safe integer when it is an integer,
// and the outputs must fit the outputs schema of the action, if it has one.
func checkOutputs(outputs map[string]any, s *schema.Schema, refs []string) error {
	if err := checkNumbers(outputs, ""); err != nil {
		return err
	}
	if s == nil {
		return nil
	}
	out := map[string]any{}
	if outputs != nil {
		out = outputs
	}
	return withoutRefProblems(s.Validate(out), refs)
}

// withoutRefProblems returns err without the problems at the pointers refs
// and below them: a sensitive output holds a reference to a Secret, which
// the schema may type as the value itself.
func withoutRefProblems(err error, refs []string) error {
	ve, ok := errors.AsType[*schema.ValidationError](err)
	if !ok || len(refs) == 0 {
		return err
	}
	var kept []schema.Problem
	for _, p := range ve.Problems {
		if !slices.ContainsFunc(refs, func(r string) bool { return p.Pointer == r || strings.HasPrefix(p.Pointer, r+"/") }) {
			kept = append(kept, p)
		}
	}
	if len(kept) == 0 {
		return nil
	}
	return schema.NewValidationError(kept)
}

// checkNumbers returns an error naming the first number under v that must
// be written as a string.
func checkNumbers(v any, at string) error {
	switch x := v.(type) {
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(x)) {
			if err := checkNumbers(x[k], at+"/"+k); err != nil {
				return err
			}
		}
	case []any:
		for i, e := range x {
			if err := checkNumbers(e, fmt.Sprintf("%s/%d", at, i)); err != nil {
				return err
			}
		}
	case json.Number:
		if err := jcs.CheckNumber(string(x)); err != nil {
			return fmt.Errorf("%s: %w", at, err)
		}
	}
	return nil
}

// keepResult copies the outputs of the Succeeded Run c into
// status.results.<action> of its target.
func keepResult(ctx context.Context, tx *store.Tx, key object.Key, c *Created, now time.Time) error {
	tx.MadeBy(c.Record.Object.Metadata.Name)
	rec, err := tx.Get(ctx, key)
	if err != nil {
		return fmt.Errorf("keep result of run %s: %w", c.Record.Object.Metadata.Name, err)
	}
	st := map[string]any{}
	if rec.Object.Status != nil {
		st = value.Clone(rec.Object.Status).(map[string]any)
	}
	results, _ := st["results"].(map[string]any)
	if results == nil {
		results = map[string]any{}
	}
	out := map[string]any{}
	if c.Status.Outputs != nil {
		out = value.Clone(c.Status.Outputs).(map[string]any)
	}
	results[c.Spec.Action] = map[string]any{
		"value": out,
		"at":    now.UTC().Format(time.RFC3339Nano),
		"run":   c.Record.Object.Metadata.Name,
	}
	st["results"] = results
	rec.Object.Status = st
	if _, err := tx.Update(ctx, rec, nil); err != nil {
		return fmt.Errorf("keep result of run %s: %w", c.Record.Object.Metadata.Name, err)
	}
	return nil
}

// bind makes a new runToken for an attempt of the Run named name on inst.
func (iv *Invoker) bind(name, uid string, attempt int, inst *plugin.Instance, tg target, resolves bool) (*binding, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return nil, fmt.Errorf("make run token: %w", err)
	}
	b := &binding{
		token: base64.RawURLEncoding.EncodeToString(raw), run: name, runUID: uid, attempt: attempt,
		instance: inst, logs: tg.action.Logs, target: tg, answered: make(chan struct{}),
		resolves: resolves,
	}
	iv.mu.Lock()
	defer iv.mu.Unlock()
	if iv.byRun[name] != nil {
		return nil, fmt.Errorf("invoke run %s: it is being invoked already", name)
	}
	if iv.maskers[name] == nil {
		iv.maskers[name] = secret.NewMasker()
	}
	b.masker = iv.maskers[name]
	iv.tokens[b.token] = b
	iv.byRun[name] = b
	return b, nil
}

// unbind kills the runToken of b: calls that carry it are refused from
// now on. A cancel of b waits no longer for the plugin, which may never have
// been called.
func (iv *Invoker) unbind(b *binding) {
	select {
	case <-b.answered:
	default:
		close(b.answered)
	}
	iv.mu.Lock()
	delete(iv.tokens, b.token)
	if iv.byRun[b.run] == b {
		delete(iv.byRun, b.run)
	}
	iv.mu.Unlock()
	if b.release != nil {
		b.release()
	}
}

// Progress returns the last progress the plugin reported for the Run named
// name while it is being invoked.
func (iv *Invoker) Progress(name string) (message string, percent *int, ok bool) {
	iv.mu.Lock()
	b := iv.byRun[name]
	iv.mu.Unlock()
	if b == nil {
		return "", nil, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.progress.Message, b.progress.Percent, true
}

// Begin moves the Run c, Pending and waiting for its lock, to Running
// with lease, which the caller acquired within tx for the target of c or
// its kind, and writes it. A nil lease starts a Run that needs none.
func Begin(ctx context.Context, tx *store.Tx, c *Created, lease *store.Lease, now time.Time) error {
	if err := c.Advance(LeaseAcquired, "", "", now); err != nil {
		return err
	}
	if lease != nil {
		c.Status.Lease = &kinds.RunLease{Holder: lease.Holder, Fencing: lease.Token, FencingScope: lease.Scope}
		if !lease.Expires.IsZero() {
			c.Status.Lease.Expires = lease.Expires.UTC().Format(time.RFC3339Nano)
		}
	}
	c.Status.StartedAt = now.UTC().Format(time.RFC3339Nano)
	return c.Save(ctx, tx)
}
