package run

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
)

// SecretValues opens the values of Secrets. *secret.Values is one.
type SecretValues interface {
	Read(ctx context.Context, secret object.Key, key string) (secret.Value, error)
}

// The reasons with which secret/resolve refuses.
const (
	// ReasonSecretNotReferenced: neither the target of the Run nor an
	// object it refers to directly holds the reference.
	ReasonSecretNotReferenced = "SecretNotReferenced"
	// ReasonPrivilegeSecret: the reference is held only by a field marked
	// x-up1x-privilege-secret of an object that is not the place where the
	// Run raises its privileges, or the Run does not run with privilege
	// root.
	ReasonPrivilegeSecret = "PrivilegeSecret"
	// ReasonSecretNotGranted: on a server, nobody who may use the Secret
	// applied the object as it refers to it.
	ReasonSecretNotGranted = "SecretNotGranted"
	// ReasonSecretNotFound: no Secret has the name of the reference.
	ReasonSecretNotFound = "SecretNotFound"
	// ReasonSecretKeyNotDeclared: the Secret does not declare the key.
	ReasonSecretKeyNotDeclared = "SecretKeyNotDeclared"
	// ReasonSecretValueNotSet: the Secret has no value for the key yet.
	ReasonSecretValueNotSet = "SecretValueNotSet"
	// ReasonSecretKeyUnavailable: the key of the store cannot be read.
	ReasonSecretKeyUnavailable = "SecretKeyUnavailable"
	// ReasonSecretValueUnreadable: the stored value of the key cannot be
	// read or opened, such as a sealed value that is damaged.
	ReasonSecretValueUnreadable = "SecretValueUnreadable"
)

// secretFound is where a reference to the key of a Secret was found.
type secretFound struct {
	// via and viaField are the object that the target refers to and holds
	// the reference, and the field of the target that refers to it; via is
	// nil when the target holds the reference itself. For a step that got it from
	// the Run that made it, via is the object or the Run that holds it, or the Run of the
	// step that gave it, and viaField the input of the step.
	via      *store.AuditTarget
	viaField string
	field    string
}

// resolveSecret answers secret/resolve: the value of a key of a Secret that
// the target of the Run, or an object the target refers to directly,
// refers to. A value that a secret source keeps is resolved by a child Run
// on the source (fromSource). Every call is recorded in the audit log,
// without the value. The Run masks the value from then on.
func (iv *Invoker) resolveSecret(ctx context.Context, inst *plugin.Instance, p plugin.SecretResolveParams) (any, error) {
	b, err := iv.binding(inst, p.RunToken)
	if err != nil {
		return nil, err
	}
	if p.Privilege {
		if p.Secret != "" || p.Key != "" {
			return nil, jsonrpc.NewError(jsonrpc.CodeInvalidParams, "InvalidParams", "secret/resolve names either a reference {secret, key} or privilege, not both")
		}
		return iv.resolvePrivilege(ctx, b)
	}
	// The password of its own Run, which the user let run as root, needs none.
	if err := mayCall(inst, permissionSecretResolve, plugin.MethodSecretResolve); err != nil {
		return nil, err
	}
	if p.Key == "" || object.CheckName(p.Secret) != nil || utf8.RuneCountInString(p.Key) > kinds.MaxSecretKey {
		return nil, iv.refuseSecretRef(ctx, b)
	}
	c, found, refused, err := iv.findSecretRef(ctx, b, p.Secret, p.Key)
	if err != nil {
		return nil, err
	}
	var val secret.Value
	var se *secret.SourceError
	var child string
	if refused == nil {
		val, se, refused = iv.readSecret(ctx, p.Secret, p.Key)
	}
	if se != nil {
		if val, child, refused, err = iv.fromSource(ctx, b, c, se); err != nil {
			return nil, err
		}
	}
	entry := c.auditEntry()
	entry.Phase, entry.Reason = "", ""
	entry.SecretResolve = &store.AuditSecretResolve{
		Secret: p.Secret, Key: p.Key,
		Via: found.via, ViaField: found.viaField, Field: found.field,
	}
	if se != nil {
		entry.SecretResolve.Source, entry.SecretResolve.SourceRun = se.Source, child
	}
	if refused != nil {
		// What was not given need not come from a spec: the plugin may have put
		// a value where a name belongs.
		entry.SecretResolve.Secret, entry.SecretResolve.Key = b.masker.String(p.Secret), b.masker.String(p.Key)
		entry.SecretResolve.Refused = refused.Reason()
	}
	// The call may have waited for a child Run: what it did is recorded
	// even when the kernel stops meanwhile.
	err = iv.opts.Store.Tx(context.WithoutCancel(ctx), func(tx *store.Tx) error {
		_, err := tx.AppendAudit(ctx, entry)
		return err
	})
	if err != nil {
		// A value whose use cannot be recorded is not given.
		return nil, fmt.Errorf("record secret/resolve of run %s: %w", b.run, err)
	}
	if refused != nil {
		return nil, refused
	}
	b.masker.Add(string(val.Bytes()))
	return plugin.SecretResolveResult{Value: string(val.Bytes())}, nil
}

