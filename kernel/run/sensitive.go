package run

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
)

// AnnotationSecretField is the annotation of a Secret that the kernel keeps
// for a sensitive value: the JSON Pointer of the field that holds the
// reference to it, within the object the Secret goes with.
const AnnotationSecretField = "up1x.dev/field" //nolint:gosec // the name of an annotation, not a credential

// ReasonSecretNameTaken refuses to keep a sensitive value in a Secret whose
// name another object, or a Secret not kept by the kernel, holds already.
const ReasonSecretNameTaken = "SecretNameTaken"

// ErrNeedsSealer is returned, before anything is written, by a write that
// has a sensitive value to keep but was given no *secret.Sealer. The caller
// gets one outside the transaction, as getting it may write the key of the
// store, and tries again.
var ErrNeedsSealer = errors.New("a sensitive value needs the key of the store")

// maxSecretName is the longest name of a Secret; hashLen is the number of
// hex characters of the hash that ends a name that had to be shortened.
const (
	maxSecretName = 63
	hashLen       = 10
)

// SensitiveSecretName returns the name of the Secret that keeps the value
// of the sensitive output at ptr, a JSON Pointer within the outputs, of the
// object of kind named name: <kind>-<name>-<field>, the kind in lower case
// and the field the tokens of ptr joined by -. A name that is not a valid
// object name, or longer than 63 characters, is shortened (shortName).
func SensitiveSecretName(kind, name, ptr string) string {
	return shortName(strings.ToLower(kind) + "-" + name + "-" + fieldName(ptr))
}

// TemporarySecretName returns the name of the temporary Secret that keeps
// the value of the sensitive input at ptr of the Run named run:
// <run>-input-<field>, shortened like SensitiveSecretName.
func TemporarySecretName(run, ptr string) string {
	return shortName(run + "-input-" + fieldName(ptr))
}

// fieldName returns the tokens of the JSON Pointer ptr joined by -.
func fieldName(ptr string) string {
	var tokens []string
	for t := range jsontext.Pointer(ptr).Tokens() {
		tokens = append(tokens, t)
	}
	return strings.Join(tokens, "-")
}

// shortName returns name when it is a valid object name of at most 63
// characters. Otherwise it returns name in lower case, each character
// other than a letter, a digit or - turned into -, cut to 52 characters
// without - at its end, then - and the first 10 hex characters of the
// SHA-256 of name: the same name always gives the same Secret.
func shortName(name string) string {
	if len(name) <= maxSecretName && object.CheckName(name) == nil {
		return name
	}
	b := []byte(strings.ToLower(name))
	for i, c := range b {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			b[i] = '-'
		}
	}
	prefix := strings.Trim(string(b[:min(len(b), maxSecretName-hashLen-1)]), "-")
	sum := sha256.Sum256([]byte(name))
	h := hex.EncodeToString(sum[:])[:hashLen]
	if prefix == "" {
		return h
	}
	return prefix + "-" + h
}

// heldValue is a sensitive value that waits for its Secret.
type heldValue struct {
	ptr, name string
	value     secret.Value
}

// holdSensitive returns v, which the schema node n describes, with each
// sensitive literal replaced by a reference to the Secret that name gives
// for its pointer, and the values to keep in those Secrets. A reference,
// null and the empty string stay as they are: they hide nothing. refs are
// the pointers of the sensitive values that are references afterwards.
func holdSensitive(n schema.Node, v map[string]any, name func(ptr string) string) (map[string]any, []heldValue, []string, error) {
	var held []heldValue
	var refs []string
	out, err := render.ReplaceSensitive(n, v, func(ptr string, v any) (any, error) {
		if v == nil || v == "" {
			return v, nil
		}
		refs = append(refs, ptr)
		if render.IsSecretRef(v) {
			return v, nil
		}
		val, err := sensitiveValue(v)
		if err != nil {
			return nil, err
		}
		h := heldValue{ptr: ptr, name: name(ptr), value: val}
		held = append(held, h)
		return secretRef(h.name), nil
	})
	if err != nil {
		return nil, nil, nil, err
	}
	m, _ := out.(map[string]any)
	return m, held, refs, nil
}

// heldOutputs are the outputs of an action or the status.outputs of an
// object, with their sensitive literals held for Secrets.
type heldOutputs struct {
	held []heldValue
	// refs are the pointers of the sensitive outputs, which hold
	// references to Secrets whatever the schema types them as.
	refs []string
	// given are the references the plugin gave itself.
	given []givenRef
	// sealer writes the held values; err is why there is none.
	sealer *secret.Sealer
	err    error
}

