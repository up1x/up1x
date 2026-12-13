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
	Traits  kinds.Traits `json:"traits"`
	Agentic bool         `json:"agentic,omitzero"`
	// TimeoutMs is the timeout of one invoke, in milliseconds.
	TimeoutMs int64      `json:"timeoutMs"`
	Logs      kinds.Logs `json:"logs"`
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
// and what its rendering depends on, from res. For an object of a data
// kind it sets the status as well, with now as the time of a change of its
// condition Ready.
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
	rec.Rendered, _ = v.(map[string]any)
	rec.DependsOn = nil
	for _, d := range res.DependsOn {
		rec.DependsOn = append(rec.DependsOn, d.Key())
	}
	if res.Data != nil {
		rec.Object.Status = res.Data.Status(rec.Object.Status, now)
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
	return r, true, nil
}

func describe(obj object.Object) string {
	return obj.Kind + " " + obj.Metadata.Name
}
