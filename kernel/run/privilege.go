package run

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
)

// LocalPlace is the place of an action that needs root and names no object
// where it raises its privileges: this machine.
const LocalPlace = "local"

// The reasons with which the kernel refuses a call about the password of a
// privilege.
const (
	// ReasonPrivilegeNotGiven: the Run is given no password of a
	// privilege, as it does not run with privilege root or its place takes
	// none.
	ReasonPrivilegeNotGiven = "PrivilegeNotGiven"
	// ReasonPasswordNotResolved: the Run reports that sudo accepted a
	// password that it was never given.
	ReasonPasswordNotResolved = "PasswordNotResolved"
)

// Where the password of the privilege of a Run comes from, as the audit
// log records it.
const (
	PasswordFromInput  = "input"
	PasswordFromCache  = "cache"
	PasswordFromSecret = "secret"
)

// PrivilegeSettings say how the kernel handles the passwords of the
// privileges of Runs.
type PrivilegeSettings struct {
	// Project is the name of the Project, and Owner the name of the owner;
	// both key the cache. On a server, which many users share, Owner is empty:
	// the cache is then one of each user.
	Project string
	Owner   string
	// Cache is how long a password stays in memory after sudo accepted it;
	// 0 keeps none.
	Cache time.Duration
	// Nopasswd are the places where raising privileges takes no password,
	// from the configuration of the user.
	Nopasswd []string
}

// Passwords holds the passwords of privileges in the memory of the kernel,
// never anywhere else: the answers to the Inputs that asked for them, until
// their Runs end, and the cache of those that sudo accepted. It keeps
// copies of its own of the values it holds and gives, and clears them with
// zeros once it drops them, so that a password stays in memory no longer
// than it is needed.
type Passwords struct {
	mu sync.Mutex
	// answers holds the answer to each Input that asked for a password, by
	// the name of the Input.
	answers map[string]heldPassword
	// cache holds the passwords that sudo accepted, by cache key.
	cache map[string]cachedPassword
}

type heldPassword struct {
	run   string
	value secret.Value
}

type cachedPassword struct {
	value   secret.Value
	expires time.Time
}

// NewPasswords returns an empty Passwords.
func NewPasswords() *Passwords {
	return &Passwords{answers: map[string]heldPassword{}, cache: map[string]cachedPassword{}}
}

// hold keeps v, the answer to the Input named input of the Run named run,
// which it owns from then on.
func (p *Passwords) hold(input, run string, v secret.Value) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.answers[input].value.Clear()
	p.answers[input] = heldPassword{run: run, value: v}
}

// answer returns a copy of the answer to the Input named input.
func (p *Passwords) answer(input string) (secret.Value, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	h, ok := p.answers[input]
	return secret.NewValue(h.value.Bytes()), ok
}

// forget drops the answers to the Inputs of the Run named run.
func (p *Passwords) forget(run string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for in, h := range p.answers {
		if h.run == run {
			h.value.Clear()
			delete(p.answers, in)
		}
	}
}

// drop drops the answer to the Input named input.
func (p *Passwords) drop(input string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.answers[input].value.Clear()
	delete(p.answers, input)
}

// cached returns a copy of the password cached under key, if it is alive
// at now.
func (p *Passwords) cached(key string, now time.Time) (secret.Value, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	c, ok := p.cache[key]
	if !ok {
		return secret.Value{}, false
	}
	if !now.Before(c.expires) {
		c.value.Clear()
		delete(p.cache, key)
		return secret.Value{}, false
	}
	return secret.NewValue(c.value.Bytes()), true
}

// expire drops the passwords of the cache that are not alive at now.
func (p *Passwords) expire(now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for key, c := range p.cache {
		if !now.Before(c.expires) {
			c.value.Clear()
			delete(p.cache, key)
		}
	}
}