// refuseSecretRef refuses a call of secret/resolve by the Run of b that names no
// Secret or key there can be. The audit log records that, without what the call
// named: it may be megabytes long, or anything else but a name.
func (iv *Invoker) refuseSecretRef(ctx context.Context, b *binding) error {
	refused := jsonrpc.NewError(jsonrpc.CodeInvalidParams, "InvalidParams",
		fmt.Sprintf("secret/resolve names a reference {secret, key}: the name of a Secret, and a key of at most %d characters", kinds.MaxSecretKey))
	err := iv.opts.Store.Tx(context.WithoutCancel(ctx), func(tx *store.Tx) error {
		c, err := Get(ctx, tx, b.run)
		if err != nil {
			return err
		}
		entry := c.auditEntry()
		entry.Phase, entry.Reason = "", ""
		entry.SecretResolve = &store.AuditSecretResolve{Refused: refused.Reason()}
		_, err = tx.AppendAudit(ctx, entry)
		return err
	})
	if err != nil {
		return fmt.Errorf("record secret/resolve of run %s: %w", b.run, err)
	}
	return refused
}

// findSecretRef looks for the reference {name, key} in the effective spec
// of the target of the Run of b, as the invoke sent it, and then in the
// effective specs of the objects the target refers to directly through
// fields with x-up1x-ref, slots included. The references these objects
// hold to further objects are not followed. The temporary Secrets of the
// Run itself, which its sensitive inputs and secret Inputs made, are found
// too, and what a step got from the Run that made it (passedOn). One that a
// sensitive input holds is not found in another object, nor as the password of
// a privilege: whoever chose the input would get what is there for up1x alone,
// such as the key of a Host. It returns the Run, where the
// reference was found, and the error to refuse with when it may not be
// resolved.
func (iv *Invoker) findSecretRef(ctx context.Context, b *binding, name, key string) (Created, secretFound, *jsonrpc.Error, error) {
	cat := iv.catalog.Load()
	if cat == nil {
		return Created{}, secretFound{}, nil, jsonrpc.NewError(jsonrpc.CodeWaiting, ConditionWorkspaceNotLoaded, ErrWorkspaceNotLoaded.Error())
	}
	var c Created
	var found secretFound
	var refused *jsonrpc.Error
	err := iv.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		var err error
		if c, err = Get(ctx, tx, b.run); err != nil {
			return err
		}
		m := refMatcher{name: name, key: key}
		tg := b.target
		input, err := iv.inputWith(ctx, tx, c, &m)
		if err != nil {
			return err
		}
		if b.privilege != nil && input == "" {
			m.placeUID = b.privilege.placeUID
		}
		if field, ok := m.match(tg.kind, tg.rec.Effective, tg.rec.Object.Metadata.UID); ok {
			found = secretFound{field: field}
			refused, err = iv.notGranted(ctx, tx, tg.rec, tg.holder, nil, name)
			return err
		}
		var ok bool
		if input == "" {
			if found, ok, err = oneHop(ctx, tx, cat, tg.rec, &m); err != nil {
				return err
			}
		}
		if ok {
			refused, err = iv.notGranted(ctx, tx, tg.rec, tg.holder, found.via, name)
			return err
		}
		// The temporary Secrets of the Run: those of its sensitive inputs
		// and of the answers to its secret Inputs.
		if key == kinds.DefaultSecretKey {
			field, own, err := temporarySecret(ctx, tx, b.run, b.runUID, name)
			if err != nil || own {
				found = secretFound{field: field}
				return err
			}
		}
		if found, refused, ok, err = iv.passedOn(ctx, tx, c, input, &m); err != nil || ok {
			return err
		}
		refused = m.refusal(tg)
		if input != "" && !m.privileged {
			refused = jsonrpc.NewError(jsonrpc.CodeDenied, ReasonSecretNotReferenced,
				fmt.Sprintf("input %s refers to key %s of Secret %s, which the spec of %s/%s does not, nor, for a step, the object or the Run whose step it is, nor a secret output of a step before it; refer to it there, or give the value itself",
					input, key, name, strings.ToLower(tg.kind.Names.Kind), tg.rec.Object.Metadata.Name))
		}
		return nil
	})
	if err != nil {
		return Created{}, secretFound{}, nil, fmt.Errorf("secret/resolve of run %s: %w", b.run, err)
	}
	return c, found, refused, nil
}