// holdOutputs replaces the sensitive literals of outputs, which s
// describes, with references to the Secrets <kind>-<name>-<field> of the
// object kind/name, and teaches masker their values, so that nothing
// written from now on shows them.
func (iv *Invoker) holdOutputs(ctx context.Context, s *schema.Schema, kind, name string, outputs map[string]any, masker *secret.Masker) (map[string]any, heldOutputs) {
	if s == nil || outputs == nil {
		return outputs, heldOutputs{}
	}
	out, held, refs, err := holdSensitive(s.Root(), outputs, func(ptr string) string {
		return SensitiveSecretName(kind, name, ptr)
	})
	if err != nil {
		return outputs, heldOutputs{err: err}
	}
	h := heldOutputs{held: held, refs: refs, given: givenRefs(s.Root(), outputs)}
	for _, v := range held {
		masker.Add(string(v.value.Bytes()))
	}
	if len(held) > 0 {
		h.sealer, h.err = iv.sealer(ctx)
	}
	return out, h
}

// sealer returns a Sealer for the values of the Secrets the kernel keeps.
func (iv *Invoker) sealer(ctx context.Context) (*secret.Sealer, error) {
	v, ok := iv.opts.Secrets.(interface {
		Sealer(ctx context.Context) (*secret.Sealer, error)
	})
	if !ok || v == nil {
		return nil, errors.New("this kernel keeps no values of Secrets")
	}
	return v.Sealer(ctx)
}

// sensitiveValue returns the value a Secret keeps for the sensitive literal
// v: a string as it is, anything else as its canonical JSON text.
func sensitiveValue(v any) (secret.Value, error) {
	if s, ok := v.(string); ok {
		return secret.NewValue([]byte(s)), nil
	}
	b, err := jcs.Marshal(v)
	if err != nil {
		return secret.Value{}, fmt.Errorf("encode a sensitive value: %w", err)
	}
	return secret.NewValue(b), nil
}

// secretRef returns the reference to the one key of the Secret name.
func secretRef(name string) map[string]any {
	return map[string]any{"secret": name, "key": kinds.DefaultSecretKey}
}

// keepSecrets writes each held value into its Secret, within tx: a Secret
// that goes with owner, which is deleted with it, made by the kernel the
// first time. base is the JSON Pointer, within owner, of the field whose
// values were held. run names the Run whose temporary Secrets they are, or
// is empty. A Secret of that name that goes with another object, or that
// the kernel does not keep, is not touched: the write fails Conflict.
func keepSecrets(ctx context.Context, tx *store.Tx, sealer *secret.Sealer, owner object.Object, base, run string, held []heldValue) error {
	if len(held) == 0 {
		return nil
	}
	if sealer == nil {
		return ErrNeedsSealer
	}
	for _, h := range held {
		rec, err := keptSecret(ctx, tx, owner, base+h.ptr, run, h.name)
		if err != nil {
			return err
		}
		if err := sealer.Put(ctx, tx, rec.Object.Metadata.UID, kinds.DefaultSecretKey, h.value); err != nil {
			return fmt.Errorf("keep the value of %s of %s %s: %w", base+h.ptr, owner.Kind, owner.Metadata.Name, err)
		}
	}
	return nil
}

// keptSecret returns the Secret name that keeps the value of the field at
// ptr of owner, making it when there is none.
func keptSecret(ctx context.Context, tx *store.Tx, owner object.Object, ptr, run, name string) (store.Record, error) {
	ns := owner.Metadata.Namespace
	if ns == "" {
		ns = object.DefaultNamespace
	}
	key := object.Key{APIVersion: kinds.APIVersion, Kind: kinds.Secret, Namespace: ns, Name: name}
	rec, err := tx.Get(ctx, key)
	switch {
	case errors.Is(err, store.ErrNotFound):
	case err != nil:
		return store.Record{}, fmt.Errorf("read Secret %s: %w", name, err)
	case rec.DeleteWith != owner.Metadata.UID || rec.Owners.Object != render.FieldManagerKernel:
		return store.Record{}, errorf(CodeConflict, ReasonSecretNameTaken,
			"Secret %s, which would keep the value of %s of %s %s, belongs to something else; rename one of them", name, ptr, owner.Kind, owner.Metadata.Name)
	default:
		if rec.Object.Metadata.Annotations[AnnotationSecretField] == ptr {
			return rec, nil
		}
		rec.Object.Metadata.Annotations = map[string]string{AnnotationSecretField: ptr}
		rec.Owners.Annotations = map[string]string{AnnotationSecretField: render.FieldManagerKernel}
		out, err := tx.Update(ctx, rec, nil)
		if err != nil {
			return store.Record{}, fmt.Errorf("write Secret %s: %w", name, err)
		}
		return out, nil
	}
	meta := object.Meta{
		Name: name, Namespace: ns,
		Annotations: map[string]string{AnnotationSecretField: ptr},
		OwnerReferences: []object.OwnerReference{{
			APIVersion: owner.APIVersion, Kind: owner.Kind, Name: owner.Metadata.Name, UID: owner.Metadata.UID,
		}},
	}
	owners := store.Owners{
		Object: render.FieldManagerKernel, Spec: map[string]string{},
		Labels: map[string]string{}, Annotations: map[string]string{AnnotationSecretField: render.FieldManagerKernel},
	}
	if run != "" {
		meta.Labels = map[string]string{LabelRun: run}
		owners.Labels[LabelRun] = render.FieldManagerKernel
	}
	rec = store.Record{
		Object:     object.Object{APIVersion: kinds.APIVersion, Kind: kinds.Secret, Metadata: meta, Spec: map[string]any{}},
		Effective:  map[string]any{},
		Owners:     owners,
		DeleteWith: owner.Metadata.UID,
	}
	out, err := tx.Create(ctx, rec, &store.Author{Principal: principal.Kernel, FieldManager: render.FieldManagerKernel})
	if err != nil {
		return store.Record{}, fmt.Errorf("make Secret %s: %w", name, err)
	}
	return out, nil
}

