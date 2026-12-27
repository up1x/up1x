package run

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/policy"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
)

// The reasons with which secret/resolve refuses a value that a secret
// source keeps.
const (
	// ReasonSecretSourceNotFound: the source the Secret names is no object
	// of an installed kind.
	ReasonSecretSourceNotFound = "SecretSourceNotFound"
	// ReasonSecretSourceNotImplemented: the kind of the source does not
	// implement the secret source Interface.
	ReasonSecretSourceNotImplemented = "SecretSourceNotImplemented"
	// ReasonSecretSourceNotReady: the source is not Ready, or what it
	// refers to is not ready yet.
	ReasonSecretSourceNotReady = "SecretSourceNotReady"
	// ReasonSecretSourceNotReadOnly: the root files make the action that
	// resolves the value write, and that Run is not judged by Policy.
	ReasonSecretSourceNotReadOnly = "SecretSourceNotReadOnly"
	// ReasonSecretSourceNeedsRoot: the root files make the action that
	// resolves the value need root, and that Run is not judged by Policy.
	ReasonSecretSourceNeedsRoot = "SecretSourceNeedsRoot"
	// ReasonSecretSourceCycle: the source would resolve a value for a Run
	// that already resolves one from it.
	ReasonSecretSourceCycle = "SecretSourceCycle"
	// ReasonSecretSourceFailed: the Run that resolves the value did not
	// succeed.
	ReasonSecretSourceFailed = "SecretSourceFailed"
)

// maxSourceChain is how many Runs that resolve values from secret sources
// may resolve one for another, the Run that needs the first value not
// counted.
const maxSourceChain = MaxDepth

// sourced holds the value that a Run that resolves a Secret gave, for the
// secret/resolve that waits for it.
type sourced struct {
	value string
	given bool
}

// isResolveChild reports whether c resolves the value of a Secret from a
// secret source for another Run.
func isResolveChild(c Created) bool {
	return c.Record.Object.Metadata.Labels[LabelResolvesFor] != ""
}

// sourceError returns a refusal of secret/resolve about the key of the
// Secret se, which the source se.Source keeps.
func sourceError(code jsonrpc.Code, reason string, se *secret.SourceError, format string, args ...any) *jsonrpc.Error {
	msg := fmt.Sprintf("key %s of Secret %s from secret source %s: ", se.Key, se.Secret, se.Source) + fmt.Sprintf(format, args...)
	return jsonrpc.NewError(code, reason, msg)
}

// fromSource resolves the key of the Secret that se names from its secret
// source, for the Run of b, c as it is now: it makes a child Run of the
// action of the secret source Interface on the source, invokes it at once,
// and returns the value it gave and the name of the child, or the error to
// refuse with. The value goes only to the Run of b; the child keeps it
// nowhere.
func (iv *Invoker) fromSource(ctx context.Context, b *binding, c Created, se *secret.SourceError) (secret.Value, string, *jsonrpc.Error, error) {
	child, refused, err := iv.makeResolveChild(ctx, b, c, se)
	if err != nil || refused != nil {
		return secret.Value{}, "", refused, err
	}
	name := child.Record.Object.Metadata.Name
	iv.mu.Lock()
	iv.sourced[name] = &sourced{}
	iv.mu.Unlock()
	defer func() {
		iv.mu.Lock()
		delete(iv.sourced, name)
		iv.mu.Unlock()
	}()
	// The child stops once the invoke that waits for its value has ended,
	// so that no value is resolved for nobody.
	waiting := make(chan struct{})
	defer close(waiting)
	go iv.cancelWith(context.WithoutCancel(ctx), name, b.answered, waiting)
	ended, err := iv.Invoke(ctx, name)
	if se2, ok := errors.AsType[*StartError](err); ok {
		reason, msg := se2.failure()
		ended, err = iv.endChild(ctx, name, Failed, reason, msg)
	} else if err != nil || !ended.Status.Phase.Final() {
		var endErr error
		ended, endErr = iv.endChild(ctx, name, Cancel, "", "the Run that needed the value no longer waits for it")
		err = errors.Join(err, endErr)
	}
	if err != nil {
		return secret.Value{}, name, nil, fmt.Errorf("resolve key %s of Secret %s from %s: %w", se.Key, se.Secret, se.Source, err)
	}
	iv.mu.Lock()
	got := iv.sourced[name]
	iv.mu.Unlock()
	if ended.Status.Phase != kinds.PhaseSucceeded || got == nil || !got.given {
		return secret.Value{}, name, childFailed(se, ended), nil
	}
	return secret.NewValue([]byte(got.value)), name, nil, nil
}