// put caches a copy of v under key until now plus ttl.
func (p *Passwords) put(key string, v secret.Value, now time.Time, ttl time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cache[key].value.Clear()
	p.cache[key] = cachedPassword{value: secret.NewValue(v.Bytes()), expires: now.Add(ttl)}
}

// Held returns the names of the Inputs whose answers are held, sorted.
func (p *Passwords) Held() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, 0, len(p.answers))
	for in := range p.answers {
		out = append(out, in)
	}
	slices.Sort(out)
	return out
}

// Cached returns how many passwords the cache holds, alive or not.
func (p *Passwords) Cached() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.cache)
}

// runs returns the names of the Runs whose answers are held.
func (p *Passwords) runs() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for _, h := range p.answers {
		if !slices.Contains(out, h.run) {
			out = append(out, h.run)
		}
	}
	return out
}

// place is where a Run that needs root raises its privileges.
type place struct {
	// key names the place: local, or <kind>/<name> of the object.
	key string
	// rec and kind are the object, when the place is one that exists; uid
	// and digest are its UID and the digest of the effective spec that the
	// Run uses.
	rec    *store.Record
	kind   *catalog.Kind
	uid    string
	digest string
}

// placeOf returns the place of an action of the target rec, of the kind
// k: the object that the field marked x-up1x-privilege-scope refers to,
// the target itself when its kind marks a field x-up1x-privilege-secret,
// or this machine. It never reads what the kind is.
func placeOf(ctx context.Context, tx *store.Tx, cat *catalog.Catalog, rec store.Record, k *catalog.Kind) (place, error) {
	rendered, _, err := render.ReadRendered(rec)
	if err != nil {
		return place{}, err
	}
	if path, ok := render.PrivilegeScope(k, rec.Effective); ok {
		i := slices.IndexFunc(rendered.References, func(r render.Reference) bool {
			return (r.Via == render.ViaRef || r.Via == render.ViaSlot) && r.Path == path
		})
		if i < 0 {
			return place{key: "/spec" + path}, nil
		}
		ref := rendered.References[i]
		pk, err := cat.ForObject(ref.Object.APIVersion, ref.Object.Kind)
		if err != nil {
			return place{}, err
		}
		p := place{key: render.SingularOf(pk) + "/" + ref.Object.Name, kind: pk, uid: ref.UID, digest: ref.Digest}
		if ref.Missing {
			return p, nil
		}
		obj, err := tx.Get(ctx, ref.Object.Key())
		switch {
		case errors.Is(err, store.ErrNotFound):
			return p, nil
		case err != nil:
			return place{}, err
		case obj.Object.Metadata.UID != ref.UID:
			// Another object of that name now: not the one the target was
			// rendered with.
			p.uid, p.digest = obj.Object.Metadata.UID, ""
			return p, nil
		}
		p.rec = &obj
		return p, nil
	}
	if render.HasPrivilegeSecret(k) {
		return place{
			key: render.SingularOf(k) + "/" + rec.Object.Metadata.Name, rec: &rec, kind: k,
			uid: rec.Object.Metadata.UID, digest: rendered.Digest,
		}, nil
	}
	return place{key: LocalPlace}, nil
}

// secretRef returns the reference that the place holds in a field marked
// x-up1x-privilege-secret, if any.
func (p place) secretRef() (render.SecretRef, bool) {
	if p.rec == nil {
		return render.SecretRef{}, false
	}
	for _, r := range render.SecretRefs(p.kind, p.rec.Effective) {
		if r.Privilege {
			return r, true
		}
	}
	return render.SecretRef{}, false
}

// nopasswd reports whether raising privileges at p takes no password: the
// object says so in a field marked x-up1x-privilege-nopasswd, or the
// configuration of the user lists the place.
func (p place) nopasswd(s PrivilegeSettings) bool {
	if p.rec != nil && render.PrivilegeNopasswd(p.kind, p.rec.Effective) {
		return true
	}
	return slices.Contains(s.Nopasswd, p.key)
}

