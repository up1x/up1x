package apply

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/store"
)

// Reasons of an apply that is refused.
const (
	// ReasonKindNotApplicable refuses an object of a kind that only the
	// kernel writes, or of a kind that only the root files declare, sent by
	// another field manager.
	ReasonKindNotApplicable = "KindNotApplicable"
	// ReasonReservedLabel refuses a label or an annotation whose key starts
	// with up1x.dev/, which only the kernel writes, but for
	// object.AnnotationOwnership, which a child that its Composition has does not take.
	ReasonReservedLabel = "ReservedLabel"
	// ReasonForceByAgent refuses force from an agent.
	ReasonForceByAgent = "ForceByAgent"
	// ReasonFieldConflict refuses a write of another value to a part that
	// another field manager owns.
	ReasonFieldConflict = "FieldConflict"
	// ReasonDiffChanged refuses an apply that would not do what the dry run
	// it expects showed.
	ReasonDiffChanged = "DiffChanged"
	// ReasonDeletionInProgress refuses an object whose name the object it
	// replaces still holds: the Run that deletes it has started, or its
	// outcome is not known.
	ReasonDeletionInProgress = "DeletionInProgress"
	// ReasonInvalidSpec refuses an object that is not valid, or root files
	// and Packages with problems, which ProblemDetails then lists.
	ReasonInvalidSpec = "InvalidSpec"
	// ReasonWorkspaceNotTrusted refuses a workspace with Packages from outside
	// that the user does not trust as it is now.
	ReasonWorkspaceNotTrusted = "WorkspaceNotTrusted"
	// ReasonAgentCannotTrust refuses trust, or the confirmation of new
	// Packages, from an agent.
	ReasonAgentCannotTrust = "AgentCannotTrust"
	// ReasonOwnerAppliesFirst refuses an apply by an agent to a workspace that its
	// owner has not applied yet.
	ReasonOwnerAppliesFirst = "OwnerAppliesFirst"
	// ReasonLockOutdated refuses a locked apply whose lock would change;
	// LockDetails lists the changes.
	ReasonLockOutdated = "LockOutdated"
	// ReasonWorkspaceChanged refuses an apply or a trust whose Packages were
	// fetched for other root files or another lock file than it reads.
	ReasonWorkspaceChanged = "WorkspaceChanged"
	// ReasonPackageNotFetched refuses a check of root files with a Package
	// from git that the cache does not hold, since a check fetches nothing.
	ReasonPackageNotFetched = "PackageNotFetched"
	// ReasonPackageInUse refuses to remove a Package, or a kind of one,
	// while objects of its kinds exist; InUseDetails lists them.
	ReasonPackageInUse = "PackageInUse"
	// ReasonLayerRequired refuses an apply to a store that has no record
	// of a layer when the workspace has layer files.
	ReasonLayerRequired = "LayerRequired"
	// ReasonLayerNotFound refuses a layer that has no file.
	ReasonLayerNotFound = "LayerNotFound"
	// ReasonObjectInUse refuses to delete objects that objects left out of
	// the delete still refer to; InUseByDetails lists them.
	ReasonObjectInUse = "ObjectInUse"
	// ReasonRunNotEnded refuses to delete a Run that has not ended, or that is part of
	// one that has not.
	ReasonRunNotEnded = "RunNotEnded"
	// ReasonNotFound refuses to delete or revert an object that does not
	// exist, or a revision that the store does not have.
	ReasonNotFound = "NotFound"
)

// Error is an apply that is refused, with a code of the protocol, a reason
// and, for some reasons, details: ConflictDetails for FieldConflict,
// NotTrustedDetails for WorkspaceNotTrusted,
// DeletionDetails for DeletionInProgress, ProblemDetails for InvalidSpec
// from the root files and Packages, InvalidDetails for InvalidSpec from
// stored objects that do not fit what an apply installs, LockDetails for LockOutdated,
// InUseDetails for PackageInUse and LayerDetails for LayerRequired and
// LayerNotFound.
type Error struct {
	Code    jsonrpc.Code
	Reason  string
	Message string
	Details any
	// target is the one object the error is about, if it is about one, and
	// problems are what is wrong with it. effective is the effective spec that
	// the plugin of its kind refused, if that did.
	target    object.Key
	problems  []schema.Problem
	effective map[string]any
}

func (e *Error) Error() string {
	return fmt.Sprintf("%s: %s", e.Reason, e.Message)
}

// Is reports whether target is an *Error with the same code and reason, or
// with the same code and no reason.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Code == e.Code && (t.Reason == "" || t.Reason == e.Reason)
}

// NotTrustedDetails are the details of a WorkspaceNotTrusted, for the question
// whether to trust it.
type NotTrustedDetails struct {
	Workspace string `json:"workspace"`
	// LockChanged reports that the user trusted the workspace, with another
	// up1x.lock than it has now.
	LockChanged bool `json:"lockChanged"`
	// Packages are the items under packages in its files that come from outside the
	// workspace.
	Packages []string `json:"packages"`
	// Digest is that of these Packages and of up1x.lock, for the Expect of a
	// TrustRequest.
	Digest string `json:"digest"`
}

