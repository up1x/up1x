package render

import (
	jsonv2 "encoding/json/v2"
	"fmt"
	"maps"
	"time"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/overlay"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
)

// Rendered is what the kernel derives when it renders an object, besides
// its effective spec: what /rendered shows with the spec.
type Rendered struct {
	// Digest is the digest of the effective spec. For a Composition it
	// covers the effective specs of its children as well.
	Digest string `json:"digest"`
	// Labels and Annotations are the labels and annotations of the object,
	// with the Overlays that target it applied, each with its origin.
	Labels      map[string]Entry `json:"labels,omitzero"`
	Annotations map[string]Entry `json:"annotations,omitzero"`
	// APIContribution lists how writes through the API shaped the object.
	// An object without any was declared by the root files and Packages
	// alone.
	APIContribution []Contribution `json:"apiContribution,omitzero"`
	// Actions holds what each action of the kind is for this object.
	Actions map[string]Action `json:"actions,omitzero"`
	// References are the objects that the object refers to: through refs
	// in its templates first, sorted by key, then through its fields with
	// x-up1x-ref, in the order of the fields.
	References []Reference `json:"refs,omitzero"`
	// Calls are the static calls of an orchestrator, resolved, and
	// CallsFor the digest of the effective spec that its plugin named them
	// for. Neither is set while the calls are not known.
	Calls    []Call `json:"calls,omitzero"`
	CallsFor string `json:"callsFor,omitzero"`

	// Waiting reports an object that does not render, as it waits for the
	// outputs of others or for another reason: its effective spec and its labels here are those of before. A
	// plugin may write the condition Ready of the object, but not this.
	Waiting bool `json:"waiting,omitzero"`
	// Failed says, for an object that is Waiting for another reason than the
	// outputs of others, why it does not render.
	Failed string `json:"failed,omitzero"`

	// For a Composition:

	// StableDigest is the digest of the effective spec with each value
	// that a child reads from another child not known yet: outputs that
	// children write later do not change it.
	StableDigest string `json:"stableDigest,omitzero"`
	// Lifecycle holds the traits of the converge and the delete of the
	// Composition, which its children derive, by step: converge, delete.
	Lifecycle map[string]kinds.Traits `json:"lifecycle,omitzero"`
	// Composed lists the objects that the Composition renders for its
	// children, in the order of its compose list.
	Composed []ChildEntry `json:"composed,omitzero"`
}

// Entry is a label or an annotation with its origin.
type Entry struct {
	Value  string `json:"value"`
	Origin Origin `json:"origin"`
}

// Origin says where a label or an annotation comes from: the field manager
// that declares it, or the Overlay that writes it.
type Origin struct {
	FieldManager  string         `json:"fieldManager,omitzero"`
	Overlay       string         `json:"overlay,omitzero"`
	OverlayOrigin overlay.Origin `json:"overlayOrigin,omitzero"`
	// Kernel marks a label that the kernel adds.
	Kernel bool `json:"kernel,omitzero"`
}

// Contribution is one way in which writes through the API shaped an
// object. Exactly one of DeclaredBy, Field, Overlay and Ref is set.
type Contribution struct {
	// DeclaredBy is the field manager, which writes through the API, that
	// declared the object.
	DeclaredBy string `json:"declaredBy,omitzero"`
	// Field is a top-level field of the declared spec that the field
	// manager FieldManager, which writes through the API, owns.
	Field        string `json:"field,omitzero"`
	FieldManager string `json:"fieldManager,omitzero"`
	// Overlay is an Overlay written through the API that patches the
	// object.
	Overlay string `json:"overlay,omitzero"`
	// Ref is an object that the object refers to and that writes through
	// the API shaped, as Via says.
	Ref *ObjectRef    `json:"ref,omitzero"`
	Via *Contribution `json:"via,omitzero"`
}