// holder returns the name of the user whose passwords in the cache count for
// who, a user or an agent of theirs: the owner of a local kernel or, on a
// server, that very user, so that a Run never uses the password of another.
func (s PrivilegeSettings) holder(who string) string {
	if s.Owner != "" {
		return s.Owner
	}
	_, name, _ := strings.Cut(who, ":")
	return name
}

// cacheKey returns the key of the cache for p and who, a user or an agent of
// theirs: the Project, the place, the UID and digest of its object, and the
// holder.
func (p place) cacheKey(s PrivilegeSettings, who string) string {
	return strings.Join([]string{s.Project, p.key, p.uid, p.digest, s.holder(who)}, "\x00")
}

// raisesPrivilege reports whether the Run c, of an action of the kind k,
// is one that runs with privilege root itself: not a dry run, not a Run on
// a Composition, not one of an orchestrator, whose privilege is derived.
func raisesPrivilege(c Created, k *catalog.Kind) bool {
	if c.Spec.DryRun || c.Status.Composition || isResolveChild(c) || k.Composition() != nil {
		return false
	}
	if a := k.Action(c.Spec.Action); a != nil && a.Orchestrates {
		return false
	}
	return c.Status.Traits.Complete().Privilege == kinds.PrivilegeRoot
}

// passwordNeed is what judging a Run that needs root found about its
// password, before Policy is applied.
type passwordNeed struct {
	// place names where the Run raises its privileges.
	place string
	// cached reports that the cache holds a password for the place.
	cached bool
}

// cacheAllowed reports whether the Run c may take a password from the
// cache or put one in it, under s.
func cacheAllowed(c Created, s PrivilegeSettings) bool {
	return s.Cache > 0 && !c.Spec.NoSudoCache
}

// needPassword returns what the Run c, which v holds, needs for its
// password, or nil when it needs none from a person: it does not raise
// privileges, or its place holds a password or takes none.
func (iv *Invoker) needPassword(ctx context.Context, tx *store.Tx, c Created, v view) (*passwordNeed, error) {
	if !raisesPrivilege(c, v.res.Kind) {
		return nil, nil
	}
	s := iv.settings()
	p, err := placeOf(ctx, tx, v.env.Catalog, v.rec, v.res.Kind)
	if err != nil {
		return nil, err
	}
	if _, ok := p.secretRef(); ok || p.nopasswd(s) {
		return nil, nil
	}
	need := &passwordNeed{place: p.key}
	if cacheAllowed(c, s) {
		_, need.cached = iv.passwords.cached(p.cacheKey(s, c.Spec.Principal), iv.opts.Now())
	}
	return need, nil
}

// privilegeInput returns the spec of the Input that asks for the password
// of the privilege of the Run named run at place.
func privilegeInput(run, place, digest string, now time.Time) kinds.InputSpec {
	return kinds.InputSpec{
		RunRef: run, Type: kinds.InputSecret, Purpose: kinds.PurposePrivilege, Policies: []string{},
		Prompt: "Password to raise privileges on " + place, Quorum: 1, SelfApprove: true,
		Digest: digest, ExpiresAt: now.Add(RequestExpiry).UTC().Format(time.RFC3339Nano),
	}
}

// isPrivilege reports whether the Input in asks for the password of a
// privilege.
func isPrivilege(in Input) bool {
	return in.Spec.Type == kinds.InputSecret && in.Spec.Purpose == kinds.PurposePrivilege
}

// runInputs returns the Inputs of the Run named run.
func runInputs(ctx context.Context, tx *store.Tx, run string) ([]Input, error) {
	opts := store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Input, Labels: map[string]string{LabelRun: run}}
	var out []Input
	for {
		page, err := tx.List(ctx, opts)
		if err != nil {
			return nil, fmt.Errorf("list inputs of run %s: %w", run, err)
		}
		for _, rec := range page.Items {
			in, err := decodeInput(rec)
			if err != nil {
				return nil, err
			}
			out = append(out, in)
		}
		if page.Continue == "" {
			return out, nil
		}
		opts.Continue = page.Continue
	}
}

