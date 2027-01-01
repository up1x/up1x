package run

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/ids"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
)

// MaxDepth is the deepest a Run may be.
const MaxDepth = 5

// MaxKeyLen is the longest an idempotency key may be, in characters.
const MaxKeyLen = 255

// Labels that index Runs in the store.
const (
	// LabelTarget holds the UID of the target of a Run.
	LabelTarget = "up1x.dev/target"
	// LabelDedup holds the hash of the scope within which a Run with an
	// idempotency key is the same Run: its target, action, key and the
	// namespace of the key.
	LabelDedup = "up1x.dev/dedup"
	// LabelLifecycle holds the step of the lifecycle of its target that a
	// Run carries out: converge, delete or adopt. Other Runs do not have it.
	LabelLifecycle = "up1x.dev/lifecycle"
	// LabelParentRun holds the name of the parent of a child Run of a Run
	// on a Composition.
	LabelParentRun = "up1x.dev/parent-run"
	// LabelChildOf holds the name of the parent of any child Run, as
	// spec.parentRun does: clients find by it what a Run made. The kernel
	// alone sets it.
	LabelChildOf = "up1x.dev/child-of"
	// LabelCausedBy holds the name of the Run that made a converge due, as it changed an
	// output that the target of the converge reads: clients find by it what follows from a Run.
	LabelCausedBy = "up1x.dev/caused-by"
	// LabelResolvesFor holds the name of the Run for which a child Run
	// resolves the value of a Secret from a secret source.
	LabelResolvesFor = "up1x.dev/resolves-for"
	// LabelStep holds the name of the step that a child Run is, or step-<n> of one of an
	// action of a Composition without a name. Clients show it, as many steps have the same
	// target and action.
	LabelStep = "up1x.dev/step"
	// LabelSettle is SettlePending on a Run of the lifecycle of its target, on
	// a Composition or that was SettleOutputs, that has ended, whose outcome the
	// kernel has not written into the target yet.
	LabelSettle = "up1x.dev/settle"
)

// The values of LabelSettle. SettleOutputs is that of another Run that changed
// status.outputs of its target, until it has ended and so has every Run above it whose step
// it is part of: what reads those outputs renders again then, not under the next step.
const (
	SettlePending = "pending"
	SettleOutputs = "outputs"
)

// Request asks for a Run.
type Request struct {
	// Sealer writes the values of the sensitive inputs into temporary
	// Secrets of the Run. Without one, a Run with such a value is not
	// made: Create returns ErrNeedsSealer.
	Sealer *secret.Sealer
	// Target is the record of the target, and Render its rendering as of
	// now. RenderErr is the error of a rendering that failed, with Render
	// nil.
	Target    store.Record
	Render    *render.Result
	RenderErr error
	// Action is the name of an action of the kind of the target, or of an
	// action of an Interface that the kind implements.
	Action string
	Inputs map[string]any
	// CallerDir is the folder that the Run is asked for from, or empty: a Run whose
	// target does not ask for it leaves it out, and a child has that of its parent.
	CallerDir string
	DryRun    bool
	// NoSudoCache keeps the password of the privilege of the Run out of
	// the cache of the kernel.
	NoSudoCache bool
	// TimeoutMs, when set, bounds each invoke of the Run in place of
	// the timeout of its action.
	TimeoutMs int64
	// Key is an idempotency key that the caller gave. Internal is one that
	// the kernel chose: converge/<uid>/<generation>, or <parentRun>/<id> for
	// a child. At most one of them is set.
	Key      string
	Internal string
	// KeyScope, with an internal key, narrows the namespace of the key to
	// one object, such as the one a Run caused by an event is made on
	// behalf of.
	KeyScope string
	// Principal is the origin principal, CreatedBy who creates the Run, and
	// Surface the surface.
	Principal  principal.Principal
	CreatedBy  string
	Surface    principal.Surface
	OnBehalfOf string
	ParentRun  string
	RetryOf    string
	// FromStart, with RetryOf, runs every step of an orchestrator, or of a
	// Composition, again.
	FromStart bool
	// FromScope, for a Run of the adopt of the lifecycle, takes over only
	// what the Store of that fencingScope marked.
	FromScope string
	// Lifecycle, when set, is the step of the lifecycle the Run carries
	// out, for an adopt whose action is also the converge or the delete.
	Lifecycle string
	CausedBy  *kinds.CausedBy
	// Depth is the depth of the Run; ChildDepth gives that of a child.
	Depth int
	// Composed reports a child Run of a Run on a Composition, whose key is
	// <parentRun>/<id>: it inherits the decision of its parent.
	Composed bool
	// Step is the name of the step that a child Run that the kernel makes is, or
	// empty for a child that the converge or the delete of a Composition runs, and Claim what that action says
	// of its steps, for what the action of the target leaves open.
	Step  string
	Claim kinds.Traits
	// Orchestrated reports a child of an orchestrator, whose key is
	// <parentRun>/<step>.
	Orchestrated bool
	// Redrives, for a child of an orchestrator, are the earlier Runs whose
	// children that succeeded its parent reuses, nearest first.
	Redrives []string
	// Resolves reports a child Run that resolves the value of a Secret
	// from a secret source for its parent, whose key is <parentRun>/<id>:
	// it inherits the decision of its parent.
	Resolves bool
	// Direct reports a Run that a caller asks for through the API or a
	// plugin through run/create, which may not run the delete or the adopt
	// of the lifecycle.
	Direct bool
	// PolicyDigest is the digest of the set of Policies.
	PolicyDigest string
	// WaitForRefs makes the Run wait, Pending with the condition
	// WaitingForRefs, until CheckRefs finds the objects it waits for ready.
	WaitForRefs bool
	// Labels are more labels of the new Run.
	Labels map[string]string
	// Now is when the Run is created; it matters only with WaitForRefs.
	Now time.Time
}