// inputWith returns the JSON Pointer of the sensitive input of the Run c that is the
// reference of m, or "".
func (iv *Invoker) inputWith(ctx context.Context, tx *store.Tx, c Created, m *refMatcher) (string, error) {
	at, ok := refIn(c.Spec.Inputs, []render.SecretRef{{Secret: m.name, Key: m.key}}, "")
	if !ok || iv.opts.Env == nil {
		return "", nil
	}
	env, err := iv.opts.Env(ctx, tx)
	if err != nil {
		return "", err
	}
	v, err := lookIn(ctx, tx, env, c)
	if err != nil || v.res == nil {
		// Its target changed since, so nothing tells whether the input is a sensitive one.
		return at, err
	}
	s := v.res.Inputs(c.Spec.Action)
	if s == nil {
		return "", nil
	}
	for _, g := range givenRefs(s.Root(), c.Spec.Inputs) {
		if g.secret == m.name && g.key == m.key {
			return g.ptr, nil
		}
	}
	return "", nil
}

// passedOn looks for the reference of m where the Run c, whose sensitive input at input
// holds it unless that is "", got it from when c is a step: in the effective spec of the object
// whose action has the step, as the step read it, as the temporary Secret of a sensitive
// input of the Run of that action, or among what an earlier step of that Run gave (heldBy).
// That Run may in turn be a step that got it so. The password
// of a privilege is not passed on. It returns where it was found, the error to refuse with,
// and whether it was found.
func (iv *Invoker) passedOn(ctx context.Context, tx *store.Tx, c Created, input string, m *refMatcher) (secretFound, *jsonrpc.Error, bool, error) {
	none := func(err error) (secretFound, *jsonrpc.Error, bool, error) { return secretFound{}, nil, false, err }
	found := secretFound{viaField: "/spec/inputs" + input}
	above := refMatcher{name: m.name, key: m.key}
	defer func() { m.privileged = m.privileged || above.privileged }()
	for input != "" && isStep(c) {
		var err error
		if c, err = Get(ctx, tx, c.Spec.ParentRun); err != nil {
			return none(err)
		}
		env, err := iv.opts.Env(ctx, tx)
		if err != nil {
			return none(err)
		}
		v, err := lookIn(ctx, tx, env, c)
		if err != nil {
			return none(err)
		}
		if v, err = judgedView(ctx, tx, c, v); err != nil || v.res == nil {
			return none(err)
		}
		if field, ok := above.match(v.res.Kind, v.res.Spec, ""); ok {
			found.via, found.field = auditTargetOf(v.rec.Object), field
			holder, err := TopParent(ctx, tx, v.rec)
			if err != nil {
				return none(err)
			}
			refused, err := iv.notGranted(ctx, tx, v.rec, holder, nil, m.name)
			return found, refused, true, err
		}
		if in, refused, ok, err := iv.heldBy(ctx, tx, env.Catalog, c, m); err != nil || ok {
			found.via, found.field = in.via, in.field
			return found, refused, ok, err
		}
		if input, err = iv.inputWith(ctx, tx, c, m); err != nil {
			return none(err)
		}
	}
	return none(nil)
}