// cancelWith cancels the Run named name once parent is closed, as soon as
// it is being invoked, until done is closed.
func (iv *Invoker) cancelWith(ctx context.Context, name string, parent, done <-chan struct{}) {
	select {
	case <-parent:
	case <-done:
		return
	}
	for !iv.Cancel(ctx, name) {
		select {
		case <-done:
			return
		case <-time.After(cancelRetry):
		}
	}
}

// cancelRetry is how often cancelWith tries to cancel a Run that is not
// being invoked yet.
const cancelRetry = 10 * time.Millisecond

// childFailed returns the refusal of secret/resolve for the child Run c,
// which did not give the value.
func childFailed(se *secret.SourceError, c Created) *jsonrpc.Error {
	code := jsonrpc.CodeInternalError
	if c.Status.Error != nil && c.Status.Error.Code != 0 {
		code = jsonrpc.Code(c.Status.Error.Code)
	}
	what := string(c.Status.Phase)
	if c.Status.Error != nil && c.Status.Error.Message != "" {
		what += ": " + c.Status.Error.Message
	}
	e := sourceError(code, ReasonSecretSourceFailed, se, "Run %s is %s", c.Record.Object.Metadata.Name, what)
	details := map[string]any{"run": c.Record.Object.Metadata.Name, "phase": string(c.Status.Phase)}
	if c.Status.Error != nil && c.Status.Error.Reason != "" {
		details["reason"] = c.Status.Error.Reason
	}
	e.Data.Details = details
	return e
}

// makeResolveChild checks the source of se and makes, within one
// transaction, the child Run of c, the Run of b, that resolves its key there,
// judged as its parent was and Running, or returns the error to refuse
// with. No child is made when it is refused.
func (iv *Invoker) makeResolveChild(ctx context.Context, b *binding, c Created, se *secret.SourceError) (Created, *jsonrpc.Error, error) {
	cat := iv.catalog.Load()
	if cat == nil {
		return Created{}, jsonrpc.NewError(jsonrpc.CodeWaiting, ConditionWorkspaceNotLoaded, ErrWorkspaceNotLoaded.Error()), nil
	}
	if iv.opts.Env == nil {
		return Created{}, sourceError(jsonrpc.CodeInternalError, ReasonSecretSourceFailed, se, "this kernel resolves no values from secret sources"), nil
	}
	iface, action, err := cat.SecretSource()
	if err != nil {
		return Created{}, nil, fmt.Errorf("resolve from a secret source: %w", err)
	}
	kindName, objName, _ := strings.Cut(se.Source, "/")
	k, err := render.KindNamed(cat, kindName)
	if err != nil {
		return Created{}, sourceError(jsonrpc.CodeNotFound, ReasonSecretSourceNotFound, se, "%v", err), nil
	}
	im := k.Implementation(iface)
	if im == nil {
		return Created{}, sourceError(jsonrpc.CodeInvalidInput, ReasonSecretSourceNotImplemented, se,
			"kind %s does not implement %s", k.Name(), iface.InterfaceName()), nil
	}
	src := source{kind: k, name: objName, action: im.Actions[action]}
	var child Created
	var refused *jsonrpc.Error
	err = iv.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		now, err := Get(ctx, tx, b.run)
		if err != nil {
			return err
		}
		if e, ok := errors.AsType[*Error](b.makesNoChild(now)); ok {
			refused = sourceError(jsonrpc.Code(e.Code), e.Reason, se, "%s", e.Message)
			return nil
		}
		child, refused, err = iv.resolveChildIn(ctx, tx, c, se, src)
		return err
	})
	if err != nil {
		return Created{}, nil, fmt.Errorf("resolve key %s of Secret %s from %s: %w", se.Key, se.Secret, se.Source, err)
	}
	return child, refused, nil
}

// source is the object that keeps the value of a Secret, and the action of
// its kind that resolves it.
type source struct {
	kind   *catalog.Kind
	name   string
	action string
}