// ChildDepth returns the depth of a child of a Run at depth parent. A child
// that maps an action of a Composition onto its children is as deep as its
// parent.
func ChildDepth(parent int, composition bool) int {
	if composition {
		return parent
	}
	return parent + 1
}

// Created is the Run that Create returns.
type Created struct {
	Record store.Record
	Spec   kinds.RunSpec
	Status kinds.RunStatus
	// Existing reports a Run that was already there, which the idempotency
	// key of the request matched.
	Existing bool

	// judged are the Policies that matched the Run when it was judged, and
	// answer an answer to one of its Inputs, for the next entry of the
	// audit log.
	judged []store.PolicyDecision
	answer *store.AuditAnswer
	// password, set while the Run is judged, says that it needs the
	// password of a privilege from a person unless the cache holds one.
	password *passwordNeed
}

// checkDirect refuses a direct Run (see Request.Direct) whose action deletes
// or adopts its target: those go through up1x delete and up1x adopt.
func checkDirect(direct bool, kind, action string, lc kinds.Lifecycle) error {
	how := ""
	switch {
	case !direct:
		return nil
	case action == lc.Delete:
		how = "up1x delete"
	case action == lc.Adopt:
		how = "up1x adopt"
	default:
		return nil
	}
	return errorf(CodeDenied, ReasonLifecycleAction, "%s of %s is not run directly; use %s", action, kind, how)
}

// runnable returns the action of the target of req, of the kind k, and refuses one that the
// kernel cannot run. It leaves in req the folder of the caller that the Run is to have.
func runnable(ctx context.Context, tx *store.Tx, req *Request, k *catalog.Kind, action string) (render.Action, error) {
	info, ok := actionOf(req.Render, action)
	if !ok {
		return info, errorf(CodeInvalidInput, ReasonUnknownAction, "%s has no action %s%s", k.Name(), action, k.MeantAction(action))
	}
	if req.DryRun && k.Composition() != nil && !k.Orchestrates(action) {
		return info, errorf(CodeInvalidInput, ReasonNotSupported, "a dry run of %s of %s, a Composition, is not supported yet", action, k.Name())
	}
	if err := k.CheckTimeout(action, req.TimeoutMs); err != nil {
		return info, errorf(CodeInvalidInput, ReasonTimeoutTooLong, "%v", err)
	}
	var err error
	req.CallerDir, err = callerDirOf(ctx, tx, *req, info)
	return info, err
}