// heldBy looks for the reference of m in the Run c of an action with steps: as the temporary
// Secret of a sensitive input of c, and among the sensitive outputs of the steps of c
// that succeeded, those that c reuses of the Runs it retries too. One in any other output may be
// what a program wrote, so it does not count. The Secret that the kernel keeps for such an output
// was made by the step, and takes no grant; one that the target of the step refers to itself is
// one granted to that target. It returns where it was found, the error to refuse with, and
// whether it was found.
func (iv *Invoker) heldBy(ctx context.Context, tx *store.Tx, cat *catalog.Catalog, c Created, m *refMatcher) (secretFound, *jsonrpc.Error, bool, error) {
	none := func(err error) (secretFound, *jsonrpc.Error, bool, error) { return secretFound{}, nil, false, err }
	if run := c.Record.Object; m.key == kinds.DefaultSecretKey {
		field, own, err := temporarySecret(ctx, tx, run.Metadata.Name, run.Metadata.UID, m.name)
		if err != nil {
			return none(err)
		}
		if own && strings.HasPrefix(field, "/spec/inputs/") {
			return secretFound{via: auditTargetOf(run), field: field}, nil, true, nil
		}
	}
	chain, err := redrives(ctx, tx, c)
	if err != nil {
		return none(err)
	}
	steps, err := earlierCalls(ctx, tx, append([]string{c.Record.Object.Metadata.Name}, chain...))
	if err != nil {
		return none(err)
	}
	for _, id := range slices.Sorted(maps.Keys(steps)) {
		step := steps[id]
		if step.Status.Phase != kinds.PhaseSucceeded || !isStep(step) {
			continue
		}
		given := givenOutputs(cat, step)
		i := slices.IndexFunc(given, func(g givenRef) bool { return g.secret == m.name && g.key == m.key })
		if i < 0 {
			continue
		}
		t := step.Spec.Target
		rec, err := tx.Get(ctx, object.Key{APIVersion: t.APIVersion, Kind: t.Kind, Namespace: object.DefaultNamespace, Name: t.Name})
		if errors.Is(err, store.ErrNotFound) || err == nil && rec.Object.Metadata.UID != t.UID {
			continue
		}
		if err != nil {
			return none(err)
		}
		found := secretFound{via: auditTargetOf(step.Record.Object), field: "/status/outputs" + given[i].ptr}
		if m.key == kinds.DefaultSecretKey {
			if kept, _, err := keepsOutput(ctx, tx, rec.Object, given[i].ptr, m.name); err != nil || kept {
				return found, nil, kept, err
			}
		}
		holder, err := TopParent(ctx, tx, rec)
		if err != nil {
			return none(err)
		}
		refused, err := iv.notGranted(ctx, tx, rec, holder, nil, m.name)
		return found, refused, true, err
	}
	return none(nil)
}

// givenOutputs returns the references to Secrets among the sensitive outputs of the Run c, of
// a kind that cat holds.
func givenOutputs(cat *catalog.Catalog, c Created) []givenRef {
	k, err := cat.ForObject(c.Spec.Target.APIVersion, c.Spec.Target.Kind)
	if err != nil {
		return nil
	}
	s := k.Outputs(c.Spec.Action)
	if s == nil {
		return nil
	}
	return givenRefs(s.Root(), c.Status.Outputs)
}

// auditTargetOf returns how the audit log names o.
func auditTargetOf(o object.Object) *store.AuditTarget {
	return &store.AuditTarget{APIVersion: o.APIVersion, Kind: o.Kind, Name: o.Metadata.Name}
}

// isStep reports whether c is a step that the kernel runs, of an action of a Composition or one
// that takes its steps from the spec.
func isStep(c Created) bool {
	return c.Spec.CreatedBy == principal.Kernel && c.Record.Object.Metadata.Labels[LabelStep] != ""
}