// endInputs makes the Inputs of the Run named run that are Pending Stale, and
// those that ask for a password though Satisfied: one of its Inputs was
// rejected or expired, which ended the Run. The passwords themselves are
// dropped from memory once the Run has ended.
func endInputs(ctx context.Context, tx *store.Tx, run string) error {
	ins, err := runInputs(ctx, tx, run)
	if err != nil {
		return err
	}
	for _, in := range ins {
		if in.Status.Phase != kinds.InputPending && (!isPrivilege(in) || in.Status.Phase != kinds.InputSatisfied) {
			continue
		}
		in.Status.Phase = kinds.InputStale
		if err := in.save(ctx, tx); err != nil {
			return err
		}
	}
	return nil
}

// askPassword makes the Running Run c wait for a new Input that asks for
// the password of its privilege at place, as the kernel holds none for it
// any more: the kernel restarted, or the cache expired since it was
// judged.
func askPassword(ctx context.Context, tx *store.Tx, c *Created, place string, now time.Time) error {
	name := c.Record.Object.Metadata.Name
	in, err := nextInputName(ctx, tx, name)
	if err != nil {
		return err
	}
	rec, err := encodeInput(in, privilegeInput(name, place, c.Status.Digest, now), kinds.InputStatus{Phase: kinds.InputPending})
	if err != nil {
		return err
	}
	if _, err := tx.Create(ctx, rec, nil); err != nil {
		return fmt.Errorf("write input %s: %w", in, err)
	}
	if err := c.Advance(PasswordNeeded, "", "the kernel holds no password for "+place, now); err != nil {
		return err
	}
	c.Status.Obligations = []kinds.Obligation{{Input: in}}
	return c.Save(ctx, tx)
}

// renewPasswords replaces each Pending Input of the Run c that asks for a
// password by a new one, within tx: a kernel that starts holds no answer
// of its predecessor, so the old Input can no longer be answered.
func renewPasswords(ctx context.Context, tx *store.Tx, c *Created, now time.Time) error {
	ins, err := runInputs(ctx, tx, c.Record.Object.Metadata.Name)
	if err != nil {
		return err
	}
	changed := false
	for _, in := range ins {
		if !isPrivilege(in) || in.Status.Phase != kinds.InputPending {
			continue
		}
		old := in.Record.Object.Metadata.Name
		in.Status.Phase = kinds.InputStale
		if err := in.save(ctx, tx); err != nil {
			return err
		}
		name, err := nextInputName(ctx, tx, c.Record.Object.Metadata.Name)
		if err != nil {
			return err
		}
		spec := in.Spec
		spec.ExpiresAt = now.Add(RequestExpiry).UTC().Format(time.RFC3339Nano)
		rec, err := encodeInput(name, spec, kinds.InputStatus{Phase: kinds.InputPending})
		if err != nil {
			return err
		}
		if _, err := tx.Create(ctx, rec, nil); err != nil {
			return fmt.Errorf("write input %s: %w", name, err)
		}
		for i := range c.Status.Obligations {
			if c.Status.Obligations[i].Input == old {
				c.Status.Obligations[i] = kinds.Obligation{Input: name}
			}
		}
		changed = true
	}
	if !changed {
		return nil
	}
	return c.Save(ctx, tx)
}

// grant is what the invoke of a Run that runs with privilege root is
// given for its password.
type grant struct {
	// password reports that the kernel gives a password; from is where it
	// comes from, and value the password itself unless it comes from a
	// Secret, which ref names.
	password bool
	from     string
	value    secret.Value
	ref      render.SecretRef
	// placeUID is the UID of the object of the place, which alone may have
	// its field marked x-up1x-privilege-secret resolved.
	placeUID string
	// via is that object when ref is its, and it is not the target.
	via *store.AuditTarget
	// cacheKey is where sudo's acceptance puts the password, when the Run
	// may fill the cache.
	cacheKey string
	cacheTTL time.Duration
}