// Create returns the Run that req asks for. It writes a new Run, Pending,
// within tx, unless the idempotency key of req matches one already there,
// which it then returns as it is.
func Create(ctx context.Context, tx *store.Tx, req Request) (Created, error) {
	if req.RenderErr != nil {
		return Created{}, unrendered(req.Target, req.RenderErr)
	}
	if req.Render == nil {
		return Created{}, errors.New("create run: the target has no rendering")
	}
	if req.Depth > MaxDepth {
		return Created{}, errorf(CodeDenied, ReasonDepthExceeded, "a Run may be at most %d deep; this one would be %d", MaxDepth, req.Depth)
	}
	key, err := runKey(req)
	if err != nil {
		return Created{}, err
	}
	if err := checkWho(req); err != nil {
		return Created{}, fmt.Errorf("create run: %w", err)
	}
	k := req.Render.Kind
	action, impl, err := resolveAction(k, req.Action)
	if err != nil {
		return Created{}, err
	}
	lc := k.Lifecycle()
	if err := checkDirect(req.Direct, k.Name(), action, lc); err != nil {
		return Created{}, err
	}
	info, err := runnable(ctx, tx, &req, k, action)
	if err != nil {
		return Created{}, err
	}
	info.Traits = info.Traits.Filled(req.Claim)
	inSchema := req.Render.Inputs(action)
	inputs, err := checkInputs(inSchema, req.Inputs, k.TypedOutputs(action))
	if err != nil {
		return Created{}, err
	}
	name := ids.New()
	inputs, held, err := holdInputs(inSchema, inputs, name, req.Sealer)
	if err != nil {
		return Created{}, err
	}
	spec := kinds.RunSpec{
		Target:     kinds.ObjectRef{APIVersion: req.Target.Object.APIVersion, Kind: req.Target.Object.Kind, Name: req.Target.Object.Metadata.Name, UID: req.Target.Object.Metadata.UID},
		Action:     action,
		Implements: impl,
		Inputs:     inputs,
		CallerDir:  req.CallerDir,
		DryRun:     req.DryRun,
		// A Run without a key is its own: its key is its name.
		IdempotencyKey: cmp.Or(key, name),
		Principal:      req.Principal.String(),
		CreatedBy:      req.CreatedBy,
		Surface:        string(req.Surface),
		OnBehalfOf:     req.OnBehalfOf,
		ParentRun:      req.ParentRun,
		RetryOf:        req.RetryOf,
		FromStart:      req.FromStart,
		FromScope:      req.FromScope,
		CausedBy:       req.CausedBy,
		Depth:          req.Depth,
		// The request that made the Run is traced through it.
		Traceparent: jsonrpc.Traceparent(ctx),
		Client:      clientClaim(ctx, req),
		NoSudoCache: req.NoSudoCache,
		TimeoutMs:   req.TimeoutMs,
	}
	digest, err := runDigest(req, action, inputs)
	if err != nil {
		return Created{}, err
	}
	var dedup string
	// A child of an orchestrator is replayed by its key even when it only
	// reads: the orchestrator learns how its step ended from it.
	if key != "" && !req.DryRun && (!readOnly(info.Traits) || req.Orchestrated) {
		dedup = dedupHash(req, spec)
		found, ok, err := prior(ctx, tx, req, spec, dedup, digest, info.Traits)
		if err != nil || ok {
			return found, err
		}
		if spec.RetryOf, err = redriveOf(ctx, tx, req, spec); err != nil {
			return Created{}, err
		}
	}
	status, err := newStatus(req, digest, info.Traits, action)
	if err != nil {
		return Created{}, err
	}
	rec, err := encodeRun(name, spec, status, dedup, lifecycleStep(req.Lifecycle, action, lc))
	if err != nil {
		return Created{}, err
	}
	maps.Copy(rec.Object.Metadata.Labels, req.Labels)
	if err := markParent(&rec, req, key); err != nil {
		return Created{}, err
	}
	rec, err = tx.Create(ctx, rec, nil)
	if err != nil {
		return Created{}, fmt.Errorf("create run: %w", err)
	}
	c := Created{Record: rec, Spec: spec, Status: status}
	if err := afterCreate(ctx, tx, c, req, held); err != nil {
		return Created{}, err
	}
	return c, nil
}

// callerDirOf returns the RunSpec.CallerDir of the Run of the action info that req asks for.
func callerDirOf(ctx context.Context, tx *store.Tx, req Request, info render.Action) (string, error) {
	if !info.CallerDir {
		return "", nil
	}
	if req.ParentRun == "" {
		return req.CallerDir, nil
	}
	parent, ok, err := runAt(ctx, tx, req.ParentRun)
	if err != nil || !ok {
		return "", err
	}
	return parent.Spec.CallerDir, nil
}