// notGranted returns the error with which a server refuses the Secret named name
// to a Run on target, which refers to it itself or, unless via is nil, through
// that object, or nil when it is granted: store.Record.Granted of holder,
// TopParent of target, says so. A local kernel, which has no Roles, refuses none.
func (iv *Invoker) notGranted(ctx context.Context, from Getter, target, holder store.Record, via *store.AuditTarget, name string) (*jsonrpc.Error, error) {
	if !iv.opts.Serve {
		return nil, nil
	}
	by, through := "", ""
	if via != nil {
		ref := render.ObjectRef{APIVersion: via.APIVersion, Kind: via.Kind, Name: via.Name}
		of, err := from.Get(ctx, ref.Key())
		if err == nil {
			of, err = TopParent(ctx, from, of)
		}
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		if of.Object.Metadata.UID != holder.Object.Metadata.UID {
			by, through = ref.String(), fmt.Sprintf(" through %s %s", via.Kind, via.Name)
		}
	}
	if holder.Granted[by][name] {
		return nil, nil
	}
	return jsonrpc.NewError(jsonrpc.CodeDenied, ReasonSecretNotGranted,
		fmt.Sprintf("nobody who may use Secret %s applied %s %s since it refers to it%s; have someone who may apply it again",
			name, target.Object.Kind, target.Object.Metadata.Name, through)), nil
}

// refMatcher finds the reference {name, key} in effective specs.
type refMatcher struct {
	name, key string
	// privileged is set once the reference was seen in a field marked
	// x-up1x-privilege-secret.
	privileged bool
	// placeUID is the UID of the object where the Run, which runs with
	// privilege root, raises its privileges: its field marked
	// x-up1x-privilege-secret may be resolved.
	placeUID string
}

// match returns the field of spec, of the kind k and of the object whose
// UID is uid, that holds the reference: a field not marked
// x-up1x-privilege-secret, or one so marked when the object is the place
// of the Run.
func (m *refMatcher) match(k *catalog.Kind, spec map[string]any, uid string) (string, bool) {
	for _, r := range render.SecretRefs(k, spec) {
		if r.Secret != m.name || r.Key != m.key {
			continue
		}
		if !r.Privilege || (m.placeUID != "" && uid == m.placeUID) {
			return r.Path, true
		}
		m.privileged = true
	}
	return "", false
}

// refusal returns the error with which a reference that was not found is
// refused.
func (m *refMatcher) refusal(tg target) *jsonrpc.Error {
	if m.privileged {
		// Only an executing Run with privilege root, whose obligations are
		// met and whose place is the object that owns the field, may
		// resolve it.
		return jsonrpc.NewError(jsonrpc.CodeDenied, ReasonPrivilegeSecret,
			fmt.Sprintf("the reference to key %s of Secret %s is the password of a privilege, which only a Run with privilege root that raises its privileges on the object holding it may resolve", m.key, m.name))
	}
	return jsonrpc.NewError(jsonrpc.CodeDenied, ReasonSecretNotReferenced,
		fmt.Sprintf("neither %s/%s nor an object it refers to directly holds a reference to key %s of Secret %s",
			strings.ToLower(tg.kind.Names.Kind), tg.rec.Object.Metadata.Name, m.key, m.name))
}

// oneHop looks for the reference of m in the effective specs of the
// objects that target refers to through fields with x-up1x-ref, as its
// last rendering found them.
func oneHop(ctx context.Context, tx *store.Tx, cat *catalog.Catalog, target store.Record, m *refMatcher) (secretFound, bool, error) {
	rendered, _, err := render.ReadRendered(target)
	if err != nil {
		return secretFound{}, false, err
	}
	for _, ref := range rendered.References {
		if (ref.Via != render.ViaRef && ref.Via != render.ViaSlot) || ref.Missing ||
			(ref.Object.APIVersion == kinds.APIVersion && ref.Object.Kind == kinds.Secret) {
			continue
		}
		rec, err := tx.Get(ctx, ref.Object.Key())
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return secretFound{}, false, err
		}
		if ref.UID != "" && rec.Object.Metadata.UID != ref.UID {
			// Another object of that name now: not the one the target
			// refers to.
			continue
		}
		k, err := cat.ForObject(ref.Object.APIVersion, ref.Object.Kind)
		if err != nil {
			continue
		}
		if field, ok := m.match(k, rec.Effective, rec.Object.Metadata.UID); ok {
			return secretFound{
				via:      &store.AuditTarget{APIVersion: ref.Object.APIVersion, Kind: ref.Object.Kind, Name: ref.Object.Name},
				viaField: ref.Path, field: field,
			}, true, nil
		}
	}
	return secretFound{}, false, nil
}