// resolveChildIn makes, within tx, the child Run of the Run c that resolves
// the key of se from src, or returns the error to refuse with.
func (iv *Invoker) resolveChildIn(ctx context.Context, tx *store.Tx, c Created, se *secret.SourceError, src source) (Created, *jsonrpc.Error, error) {
	now := iv.opts.Now()
	k := src.kind
	rec, err := tx.Get(ctx, object.Key{APIVersion: k.APIVersion(), Kind: k.Names.Kind, Namespace: object.DefaultNamespace, Name: src.name})
	if errors.Is(err, store.ErrNotFound) {
		return Created{}, sourceError(jsonrpc.CodeNotFound, ReasonSecretSourceNotFound, se, "no %s %s", k.Name(), src.name), nil
	}
	if err != nil {
		return Created{}, nil, err
	}
	if !render.ConditionTrue(rec.Object, render.ConditionReady) {
		return Created{}, notReady(se, "it is not Ready"), nil
	}
	if refused, err := sourceChain(ctx, tx, c, rec, se); err != nil || refused != nil {
		return Created{}, refused, err
	}
	env, err := iv.opts.Env(ctx, tx)
	if err != nil {
		return Created{}, nil, err
	}
	res, err := env.on(rec.Object.Metadata.UID).Render(ctx, rec)
	switch {
	case render.Reason(err) == render.ReasonRefsNotReady:
		return Created{}, notReady(se, err.Error()), nil
	case err != nil:
		return Created{}, sourceError(jsonrpc.CodeInvalidInput, ReasonSecretSourceFailed, se, "it does not render: %v", err), nil
	}
	a, ok := actionOf(res, src.action)
	if !ok {
		return Created{}, nil, fmt.Errorf("resolve from %s: it has no rendering of action %s", se.Source, src.action)
	}
	if refused := heavierThanRead(se, a.Traits.Complete(), src); refused != nil {
		return Created{}, refused, nil
	}
	p, err := principal.Parse(c.Spec.Principal)
	if err != nil {
		return Created{}, nil, err
	}
	parent := c.Record.Object.Metadata.Name
	// Each call has a key of its own, so that no key ever replays a child
	// that resolved a value before.
	n, err := countResolveChildren(ctx, tx, parent)
	if err != nil {
		return Created{}, nil, err
	}
	child, err := Create(ctx, tx, Request{
		Target: rec, Render: res, Action: src.action,
		Inputs:   map[string]any{"secret": se.Secret, "key": se.Key},
		Internal: fmt.Sprintf("%s/secret/%s/%s/%d", parent, se.Secret, se.Key, n+1), ParentRun: parent, Resolves: true,
		Principal: p, CreatedBy: principal.Kernel, Surface: principal.Surface(c.Spec.Surface), OnBehalfOf: c.Spec.OnBehalfOf,
		Depth: ChildDepth(c.Spec.Depth, true), PolicyDigest: env.Policies.Digest(), Now: now,
	})
	if e, ok := errors.AsType[*Error](err); ok {
		return Created{}, sourceError(jsonrpc.Code(e.Code), ReasonSecretSourceFailed, se, "%s", e.Message), nil
	}
	if err != nil {
		return Created{}, nil, err
	}
	// The child inherits the decision about its parent: it is not judged
	// again, and asks for no approval.
	if _, err := Judge(ctx, tx, &child, policy.Decision{}, nil, now); err != nil {
		return Created{}, nil, err
	}
	// It only reads, so it takes no lease.
	return child, nil, Begin(ctx, tx, &child, nil, now)
}

// countResolveChildren returns how many child Runs resolved values for the
// Run named parent so far.
func countResolveChildren(ctx context.Context, tx *store.Tx, parent string) (int, error) {
	opts := store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Run, Labels: map[string]string{LabelResolvesFor: parent}}
	n := 0
	for {
		page, err := tx.List(ctx, opts)
		if err != nil {
			return 0, fmt.Errorf("list the child Runs of %s: %w", parent, err)
		}
		n += len(page.Items)
		if page.Continue == "" {
			return n, nil
		}
		opts.Continue = page.Continue
	}
}

// notReady returns the refusal of a source of se that is not ready yet.
func notReady(se *secret.SourceError, why string) *jsonrpc.Error {
	e := sourceError(jsonrpc.CodeWaiting, ReasonSecretSourceNotReady, se, "%s", why)
	e.Data.Retryable = true
	return e
}

// heavierThanRead returns the refusal of the action of src, whose
// effective traits are traits, when they are heavier than a Run that is
// not judged may be.
func heavierThanRead(se *secret.SourceError, traits kinds.Traits, src source) *jsonrpc.Error {
	switch {
	case traits.Effect == kinds.EffectWrite:
		return sourceError(jsonrpc.CodeDenied, ReasonSecretSourceNotReadOnly, se,
			"the root files make action %s of %s write, and a Run that resolves a Secret is not judged by Policy", src.action, src.kind.Name())
	case traits.Privilege == kinds.PrivilegeRoot:
		return sourceError(jsonrpc.CodeDenied, ReasonSecretSourceNeedsRoot, se,
			"the root files make action %s of %s need root, and a Run that resolves a Secret is not judged by Policy", src.action, src.kind.Name())
	}
	return nil
}