// Conflict is a part of an object that another field manager owns.
type Conflict struct {
	Target render.ObjectRef `json:"target"`
	// Field is the JSON Pointer of the part within the object, such as
	// /spec/env or /metadata/labels/tier.
	Field string `json:"field"`
	Owner string `json:"owner"`
}

// ConflictDetails are the details of a FieldConflict.
type ConflictDetails struct {
	Conflicts []Conflict `json:"conflicts"`
}

// DeletionDetails are the details of a DeletionInProgress: the object and
// the Run that deletes it.
type DeletionDetails struct {
	Target render.ObjectRef `json:"target"`
	Run    string           `json:"run"`
}

func errorf(code jsonrpc.Code, reason, format string, args ...any) *Error {
	return &Error{Code: code, Reason: reason, Message: fmt.Sprintf(format, args...)}
}

// ProblemDetails are the details of root files or Packages with problems.
type ProblemDetails struct {
	Problems []Problem `json:"problems"`
}

// Problem is a problem at a place in a file. Line and Column are zero when
// the place within the file is not known, and File is empty when no file writes it.
type Problem struct {
	File    string `json:"file,omitzero"`
	Line    int    `json:"line,omitzero"`
	Column  int    `json:"column,omitzero"`
	Message string `json:"message"`
}

// LockDetails are the details of a locked apply whose lock would change.
type LockDetails struct {
	Changes []string `json:"changes"`
}

// InUseDetails are the details of a Package that cannot be removed.
type InUseDetails struct {
	Package string             `json:"package"`
	Objects []render.ObjectRef `json:"objects"`
	// Runs are the Runs that delete the built-in objects of the Package
	// that remain; the Package is removed by an apply after them.
	Runs []string `json:"runs,omitzero"`
	// Installed is what the Runs need the kernel to have installed, when it
	// has nothing installed.
	Installed *Installed `json:"-"`
}

// InUseByDetails are the details of a delete refused with
// ReasonObjectInUse.
type InUseByDetails struct {
	Objects []ReferrerConflict `json:"objects"`
}

// ReferrerConflict is an object to delete and the objects that are not
// deleted and refer to it, without those that the principal may not get.
type ReferrerConflict struct {
	Target    render.ObjectRef   `json:"target"`
	Referrers []render.ObjectRef `json:"referrers"`
}

// LayerDetails are the details of a layer that is required or not found:
// the layers that the workspace has files for.
type LayerDetails struct {
	Layers []string `json:"layers"`
}

// InvalidDetails are the details of stored objects that no longer fit their
// kinds as an apply of the workspace would install them.
type InvalidDetails struct {
	Objects []InvalidObject `json:"objects"`
}

// InvalidObject is an object with what is wrong with it.
type InvalidObject struct {
	Target   render.ObjectRef `json:"target"`
	Problems []FieldProblem   `json:"problems"`
}

// FieldProblem is a problem with the field of an object at a JSON Pointer.
type FieldProblem struct {
	Field   string `json:"field"`
	Message string `json:"message"`
	// File, Line and Column are where a file of the workspace writes the field.
	File   string `json:"file,omitzero"`
	Line   int    `json:"line,omitzero"`
	Column int    `json:"column,omitzero"`
}

// invalidObjects collects stored objects that no longer fit their kinds. A
// nil one takes none.
type invalidObjects struct {
	// newOnly leaves out those that did not render before either: they stay noted as
	// that, and the others go on.
	newOnly  bool
	objects  []InvalidObject
	messages []string
}

// add takes err, from rendering an object that the store holds as cur, and
// reports whether it did: only an error about the object itself is taken. An
// object that is not stored yet has no version to go on with, for the
// objects that refer to it.
func (b *invalidObjects) add(cur *store.Record, err error) bool {
	ae, ok := errors.AsType[*Error](err)
	if b == nil || cur == nil || !ok || len(ae.problems) == 0 {
		return false
	}
	o := InvalidObject{Target: refOf(cur.Object)}
	if slices.ContainsFunc(b.objects, func(p InvalidObject) bool { return p.Target == o.Target }) {
		return true
	}
	for _, p := range ae.problems {
		o.Problems = append(o.Problems, FieldProblem{Field: p.Pointer, Message: p.Message})
	}
	b.objects, b.messages = append(b.objects, o), append(b.messages, ae.Message)
	return true
}

// refuses reports whether an object that the store holds as cur, and that does not
// render now, is an error rather than noted as that. keep says that there is no apply to
// refuse.
func (b *invalidObjects) refuses(cur store.Record, keep bool) bool {
	return b != nil && !b.newOnly || !keep && failure(cur) == ""
}

// err returns the error that lists what b took, or nil.
func (b *invalidObjects) err() error {
	if b == nil || len(b.objects) == 0 {
		return nil
	}
	e := invalid("%d objects do not fit the Packages to install, so nothing changes: %s", len(b.objects), strings.Join(b.messages, "; "))
	e.Details = InvalidDetails{Objects: b.objects}
	return e
}
