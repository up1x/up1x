package object

import "time"

// DefaultNamespace is the only namespace. An empty namespace means it.
const DefaultNamespace = "default"

// Object is any kernel object. Spec and status are in the value model.
type Object struct {
	APIVersion string         `json:"apiVersion"`
	Kind       string         `json:"kind"`
	Metadata   Meta           `json:"metadata"`
	Spec       map[string]any `json:"spec,omitzero"`
	Status     map[string]any `json:"status,omitzero"`
}

// Meta is the metadata of an object.
type Meta struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace,omitzero"`

	// UID, Generation and ResourceVersion are assigned by the kernel. The
	// UID is a version 7 UUID; the resource version is an opaque string
	// used for compare-and-swap writes.
	UID             string `json:"uid,omitzero"`
	Generation      int64  `json:"generation,omitzero"`
	ResourceVersion string `json:"resourceVersion,omitzero"`

	Labels          map[string]string `json:"labels,omitzero"`
	Annotations     map[string]string `json:"annotations,omitzero"`
	OwnerReferences []OwnerReference  `json:"ownerReferences,omitzero"`
	Finalizers      []string          `json:"finalizers,omitzero"`

	// DeletionTimestamp is set when the Run that deletes the object starts.
	DeletionTimestamp *time.Time `json:"deletionTimestamp,omitzero"`
}

// AnnotationOwnership is the annotation that says, with Managed or Observed, whether
// up1x creates and deletes what an object describes. Without it up1x does. It is the only
// key under up1x.dev/ that users write.
const AnnotationOwnership = "up1x.dev/ownership"

// Observed reports whether up1x only reads what the object of m describes.
func (m Meta) Observed() bool { return m.Annotations[AnnotationOwnership] == string(Observed) }

// Ownership says whether up1x creates and deletes what an object describes: a value of
// AnnotationOwnership, or of status.ownership, which alone may be Adopted.
type Ownership string

const (
	// Managed objects are created and deleted by up1x.
	Managed Ownership = "managed"
	// Observed objects are only read; deleting one only forgets it.
	Observed Ownership = "observed"
	// Adopted objects were taken over with up1x adopt and are then managed.
	Adopted Ownership = "adopted"
)

// OwnerReference points from a child object to the object that owns it.
type OwnerReference struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	UID        string `json:"uid"`
}

// Condition is one entry of status.conditions.
type Condition struct {
	Type               string          `json:"type"`
	Status             ConditionStatus `json:"status"`
	Reason             string          `json:"reason,omitzero"`
	Message            string          `json:"message,omitzero"`
	LastTransitionTime time.Time       `json:"lastTransitionTime,omitzero"`
}

// ConditionStatus is the status of a condition.
type ConditionStatus string

// The condition statuses.
const (
	ConditionTrue    ConditionStatus = "True"
	ConditionFalse   ConditionStatus = "False"
	ConditionUnknown ConditionStatus = "Unknown"
)

// Result is the summary the kernel keeps in status.results for an action
// whose last successful Run should stay visible on the object.
type Result struct {
	// Value is the outputs of the Run.
	Value map[string]any `json:"value"`
	At    time.Time      `json:"at"`
	// Run is the name of the Run.
	Run string `json:"run"`
}

// Key identifies an object: apiVersion, kind, namespace and name. Deleting
// an object and creating it again gives the same key but a new UID.
type Key struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Namespace  string `json:"namespace"`
	Name       string `json:"name"`
}

// Key returns the key of o, with an empty namespace read as
// DefaultNamespace.
func (o *Object) Key() Key {
	ns := o.Metadata.Namespace
	if ns == "" {
		ns = DefaultNamespace
	}
	return Key{APIVersion: o.APIVersion, Kind: o.Kind, Namespace: ns, Name: o.Metadata.Name}
}