// noCallerDir returns why the Run c, whose target is rendered as res, cannot start without
// the folder that the target asks for, or an empty message.
func noCallerDir(c Created, res *render.Result) string {
	if c.Spec.CallerDir != "" || !res.Actions[c.Spec.Action].CallerDir || !render.WantsCallerDir(res.Kind, res.Spec) {
		return ""
	}
	return fmt.Sprintf("%s %s runs in the folder that it is called from, and nobody called this Run from a folder of this machine: "+
		"an event, a controller or a server has none", c.Spec.Target.Kind, c.Spec.Target.Name)
}

// afterCreate gives the new Run c the blobs of the files of its target,
// keeps the sensitive inputs held for it in its temporary Secrets, and
// audits it.
func afterCreate(ctx context.Context, tx *store.Tx, c Created, req Request, held []heldValue) error {
	if err := giveFiles(ctx, tx, c.Record.Object.Metadata.UID, req.Render); err != nil {
		return err
	}
	if err := keepSecrets(ctx, tx, req.Sealer, c.Record.Object, "/spec/inputs", c.Record.Object.Metadata.Name, held); err != nil {
		return err
	}
	e, err := tx.AppendAudit(ctx, c.auditEntry())
	if err != nil {
		return fmt.Errorf("create run: %w", err)
	}
	return c.phaseEvent(ctx, tx, e)
}

// unrendered refuses a Run on target, which does not render with err. An err
// that is not about target is no refusal.
func unrendered(target store.Record, err error) error {
	switch reason := render.Reason(err); reason {
	case "":
		return fmt.Errorf("render %s: %w", describe(target), err)
	case render.ReasonRefsNotReady:
		return errorf(CodeInvalidInput, reason, "%s cannot run yet: %v", describe(target), err)
	default:
		return errorf(CodeInvalidInput, reason, "%s does not render: %v", describe(target), err)
	}
}

// ActionName returns the action of k that name names, itself or as that of an
// Interface, or name when none is.
func ActionName(k *catalog.Kind, name string) string {
	if own, _, err := resolveAction(k, name); err == nil {
		return own
	}
	return name
}

// resolveAction returns the action of k that name names, and the action of
// an Interface it implements when name is that of the Interface.
func resolveAction(k *catalog.Kind, name string) (string, *kinds.RunImplements, error) {
	var own string
	if k.Action(name) != nil || composedStep(k, name) {
		own = name
	}
	var impl *kinds.RunImplements
	for _, im := range k.Implementations() {
		for ia, a := range im.Actions {
			if own != "" && a == own && impl == nil {
				impl = &kinds.RunImplements{Interface: interfaceName(im.Interface), Action: ia}
			}
			if own == "" && ia == name {
				if impl != nil {
					return "", nil, errorf(CodeInvalidInput, ReasonUnknownAction, "%s implements action %s of more than one Interface; name the action of the kind", k.Name(), name)
				}
				impl = &kinds.RunImplements{Interface: interfaceName(im.Interface), Action: ia}
				own = a
			}
		}
	}
	if own == "" {
		return "", nil, errorf(CodeInvalidInput, ReasonUnknownAction, "%s has no action %s%s", k.Name(), name, k.MeantAction(name))
	}
	return own, impl, nil
}

func interfaceName(k *catalog.Kind) string {
	return k.Group + "/" + k.Version
}

// runDigest returns the digest of a Run of action with inputs that req
// asks for.
func runDigest(req Request, action string, inputs map[string]any) (string, error) {
	subject, err := SubjectOf(req.Target, req.Render, action, inputs, req.FromScope, req.PolicyDigest)
	if err != nil {
		return "", err
	}
	subject.CallerDir, subject.Traits = req.CallerDir, subject.Traits.Filled(req.Claim)
	return subject.Digest()
}

// runKey returns the idempotency key of req: the key of the caller, or
// the internal key the kernel chose.
func runKey(req Request) (string, error) {
	if req.Key != "" && req.Internal != "" {
		return "", errors.New("create run: both a key of the caller and an internal key")
	}
	key := req.Key + req.Internal
	if n := len([]rune(key)); n > MaxKeyLen {
		return "", errorf(CodeInvalidInput, ReasonInvalidKey, "an idempotency key is at most %d characters; this one has %d", MaxKeyLen, n)
	}
	return key, nil
}