// grantFor returns what the invoke of the Running Run c, on the target
// tg, is given for its password: nil for a Run that does not raise
// privileges. When the kernel holds no password the Run needs, it makes c
// wait for one and reports it with ask.
func (iv *Invoker) grantFor(ctx context.Context, tx *store.Tx, c *Created, tg target) (g *grant, ask bool, err error) {
	if !raisesPrivilege(*c, tg.kind) {
		return nil, false, nil
	}
	cat := iv.catalog.Load()
	if cat == nil {
		return nil, false, ErrWorkspaceNotLoaded
	}
	s := iv.settings()
	p, err := placeOf(ctx, tx, cat, tg.rec, tg.kind)
	if err != nil {
		return nil, false, err
	}
	g = &grant{placeUID: p.uid}
	if ref, ok := p.secretRef(); ok {
		g.password, g.from, g.ref = true, PasswordFromSecret, ref
		if o := p.rec.Object; o.Metadata.UID != tg.rec.Object.Metadata.UID {
			g.via = &store.AuditTarget{APIVersion: o.APIVersion, Kind: o.Kind, Name: o.Metadata.Name}
		}
		return g, false, nil
	}
	if p.nopasswd(s) {
		return g, false, nil
	}
	ins, err := runInputs(ctx, tx, c.Record.Object.Metadata.Name)
	if err != nil {
		return nil, false, err
	}
	g.password = true
	if cacheAllowed(*c, s) {
		g.cacheKey, g.cacheTTL = p.cacheKey(s, c.Spec.Principal), s.Cache
	}
	// The latest answer to an Input of the Run that asked for it.
	for _, in := range slices.Backward(ins) {
		if !isPrivilege(in) || in.Status.Phase != kinds.InputSatisfied {
			continue
		}
		if v, ok := iv.passwords.answer(in.Record.Object.Metadata.Name); ok {
			g.from, g.value = PasswordFromInput, v
			if a := in.Status.Answers; g.cacheKey != "" && len(a) > 0 {
				// It is cached for who typed it, whoever asked for the Run.
				g.cacheKey = p.cacheKey(s, a[len(a)-1].By)
			}
			return g, false, nil
		}
	}
	if g.cacheKey != "" && ownerConfirmed(*c, ins, s) {
		if v, ok := iv.passwords.cached(g.cacheKey, iv.opts.Now()); ok {
			g.from, g.value = PasswordFromCache, v
			return g, false, nil
		}
	}
	return nil, true, askPassword(ctx, tx, c, p.key, iv.opts.Now())
}

// ownerConfirmed reports whether the Run c may use a password from the
// cache: a Run of a person may; a Run of an agent only once the owner
// confirmed it, by answering one of its approvals. A Run of an agent that
// a Policy allow let through without one asks for the password instead,
// and the owner's answer confirms it. On a server the owner is the user of the
// agent, whose password it is.
func ownerConfirmed(c Created, ins []Input, s PrivilegeSettings) bool {
	p, err := principal.Parse(c.Spec.Principal)
	if err != nil || !p.IsAgent() {
		return err == nil
	}
	return slices.ContainsFunc(ins, func(in Input) bool {
		return in.Spec.Type == kinds.InputApproval && in.Status.Phase == kinds.InputSatisfied &&
			slices.ContainsFunc(in.Status.Answers, func(a kinds.Answer) bool { return s.holder(a.By) == s.holder(c.Spec.Principal) })
	})
}