// sourceChain refuses to resolve from the source rec for the Run c when
// c, or a Run it resolves a value for, already resolves one from rec, or
// when the chain of such Runs is too long.
func sourceChain(ctx context.Context, tx *store.Tx, c Created, rec store.Record, se *secret.SourceError) (*jsonrpc.Error, error) {
	for n := 0; isResolveChild(c); n++ {
		if c.Spec.Target.UID == rec.Object.Metadata.UID {
			return sourceError(jsonrpc.CodeDenied, ReasonSecretSourceCycle, se,
				"Run %s already resolves a value from it", c.Record.Object.Metadata.Name), nil
		}
		if n >= maxSourceChain-1 {
			return sourceError(jsonrpc.CodeDenied, ReasonSecretSourceCycle, se,
				"at most %d Runs resolve values from secret sources one for another", maxSourceChain), nil
		}
		parent, err := Get(ctx, tx, c.Record.Object.Metadata.Labels[LabelResolvesFor])
		if err != nil {
			return nil, fmt.Errorf("read the Run that run %s resolves for: %w", c.Record.Object.Metadata.Name, err)
		}
		c = parent
	}
	return nil, nil
}

// endChild ends the child Run named name, which resolves a value, with the
// event e, the reason and the message, unless it has ended already.
func (iv *Invoker) endChild(ctx context.Context, name string, e Event, reason, msg string) (Created, error) {
	var c Created
	// What happens to the child is written even when the kernel stops.
	ctx = context.WithoutCancel(ctx)
	err := iv.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		var err error
		if c, err = Get(ctx, tx, name); err != nil || c.Status.Phase.Final() {
			return err
		}
		return endResolveChild(ctx, tx, &c, e, reason, msg, iv.opts.Now())
	})
	if err == nil {
		iv.forgetMasker(name)
	}
	return c, err
}

// endResolveChild ends c, a child Run that resolves a value, with the
// event e, the reason and the message.
func endResolveChild(ctx context.Context, tx *store.Tx, c *Created, e Event, reason, msg string, now time.Time) error {
	if c.Status.Phase == kinds.PhaseUnknown {
		// Nobody waits for it to run again.
		e, reason = RetriesExhausted, ""
	}
	if err := c.Advance(e, "", msg, now); err != nil {
		return err
	}
	if reason != "" {
		c.Status.Error.Reason = reason
	}
	return c.Save(ctx, tx)
}

// learnValue makes the Masker of b, the binding of a child Run that
// resolves a value, mask the value that res gives, before the kernel
// writes anything of the Run.
func (iv *Invoker) learnValue(b *binding, res plugin.InvokeResult, callErr error) {
	if !b.resolves || callErr != nil {
		return
	}
	if v, ok := res.Outputs[catalog.SecretSourceOutput].(string); ok {
		b.masker.Add(v)
		b.mu.Lock()
		b.learned = true
		b.mu.Unlock()
	}
}

// withheldLog is what a child Run that resolves a value and gave none
// writes instead of its log.
const withheldLog = "the log of this Run is withheld: it gave no value, so what it wrote may hold one that cannot be masked\n"

// withholdLog replaces the log that b, the binding of a child Run that
// resolves a value, holds with withheldLog when the kernel never learned
// the value, so that a value it wrote is never stored unmasked.
func withholdLog(b *binding) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.resolves || b.learned {
		return
	}
	held := false
	for _, text := range b.partial {
		held = held || text != ""
	}
	b.partial = nil
	if held {
		b.partial = map[string]string{"stdout": withheldLog}
	}
}

// keepValue hands the value in outputs, the outputs of the child Run of b
// that resolves a value, to the secret/resolve that waits for it, and
// returns the outputs without it.
func (iv *Invoker) keepValue(b *binding, outputs map[string]any) map[string]any {
	v, ok := outputs[catalog.SecretSourceOutput].(string)
	iv.mu.Lock()
	if s := iv.sourced[b.run]; s != nil && ok {
		s.value, s.given = v, true
	}
	iv.mu.Unlock()
	out := maps.Clone(outputs)
	delete(out, catalog.SecretSourceOutput)
	return out
}