// holdInputs returns the inputs of the Run named name, which s describes,
// with the literal values of sensitive inputs replaced by references to
// temporary Secrets of the Run, and those values: the spec of the Run, and
// so its digest, holds only references. A value to keep needs sealer.
func holdInputs(s *schema.Schema, inputs map[string]any, name string, sealer *secret.Sealer) (map[string]any, []heldValue, error) {
	if s == nil || inputs == nil {
		return inputs, nil, nil
	}
	out, held, _, err := holdSensitive(s.Root(), inputs, func(ptr string) string {
		return TemporarySecretName(name, ptr)
	})
	if err != nil {
		return nil, nil, err
	}
	if len(held) > 0 && sealer == nil {
		return nil, nil, ErrNeedsSealer
	}
	return out, held, nil
}

// checkInputs checks inputs against s and fills in the defaults of s. An
// empty map is the same as none. typed is the Kind.TypedOutputs of the action.
func checkInputs(s *schema.Schema, inputs map[string]any, typed map[string]string) (map[string]any, error) {
	if len(inputs) == 0 {
		inputs = nil
	}
	if s == nil {
		if inputs != nil {
			return nil, errorf(CodeInvalidInput, ReasonInvalidInputs, "the action takes no inputs")
		}
		return nil, nil
	}
	var v any = map[string]any{}
	if inputs != nil {
		v = inputs
	}
	if err := withoutRefProblems(s.Validate(v), sensitiveRefs(s.Root(), v)); err != nil {
		return nil, errorf(CodeInvalidInput, ReasonInvalidInputs, "%v", err)
	}
	out, _ := s.Normalize(v, nil).(map[string]any)
	if len(out) == 0 {
		return nil, nil
	}
	return out, checkTypes(typed, out)
}

// readOnly reports whether a Run of an action with traits t is never
// matched by its idempotency key.
func readOnly(t kinds.Traits) bool {
	return t.Effect == kinds.EffectRead || t.Effect == kinds.EffectNone
}

// dedupHash returns the hash of the scope of the idempotency key of req. A
// key of a caller lives in the namespace of the origin principal; an
// internal key in a namespace that no key of a caller can enter.
func dedupHash(req Request, spec kinds.RunSpec) string {
	ns := "caller\x00" + spec.Principal
	if req.Internal != "" {
		ns = "internal"
	}
	if req.KeyScope != "" {
		ns += "\x00" + req.KeyScope
	}
	h := sha256.Sum256([]byte(strings.Join([]string{ns, spec.Target.UID, spec.Action, spec.IdempotencyKey}, "\x00")))
	return hex.EncodeToString(h[:])[:40]
}

// existing returns the Run that the idempotency key of req matches, if any.
// A child of the same parent is replayed whatever its phase; another Run is
// returned unless it ended other than Succeeded. A Run with other inputs is
// a conflict.
func existing(ctx context.Context, tx *store.Tx, req Request, spec kinds.RunSpec, dedup string) (Created, bool, error) {
	page, err := tx.List(ctx, store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Run, Labels: map[string]string{LabelDedup: dedup}})
	if err != nil {
		return Created{}, false, fmt.Errorf("find run by idempotency key: %w", err)
	}
	replay := req.ParentRun != "" && strings.HasPrefix(req.Internal, req.ParentRun+"/")
	var best *Created
	for _, rec := range page.Items {
		c, err := Decode(rec)
		if err != nil {
			return Created{}, false, err
		}
		if c.Spec.DryRun {
			continue
		}
		if !replay && c.Status.Phase.Final() && c.Status.Phase != kinds.PhaseSucceeded {
			continue
		}
		if best == nil || c.Record.Object.Metadata.Name > best.Record.Object.Metadata.Name {
			best = &c
		}
	}
	if best == nil {
		return Created{}, false, nil
	}
	// Sensitive inputs are not compared: the kernel keeps no value of them
	// to compare with.
	var n schema.Node
	if s := req.Render.Inputs(spec.Action); s != nil {
		n = s.Root()
	}
	same, err := sameInputs(blankSensitive(n, best.Spec.Inputs), blankSensitive(n, spec.Inputs))
	if err != nil {
		return Created{}, false, err
	}
	if best.Spec.CallerDir != spec.CallerDir {
		return Created{}, false, errorf(CodeConflict, ReasonInputsChanged, "idempotency key %q belongs to Run %s, which was asked for from another folder", spec.IdempotencyKey, best.Record.Object.Metadata.Name)
	}
	if !same {
		return Created{}, false, errorf(CodeConflict, ReasonInputsChanged, "idempotency key %q belongs to Run %s, which has other inputs", spec.IdempotencyKey, best.Record.Object.Metadata.Name)
	}
	best.Existing = true
	return *best, true, nil
}