// readSecret opens the value of key of the Secret named name. It returns
// the *secret.SourceError of a declared key whose value a secret source
// keeps, or the error to refuse with.
func (iv *Invoker) readSecret(ctx context.Context, name, key string) (secret.Value, *secret.SourceError, *jsonrpc.Error) {
	if iv.opts.Secrets == nil {
		return secret.Value{}, nil, jsonrpc.NewError(jsonrpc.CodeInternalError, ReasonSecretKeyUnavailable, "this kernel keeps no values of Secrets")
	}
	val, err := iv.opts.Secrets.Read(ctx, object.Key{Namespace: object.DefaultNamespace, Name: name}, key)
	if err == nil {
		return val, nil, nil
	}
	_, isKey := errors.AsType[*secret.KeyError](err)
	if se, ok := errors.AsType[*secret.SourceError](err); ok {
		return val, se, nil
	}
	switch {
	case errors.Is(err, store.ErrNotFound):
		return val, nil, jsonrpc.NewError(jsonrpc.CodeNotFound, ReasonSecretNotFound, fmt.Sprintf("Secret %s not found", name))
	case errors.Is(err, secret.ErrUndeclaredKey):
		return val, nil, jsonrpc.NewError(jsonrpc.CodeNotFound, ReasonSecretKeyNotDeclared, err.Error())
	case errors.Is(err, secret.ErrNoValue):
		return val, nil, jsonrpc.NewError(jsonrpc.CodeNotFound, ReasonSecretValueNotSet, err.Error())
	case isKey:
		return val, nil, jsonrpc.NewError(jsonrpc.CodeInternalError, ReasonSecretKeyUnavailable, err.Error())
	}
	return val, nil, jsonrpc.NewError(jsonrpc.CodeInternalError, ReasonSecretValueUnreadable, fmt.Sprintf("open key %s of Secret %s", key, name))
}

// maskSecrets answers secret/mask: the Run masks the values from now on.
func (iv *Invoker) maskSecrets(inst *plugin.Instance, p plugin.SecretMaskParams) (any, error) {
	b, err := iv.binding(inst, p.RunToken)
	if err != nil {
		return nil, err
	}
	for _, v := range p.Values {
		b.masker.Add(v)
	}
	return plugin.Empty{}, nil
}

// forgetMasker drops the Masker of the Run named name. The Masker of a Run
// lives as long as the Run is invoked or may be invoked again, so that
// what an earlier attempt resolved stays masked.
func (iv *Invoker) forgetMasker(name string) {
	iv.mu.Lock()
	delete(iv.maskers, name)
	iv.mu.Unlock()
}

// SweepMaskers drops the Masker of each Run that is not being invoked and
// has ended or is gone, however it ended: cancelled, its unknown outcome
// answered or expired, or deleted.
func (iv *Invoker) SweepMaskers(ctx context.Context) error {
	iv.mu.Lock()
	var idle []string
	for name := range iv.maskers {
		if iv.byRun[name] == nil {
			idle = append(idle, name)
		}
	}
	iv.mu.Unlock()
	for _, name := range idle {
		var c Created
		err := iv.opts.Store.Tx(ctx, func(tx *store.Tx) error {
			var err error
			c, err = Get(ctx, tx, name)
			return err
		})
		switch {
		case errors.Is(err, store.ErrNotFound):
		case err != nil:
			return fmt.Errorf("sweep masks: %w", err)
		case !c.Status.Phase.Final():
			continue
		}
		iv.mu.Lock()
		if iv.byRun[name] == nil {
			delete(iv.maskers, name)
		}
		iv.mu.Unlock()
	}
	return nil
}
