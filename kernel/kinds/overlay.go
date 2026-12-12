package kinds

// OverlaySpec patches objects of a Package's kind without copying them.
type OverlaySpec struct {
	Target OverlayTarget `json:"target"`
	// Patch is a JSON Merge Patch over spec, metadata.labels and
	// metadata.annotations.
	Patch map[string]any `json:"patch"`
}

// OverlayTarget selects the objects an Overlay patches: objects of Kind
// with the name Name, or with every label in LabelSelector. Exactly one of
// Name and LabelSelector is set.
type OverlayTarget struct {
	Kind          string            `json:"kind"`
	Name          string            `json:"name,omitzero"`
	LabelSelector map[string]string `json:"labelSelector,omitzero"`
}