// ReasonNoCallerDir fails a Run whose target asks for the folder that it is called from,
// which nobody gave.
const ReasonNoCallerDir = "NoCallerDir"

// ReasonTimeoutTooLong refuses a Run with a timeout that is longer than the action takes.
const ReasonTimeoutTooLong = "TimeoutTooLong"

// ReasonRetryNotIdempotent refuses a retry of a child Run of an orchestrator
// whose action is not idempotent.
const ReasonRetryNotIdempotent = "RetryNotIdempotent"

// prior returns the Run that the key of req matches, as existing does, or
// the child that an earlier Run that its parent redrives reused, as
// redriven does with digest, or refuses a new child of an orchestrator or of a
// Composition, with traits, that noRetry refuses.
func prior(ctx context.Context, tx *store.Tx, req Request, spec kinds.RunSpec, dedup, digest string, traits kinds.Traits) (Created, bool, error) {
	found, ok, err := existing(ctx, tx, req, spec, dedup)
	if err != nil || ok {
		return found, ok, err
	}
	if found, ok, err = redriven(ctx, tx, req, spec, digest); err != nil || ok || !req.Orchestrated && !req.Composed || mayRetry(traits) {
		return found, ok, err
	}
	return Created{}, false, noRetry(ctx, tx, spec, req.Composed || req.Step != "")
}

// noRetry refuses a new child Run, spec, on an action
// that is not idempotent, when an earlier child of the same parent on the
// same target and action failed, was cancelled or expired, or went stale after
// it was invoked. A plugin that orchestrates writes the key as it likes, so the new
// one would run the action again whatever its key. The kernel writes that of a step that it
// runs itself, byKernel, so there only the same step again is.
func noRetry(ctx context.Context, tx *store.Tx, spec kinds.RunSpec, byKernel bool) error {
	step, _ := stepOf(spec)
	runs, err := withLabels(ctx, tx, map[string]string{LabelTarget: spec.Target.UID})
	if err != nil {
		return err
	}
	for _, c := range runs {
		p := c.Status.Phase
		if c.Spec.ParentRun != spec.ParentRun || c.Spec.Action != spec.Action || c.Spec.DryRun ||
			(p != kinds.PhaseFailed && p != kinds.PhaseCancelled && p != kinds.PhaseExpired && (p != kinds.PhaseStale || !c.Status.Invoked)) {
			continue
		}
		if other, _ := stepOf(c.Spec); byKernel && other != step {
			continue
		}
		return errorf(CodeDenied, ReasonRetryNotIdempotent,
			"action %s of %s %s is not idempotent, and Run %s of it, from the same parent, is %s; it is not run again",
			spec.Action, spec.Target.Kind, spec.Target.Name, c.Record.Object.Metadata.Name, p)
	}
	return nil
}

func sameInputs(a, b map[string]any) (bool, error) {
	da, err := jcs.Digest(nilIfEmpty(a))
	if err != nil {
		return false, fmt.Errorf("digest inputs: %w", err)
	}
	db, err := jcs.Digest(nilIfEmpty(b))
	if err != nil {
		return false, fmt.Errorf("digest inputs: %w", err)
	}
	return da == db, nil
}

func nilIfEmpty(m map[string]any) any {
	if len(m) == 0 {
		return nil
	}
	return m
}