// resolvePrivilege answers secret/resolve with privilege: the password of
// the privilege of the Run, from wherever the kernel holds it. Every call
// is recorded in the audit log, without the value.
func (iv *Invoker) resolvePrivilege(ctx context.Context, b *binding) (any, error) {
	g := b.privilege
	var refused *jsonrpc.Error
	switch {
	case g == nil:
		refused = jsonrpc.NewError(jsonrpc.CodeDenied, ReasonPrivilegeNotGiven, fmt.Sprintf("run %s does not run with privilege root, so it is given no password", b.run))
	case !g.password:
		refused = jsonrpc.NewError(jsonrpc.CodeDenied, ReasonPrivilegeNotGiven,
			fmt.Sprintf("the place of run %s takes no password, so it is given none; sudo that asks for one fails the Run", b.run))
	}
	var c Created
	err := iv.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		var err error
		if c, err = Get(ctx, tx, b.run); err == nil && refused == nil && g.from == PasswordFromSecret {
			refused, err = iv.notGranted(ctx, tx, b.target.rec, b.target.holder, g.via, g.ref.Secret)
		}
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("secret/resolve of run %s: %w", b.run, err)
	}
	var val secret.Value
	var se *secret.SourceError
	var child string
	audit := &store.AuditSecretResolve{}
	if g != nil && g.password {
		audit.Privilege = g.from
		if g.from == PasswordFromSecret {
			audit.Secret, audit.Key, audit.Field = g.ref.Secret, g.ref.Key, g.ref.Path
		}
	}
	if refused == nil {
		if g.from == PasswordFromSecret {
			val, se, refused = iv.readSecret(ctx, g.ref.Secret, g.ref.Key)
			if se != nil {
				if val, child, refused, err = iv.fromSource(ctx, b, c, se); err != nil {
					return nil, err
				}
				audit.Source, audit.SourceRun = se.Source, child
			}
		}
	}
	if refused != nil {
		audit.Refused = refused.Reason()
	}
	entry := c.auditEntry()
	entry.Phase, entry.Reason = "", ""
	entry.SecretResolve = audit
	err = iv.opts.Store.Tx(context.WithoutCancel(ctx), func(tx *store.Tx) error {
		_, err := tx.AppendAudit(ctx, entry)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("record secret/resolve of run %s: %w", b.run, err)
	}
	if refused != nil {
		return nil, refused
	}
	text, err := b.givePassword(val, g.from == PasswordFromSecret)
	if err != nil {
		return nil, err
	}
	b.masker.Add(text)
	return plugin.SecretResolveResult{Value: text}, nil
}

// errInvokeEnded refuses a call about the password of the invoke of the
// Run named run once that invoke has ended.
func errInvokeEnded(run string) error {
	return jsonrpc.NewError(jsonrpc.CodeDenied, "InvalidRunToken", fmt.Sprintf("the invoke of run %s has ended, and its password with it", run))
}

// givePassword returns the password that the invoke of b gives its plugin:
// fromSecret, read from a Secret, which it then keeps, or the one it was
// given. Once the invoke has ended it refuses, so that a call that comes
// late never gets the cleared value. The answer is a string, as JSON-RPC
// sends it, which Go cannot clear.
func (b *binding) givePassword(fromSecret secret.Value, isSecret bool) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		fromSecret.Clear()
		return "", errInvokeEnded(b.run)
	}
	g := b.privilege
	if isSecret {
		g.value.Clear()
		g.value = fromSecret
	}
	b.passwordGiven = true
	return string(g.value.Bytes()), nil
}

// closePrivilege ends the use of the password of the invoke of b: it
// refuses the calls that come later, then clears the value.
func (b *binding) closePrivilege() {
	b.mu.Lock()
	b.closed = true
	v := b.privilege.valueOrEmpty()
	b.mu.Unlock()
	v.Clear()
}

func (g *grant) valueOrEmpty() secret.Value {
	if g == nil {
		return secret.Value{}
	}
	return g.value
}

