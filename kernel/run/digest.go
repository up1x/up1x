package run

import (
	"fmt"
	"slices"

	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/render"
)

// Subject is everything the digest of a Run covers: what the plugin is
// given, and everything Policy judged it by.
type Subject struct {
	TargetUID string `json:"targetUID"`
	Action    string `json:"action"`
	// Inputs are the inputs with the defaults of their schema filled in. An
	// empty map counts as none.
	Inputs map[string]any `json:"inputs,omitzero"`
	// Effective is the effective spec of the target, and Composed the
	// digest of the effective spec of each child of a Composition.
	Effective map[string]any    `json:"effective"`
	Composed  map[string]string `json:"composed,omitzero"`
	// Labels and Annotations are the effective labels and annotations of
	// the target, each with its origin, and APIContribution how writes
	// through the API shaped the target.
	Labels          map[string]render.Entry `json:"labels,omitzero"`
	Annotations     map[string]render.Entry `json:"annotations,omitzero"`
	APIContribution []render.Contribution   `json:"apiContribution,omitzero"`
	// Refs are the objects the target refers to through fields with
	// x-up1x-ref, slots included: one hop.
	Refs      []SubjectRef `json:"refs,omitzero"`
	Traits    kinds.Traits `json:"traits"`
	TimeoutMs int64        `json:"timeoutMs"`
	// TotalTimeoutMs bounds a Run of an orchestrator, and Calls are the
	// calls it may make, with the digests of their targets.
	TotalTimeoutMs int64         `json:"totalTimeoutMs,omitzero"`
	Calls          []render.Call `json:"calls,omitzero"`
	// SchemaVersion and SchemaDigest are the version of the kind and the
	// digest of its schema.
	SchemaVersion string `json:"schemaVersion"`
	SchemaDigest  string `json:"schemaDigest,omitzero"`
	// PluginDigest is the digest of the content of the Package that brings
	// the kind.
	PluginDigest string `json:"pluginDigest,omitzero"`
	// ChildPlugins are the same digests of the Packages of the children of a
	// Composition, and of theirs, by Package: their plugins do what is approved.
	ChildPlugins map[string]string `json:"childPlugins,omitzero"`
	// PolicyDigest is the digest of the set of Policies, with the values of
	// the Project that Policies read.
	PolicyDigest string `json:"policyDigest"`
	// FromScope is the fencingScope that a Run of the adopt takes over.
	FromScope string `json:"fromScope,omitzero"`
	// CallerDir is that of the Run.
	CallerDir string `json:"callerDir,omitzero"`
}

// SubjectRef is an object that the target refers to.
type SubjectRef struct {
	Path   string `json:"path"`
	UID    string `json:"uid,omitzero"`
	Digest string `json:"digest,omitzero"`
}

// Digest returns the digest of s, over its canonical JSON.
func (s Subject) Digest() (string, error) {
	if len(s.Inputs) == 0 {
		s.Inputs = nil
	}
	// It is no claim about the action, and Traits leave it out too.
	s.Calls = slices.Clone(s.Calls)
	for i := range s.Calls {
		s.Calls[i].Assumed = false
	}
	d, err := jcs.Digest(s)
	if err != nil {
		return "", fmt.Errorf("digest run: %w", err)
	}
	return d, nil
}

// addChildPlugins adds to in the digests of the Packages of the kinds of the children
// below res, by name.
func addChildPlugins(in map[string]string, res *render.Result) {
	for _, c := range res.Children {
		if p := c.Result.Kind.Package; p != nil {
			in[p.Name()] = p.Digest
		}
		addChildPlugins(in, c.Result)
	}
}

// refsOf returns the objects that rendered says a target refers to through
// fields with x-up1x-ref.
func refsOf(rendered render.Rendered) []SubjectRef {
	var refs []SubjectRef
	for _, r := range rendered.References {
		if r.Via == render.ViaRefs {
			continue
		}
		refs = append(refs, SubjectRef{Path: r.Path, UID: r.UID, Digest: r.Digest})
	}
	return refs
}