// SubjectOf returns what the digest of a Run of action with inputs, and
// for an adopt fromScope, on the target rec, rendered as res, covers.
func SubjectOf(rec store.Record, res *render.Result, action string, inputs map[string]any, fromScope, policyDigest string) (Subject, error) {
	info, ok := actionOf(res, action)
	if !ok {
		return Subject{}, errorf(CodeInvalidInput, ReasonUnknownAction, "%s has no action %s%s", res.Kind.Name(), action, res.Kind.MeantAction(action))
	}
	s := Subject{
		TargetUID:       rec.Object.Metadata.UID,
		Action:          action,
		Inputs:          inputs,
		Effective:       res.Spec,
		Labels:          res.Labels,
		Annotations:     res.Annotations,
		APIContribution: res.APIContribution,
		Refs:            refsOf(res.Rendered),
		Traits:          info.Traits,
		TimeoutMs:       info.TimeoutMs,
		TotalTimeoutMs:  info.TotalTimeoutMs,
		Calls:           res.CallsOf(action),
		SchemaVersion:   res.Kind.APIVersion(),
		SchemaDigest:    res.Kind.SchemaDigest,
		PolicyDigest:    policyDigest,
		FromScope:       fromScope,
	}
	for _, c := range res.Children {
		if s.Composed == nil {
			s.Composed = map[string]string{}
		}
		s.Composed[c.ID] = c.Result.Digest
	}
	if res.Kind.Package != nil {
		s.PluginDigest = res.Kind.Package.Digest
	}
	if len(res.Children) > 0 {
		s.ChildPlugins = map[string]string{}
		addChildPlugins(s.ChildPlugins, res)
	}
	return s, nil
}

// markParent labels rec, when it is a child Run, that req asks for, with its parent and the
// step that it is, and
// one of a Run on a Composition or that resolves a Secret also as that.
func markParent(rec *store.Record, req Request, key string) error {
	if req.ParentRun != "" {
		rec.Object.Metadata.Labels[LabelChildOf] = req.ParentRun
	}
	step := req.Step
	if req.Orchestrated {
		step, _ = stepOf(kinds.RunSpec{IdempotencyKey: key, ParentRun: req.ParentRun})
	}
	// A plugin may name its step as no label can.
	if object.CheckName(step) == nil {
		rec.Object.Metadata.Labels[LabelStep] = step
	}
	if !req.Composed && !req.Resolves {
		return nil
	}
	if req.Composed && req.Resolves {
		return errors.New("create run: a child either resolves a Secret or is a step of a Composition")
	}
	if req.ParentRun == "" || !strings.HasPrefix(key, req.ParentRun+"/") {
		return errors.New("create run: a child Run needs its parent and the key <parentRun>/<id>")
	}
	label := LabelParentRun
	if req.Resolves {
		label = LabelResolvesFor
	}
	rec.Object.Metadata.Labels[label] = req.ParentRun
	return nil
}

// composedStep reports whether name is the converge or the delete of the
// Composition k, which its children derive and which is no action of its
// own.
func composedStep(k *catalog.Kind, name string) bool {
	if k.Composition() == nil || k.Action(name) != nil {
		return false
	}
	lc := k.Lifecycle()
	return name != "" && (name == lc.Converge || name == lc.Delete)
}

// actionOf returns the rendering of action of the object rendered as res:
// one of its actions, or the converge or the delete of a Composition.
func actionOf(res *render.Result, action string) (render.Action, bool) {
	if a, ok := res.Actions[action]; ok {
		return a, true
	}
	if !composedStep(res.Kind, action) {
		return render.Action{}, false
	}
	t, ok := res.Lifecycle[action]
	return render.Action{Traits: t}, ok
}

func describe(rec store.Record) string {
	return rec.Object.Kind + " " + rec.Object.Metadata.Name
}

// encodeRun returns the record of a new Run.
func encodeRun(name string, spec kinds.RunSpec, status kinds.RunStatus, dedup, lifecycle string) (store.Record, error) {
	s, err := toMap(spec)
	if err != nil {
		return store.Record{}, err
	}
	st, err := toMap(status)
	if err != nil {
		return store.Record{}, err
	}
	labels := map[string]string{LabelTarget: spec.Target.UID}
	if dedup != "" {
		labels[LabelDedup] = dedup
	}
	if lifecycle != "" {
		labels[LabelLifecycle] = lifecycle
	}
	obj := object.Object{
		APIVersion: kinds.APIVersion, Kind: kinds.Run,
		Metadata: object.Meta{Name: name, Labels: labels},
		Spec:     s, Status: st,
	}
	return store.Record{Object: obj, Effective: s}, nil
}

// Decode returns the Run that rec holds.
func Decode(rec store.Record) (Created, error) {
	c := Created{Record: rec}
	if err := value.UnmarshalValue(value.Clone(rec.Object.Spec), &c.Spec); err != nil {
		return Created{}, fmt.Errorf("read run %s: %w", rec.Object.Metadata.Name, err)
	}
	if err := value.UnmarshalValue(value.Clone(rec.Object.Status), &c.Status); err != nil {
		return Created{}, fmt.Errorf("read run %s: %w", rec.Object.Metadata.Name, err)
	}
	return c, nil
}

