// Package overlay patches objects of the kinds of Packages with Overlays,
// so a workspace changes what a Package declares without copying it.
//
// An Overlay is a JSON Merge Patch (RFC 7396) of the spec, labels and
// annotations of the objects it targets: the objects of one kind, by name
// or by label selector. Overlays apply in name order, so of two Overlays
// that write the same field the one whose name sorts last wins. They
// select their targets by the labels the objects declare, before any
// Overlay applies, so which objects an Overlay patches never depends on
// the order. An Overlay only adds labels: a label the object has already,
// declared or added by an earlier Overlay, keeps its value.
//
// The objects of the eleven kernel kinds are never patched.
package overlay
