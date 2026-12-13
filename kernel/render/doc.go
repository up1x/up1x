// Package render computes the effective spec of an object and what the
// kernel derives from it.
//
// The effective spec is the spec as declared, with the Overlays that target
// the object applied, the defaults of the schema of its kind filled in, the
// nulls the schema does not accept dropped, and the ${...} templates in its
// string values evaluated, validated against the schema of its kind. An
// object whose kind is a Composition also gets the objects its Composition
// renders for it.
//
// Rendering takes two steps. Prepare checks an object and compiles its
// templates without reading other objects beyond their kinds, and tells
// which objects it depends on, so that a set of objects can be rendered in
// the order of their dependencies and a cycle among them found first.
// Render then evaluates the templates with the outputs of those objects as
// they are, and derives:
//
//   - the digest of the effective spec;
//   - the labels and annotations, each with where it comes from;
//   - whether writes through the API shaped the object, directly or
//     through an object it refers to;
//   - the effective traits, timeout, logs and inputs schema of each action;
//   - the objects that fields with x-up1x-ref refer to;
//   - for an object of a data kind, the status the kernel writes.
//
// An object that reads the outputs of an object that has none yet is not
// ready: Render gives a *NotReadyError, and the object waits for them.
package render