func toMap(v any) (map[string]any, error) {
	data, err := jsonv2.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encode: %w", err)
	}
	m, err := value.Decode(data)
	if err != nil {
		return nil, fmt.Errorf("encode: %w", err)
	}
	out, _ := m.(map[string]any)
	return out, nil
}

// newStatus returns the status of a new Run of action that req asks for.
func newStatus(req Request, digest string, traits kinds.Traits, action string) (kinds.RunStatus, error) {
	status := kinds.RunStatus{Phase: kinds.PhasePending, Attempt: 1, Digest: digest, Traits: traits, Generation: req.Target.Object.Metadata.Generation}
	k := req.Render.Kind
	status.Composition, status.Orchestrator = k.Composition() != nil, k.Orchestrates(action)
	if logs := req.Render.Actions[action].Logs; logs == kinds.LogsEphemeral {
		status.Logs = logs
	}
	if status.Orchestrator || status.Composition {
		d, err := effectiveDigest(req.Render)
		if err != nil {
			return kinds.RunStatus{}, fmt.Errorf("create run: %w", err)
		}
		status.EffectiveDigest = d
	}
	if req.WaitForRefs {
		cond, err := toMap(object.Condition{Type: WaitingForRefs, Status: object.ConditionTrue, LastTransitionTime: req.Now.UTC()})
		if err != nil {
			return kinds.RunStatus{}, err
		}
		status.Conditions = []any{cond}
	}
	return status, nil
}

// lifecycleStep returns the step of the lifecycle lc that action is,
// LifecycleConverge, LifecycleDelete or LifecycleAdopt, or empty. A step
// the request names wins, as the action of an adopt may also be the
// converge or the delete.
func lifecycleStep(named, action string, lc kinds.Lifecycle) string {
	if named != "" || action == "" {
		return named
	}
	switch action {
	case lc.Converge:
		return LifecycleConverge
	case lc.Delete:
		return LifecycleDelete
	case lc.Adopt:
		return LifecycleAdopt
	default:
		return ""
	}
}

// checkWho checks who req says creates the Run and on whose behalf.
func checkWho(req Request) error {
	if err := principal.CheckCreatedBy(req.CreatedBy); err != nil {
		return err
	}
	_, err := principal.Parse(req.Principal.String())
	return err
}

// giveFiles gives the new Run with the UID run the blobs of the files and
// folders that the effective spec of its target holds, and those of the
// objects it refers to, one step away, so that it may read them through
// blob/get and they are kept while it is.
func giveFiles(ctx context.Context, tx *store.Tx, run string, res *render.Result) error {
	digests := heldFiles(res.Spec, res.Files)
	for _, ref := range res.References {
		if ref.Missing {
			continue
		}
		rec, err := tx.Get(ctx, ref.Object.Key())
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return fmt.Errorf("create run: %w", err)
		}
		digests = append(digests, heldFiles(rec.Effective, rec.Files)...)
	}
	slices.Sort(digests)
	for _, d := range slices.Compact(digests) {
		if err := tx.AddBlobRef(ctx, run, d); err != nil {
			return fmt.Errorf("create run: %w", err)
		}
	}
	return nil
}

// heldFiles returns the digests of those of files, the Files of an object,
// that its effective spec holds itself. The others are of the children of a
// Composition, whose Runs are given them.
func heldFiles(spec any, files map[string]any) []string {
	if len(files) == 0 {
		return nil
	}
	held := map[string]bool{}
	var find func(v any)
	find = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if d, ok := x["digest"].(string); ok {
				held[d] = true
			}
			for _, item := range x {
				find(item)
			}
		case []any:
			for _, item := range x {
				find(item)
			}
		}
	}
	find(spec)
	return slices.DeleteFunc(store.FileDigests(files), func(d string) bool { return !held[d] })
}

// maxClientClaim bounds, in characters, the name that a client gives itself.
const maxClientClaim = 128

// clientClaim returns what the MCP client that asked for the Run calls
// itself, cut to its bound and without characters that do not print. A child
// Run has none: a plugin may have asked for it.
func clientClaim(ctx context.Context, req Request) string {
	if req.Surface != principal.MCP || req.ParentRun != "" {
		return ""
	}
	name := []rune(strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, jsonrpc.Client(ctx)))
	return string(name[:min(len(name), maxClientClaim)])
}