// privilegeAccepted answers privilege/accepted: sudo accepted the password
// the Run resolved, so the kernel caches it, when the Run may fill the
// cache. A password is never cached before sudo accepted it, nor one that
// the Run was never given, which sudo cannot have seen.
func (iv *Invoker) privilegeAccepted(inst *plugin.Instance, p plugin.PrivilegeAcceptedParams) (any, error) {
	b, err := iv.binding(inst, p.RunToken)
	if err != nil {
		return nil, err
	}
	g := b.privilege
	if g == nil || !g.password {
		return nil, jsonrpc.NewError(jsonrpc.CodeDenied, ReasonPrivilegeNotGiven, fmt.Sprintf("run %s is given no password", b.run))
	}
	// The cache takes its copy while the invoke holds the value.
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case b.closed:
		return nil, errInvokeEnded(b.run)
	case !b.passwordGiven:
		return nil, jsonrpc.NewError(jsonrpc.CodeDenied, ReasonPasswordNotResolved,
			fmt.Sprintf("run %s reports a password accepted that it never resolved with secret/resolve, so none is cached", b.run))
	}
	if g.cacheKey != "" && g.from != PasswordFromSecret && g.value.Len() > 0 {
		iv.passwords.put(g.cacheKey, g.value, iv.opts.Now(), g.cacheTTL)
	}
	return plugin.Empty{}, nil
}

// settings returns the privilege settings the kernel has now.
func (iv *Invoker) settings() PrivilegeSettings {
	if iv.opts.Privilege == nil {
		return PrivilegeSettings{Cache: kinds.DefaultPrivilegeCache}
	}
	return iv.opts.Privilege()
}

// Passwords returns where the Invoker holds the passwords of privileges,
// which the answers to their Inputs go to.
func (iv *Invoker) Passwords() *Passwords { return iv.passwords }

// SweepPasswords drops the answers of the Runs that have ended or are
// gone, and of the Inputs that are no longer Satisfied, and the passwords
// of the cache that expired.
func (iv *Invoker) SweepPasswords(ctx context.Context) error {
	iv.passwords.expire(iv.opts.Now())
	for _, run := range iv.passwords.runs() {
		var ended bool
		var ins []Input
		err := iv.opts.Store.Tx(ctx, func(tx *store.Tx) error {
			c, err := Get(ctx, tx, run)
			if errors.Is(err, store.ErrNotFound) {
				ended = true
				return nil
			}
			if err != nil {
				return err
			}
			ended = c.Status.Phase.Final()
			ins, err = runInputs(ctx, tx, run)
			return err
		})
		if err != nil {
			return fmt.Errorf("sweep passwords: %w", err)
		}
		if ended {
			iv.passwords.forget(run)
			continue
		}
		for _, in := range ins {
			if isPrivilege(in) && in.Status.Phase != kinds.InputSatisfied {
				iv.passwords.drop(in.Record.Object.Metadata.Name)
			}
		}
	}
	return nil
}

// privilegeParams returns what action/invoke says of the password of g.
func privilegeParams(g *grant) *plugin.PrivilegeParams {
	if g == nil {
		return nil
	}
	return &plugin.PrivilegeParams{Password: g.password}
}

// grantOf returns, within a transaction of its own, what the invoke of the
// Run named name on the target tg is given for its password, once ok
// accepts the Run. When the Run waits for its password again instead, it
// returns the Run as written.
func (iv *Invoker) grantOf(ctx context.Context, name string, tg target, ok func(Created) error) (*grant, *Created, error) {
	var g *grant
	var waits *Created
	err := iv.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		cur, err := Get(ctx, tx, name)
		if err != nil {
			return err
		}
		if err := ok(cur); err != nil {
			return err
		}
		var ask bool
		g, ask, err = iv.grantFor(ctx, tx, &cur, tg)
		if ask {
			waits = &cur
		}
		return err
	})
	return g, waits, err
}