// Action is what an action of the kind is for the object.
type Action struct {
	// Traits are the effective traits: those of the Definition, made
	// heavier by each traitsWhen whose condition holds and by the root
	// files. They are complete.
	Traits kinds.Traits `json:"traits"`
	// Assumed is Traits.Assumed, for what reads the action from the store.
	Assumed bool `json:"reversibilityAssumed,omitzero"`
	// IdempotentAssumed is Traits.IdempotentAssumed, for the same.
	IdempotentAssumed bool `json:"idempotentAssumed,omitzero"`
	// Claim is, for an action with steps, what it says itself for this object, which holds
	// for what its steps leave open (kinds.Traits.Filled).
	Claim   kinds.Traits `json:"-"`
	Agentic bool         `json:"agentic,omitzero"`
	// CallsUnknown reports that the action runs, itself or through what it
	// calls, an orchestrator whose plugin has not named its calls for its
	// effective spec: Traits then hold the heaviest in their place.
	CallsUnknown bool `json:"callsUnknown,omitzero"`
	// CallerDir reports that a Run of the action carries the folder that it is asked for
	// from: the object asks for that (see WantsCallerDir), or something that the action
	// calls does, or may, as what it calls is not known yet.
	CallerDir bool `json:"callerDir,omitzero"`
	// TimeoutMs is the timeout of one invoke, in milliseconds.
	TimeoutMs int64 `json:"timeoutMs"`
	// TotalTimeoutMs bounds a Run of an orchestrating action from when it
	// first runs, waiting included, in milliseconds; zero for no bound.
	TotalTimeoutMs int64      `json:"totalTimeoutMs,omitzero"`
	Logs           kinds.Logs `json:"logs"`
	// Inputs is the JSON Schema of the inputs of a Run, when the action
	// takes it from the spec through inputsFrom.
	Inputs map[string]any `json:"inputs,omitzero"`
}

// Reference is an object that the object refers to.
type Reference struct {
	// Via is ViaRefs, ViaRef or ViaSlot.
	Via string `json:"via"`
	// Key is the key of refs, for ViaRefs.
	Key string `json:"key,omitzero"`
	// Path is the JSON Pointer of the field within the spec, for ViaRef and
	// ViaSlot.
	Path   string    `json:"path,omitzero"`
	Object ObjectRef `json:"object"`
	// UID and Digest are the UID of the object and the digest of its
	// effective spec, when it exists.
	UID    string `json:"uid,omitzero"`
	Digest string `json:"digest,omitzero"`
	// Missing reports that no such object exists.
	Missing bool `json:"missing,omitzero"`
}

// Write sets the effective spec of rec, what the kernel derives from it,
// and what its rendering depends on, from res, and for a Composition the
// digests of the effective specs of its children. For an object of a kind
// that the kernel owns it sets the status as well, with now as the time of
// a change of its condition Ready. The records of the children are written
// with the Results of the children.
func (res *Result) Write(rec *store.Record, now time.Time) error {
	data, err := jsonv2.Marshal(res.Rendered)
	if err != nil {
		return fmt.Errorf("encode rendered: %w", err)
	}
	v, err := value.Decode(data)
	if err != nil {
		return fmt.Errorf("encode rendered: %w", err)
	}
	rec.Effective = res.Spec
	rec.Files = res.Files
	rec.Rendered, _ = v.(map[string]any)
	rec.DependsOn = nil
	for _, d := range res.DependsOn {
		rec.DependsOn = append(rec.DependsOn, d.Key())
	}
	rec.Calls = nil
	for _, d := range res.Called {
		rec.Calls = append(rec.Calls, d.Key())
	}
	if res.Status != nil {
		rec.Object.Status = res.Status.Apply(rec.Object.Status, now)
	}
	rec.Composed = nil
	for _, c := range res.Children {
		if rec.Composed == nil {
			rec.Composed = map[string]string{}
		}
		rec.Composed[c.ID] = c.Result.Digest
	}
	return nil
}

// ReadRendered returns what the kernel derived when it rendered rec, and
// false when rec has not been rendered.
func ReadRendered(rec store.Record) (Rendered, bool, error) {
	if rec.Rendered == nil {
		return Rendered{}, false, nil
	}
	var r Rendered
	if err := value.UnmarshalValue(maps.Clone(rec.Rendered), &r); err != nil {
		return Rendered{}, false, fmt.Errorf("read rendered %s: %w", describe(rec.Object), err)
	}
	for name, a := range r.Actions {
		a.Traits.Assumed, a.Traits.IdempotentAssumed = a.Assumed, a.IdempotentAssumed
		r.Actions[name] = a
	}
	for i := range r.Calls {
		r.Calls[i].Traits.Assumed = r.Calls[i].Assumed
	}
	return r, true, nil
}

// Waits reports whether rec waits for the outputs of others, or does not
// render for another reason, so that it was not rendered as it is declared. A record whose rendering cannot be read
// waits too.
func Waits(rec store.Record) bool {
	r, _, err := ReadRendered(rec)
	return err != nil || r.Waiting
}

// WhyNot returns why rec, which Waits, does not render.
func WhyNot(rec store.Record) string {
	if r, _, err := ReadRendered(rec); err == nil && r.Failed != "" {
		return r.Failed
	}
	// Its plugin may have written the condition over.
	if c := condition(rec.Object, ConditionReady); c["reason"] == ReasonRefsNotReady {
		msg, _ := c["message"].(string)
		return msg
	}
	return "it waits for the outputs of other objects"
}

func describe(obj object.Object) string {
	return obj.Kind + " " + obj.Metadata.Name
}