// dropTemporarySecrets deletes the temporary Secrets of the Run named run:
// those of its sensitive inputs and of the answers to its secret Inputs.
func dropTemporarySecrets(ctx context.Context, tx *store.Tx, run string) error {
	opts := store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Secret, Labels: map[string]string{LabelRun: run}}
	var drop []store.Record
	for {
		page, err := tx.List(ctx, opts)
		if err != nil {
			return fmt.Errorf("find the temporary Secrets: %w", err)
		}
		for _, rec := range page.Items {
			if rec.Owners.Object == render.FieldManagerKernel {
				drop = append(drop, rec)
			}
		}
		if page.Continue == "" {
			break
		}
		opts.Continue = page.Continue
	}
	for _, rec := range drop {
		if err := tx.Delete(ctx, rec.Object.Key(), rec.Object.Metadata.ResourceVersion); err != nil {
			return fmt.Errorf("delete temporary Secret %s: %w", rec.Object.Metadata.Name, err)
		}
	}
	return nil
}

// temporarySecret reports whether the Secret named name is a temporary
// Secret of the Run of b, and returns the JSON Pointer of the field, within
// the params of the invoke, that holds the reference to it.
func temporarySecret(ctx context.Context, tx *store.Tx, b *binding, name string) (string, bool, error) {
	rec, err := tx.Get(ctx, object.Key{APIVersion: kinds.APIVersion, Kind: kinds.Secret, Namespace: object.DefaultNamespace, Name: name})
	if errors.Is(err, store.ErrNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	ok := rec.Owners.Object == render.FieldManagerKernel && rec.DeleteWith == b.runUID &&
		rec.Object.Metadata.Labels[LabelRun] == b.run
	return rec.Object.Metadata.Annotations[AnnotationSecretField], ok, nil
}

// sensitiveRefs returns the pointers of the sensitive values in v, which
// the schema node n describes, that are references to Secrets.
func sensitiveRefs(n schema.Node, v any) []string {
	var refs []string
	_, _ = render.ReplaceSensitive(n, v, func(ptr string, v any) (any, error) {
		if render.IsSecretRef(v) {
			refs = append(refs, ptr)
		}
		return v, nil
	})
	return refs
}

// blankSensitive returns m with every sensitive value, which the schema
// node n marks, set to null. A zero n leaves m as it is.
func blankSensitive(n schema.Node, m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out, err := render.ReplaceSensitive(n, m, func(string, any) (any, error) { return nil, nil })
	if err != nil {
		return m
	}
	o, _ := out.(map[string]any)
	return o
}

// givenRef is a reference to a Secret that a plugin gave for the sensitive
// output at ptr.
type givenRef struct {
	ptr, secret, key string
}

// givenRefs returns the references to Secrets among the sensitive values
// of v, which the schema node n describes.
func givenRefs(n schema.Node, v map[string]any) []givenRef {
	var out []givenRef
	_, _ = render.ReplaceSensitive(n, v, func(ptr string, v any) (any, error) {
		if render.IsSecretRef(v) {
			m, _ := v.(map[string]any)
			s, _ := m["secret"].(string)
			k, _ := m["key"].(string)
			out = append(out, givenRef{ptr: ptr, secret: s, key: k})
		}
		return v, nil
	})
	return out
}

// checkGivenRefs refuses a reference a plugin gave for a sensitive output
// of the object rec, of the kind k, unless it names the Secret the kernel
// keeps for that output, or a key of a Secret that the effective spec of
// the object refers to already (not as the password of a privilege). Any
// other reference would let whatever renders from the output, and the
// Runs of the objects that refer to it, resolve a Secret that nobody gave
// them.
func checkGivenRefs(k *catalog.Kind, rec store.Record, given []givenRef) error {
	if len(given) == 0 {
		return nil
	}
	held := render.SecretRefs(k, rec.Effective)
	for _, g := range given {
		if g.key == kinds.DefaultSecretKey && g.secret == SensitiveSecretName(rec.Object.Kind, rec.Object.Metadata.Name, g.ptr) {
			continue
		}
		if slices.ContainsFunc(held, func(r render.SecretRef) bool {
			return !r.Privilege && r.Secret == g.secret && r.Key == g.key
		}) {
			continue
		}
		return errorf(CodeInvalidInput, ReasonInvalidOutput,
			"output %s refers to key %s of Secret %s, which %s %s does not refer to and the kernel does not keep for it",
			g.ptr, g.key, g.secret, rec.Object.Kind, rec.Object.Metadata.Name)
	}
	return nil
}
