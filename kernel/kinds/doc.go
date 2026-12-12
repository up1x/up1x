// Package kinds defines the spec types of the kernel kinds that are written
// in files: Project, Package, Definition, Policy, Role, RoleBinding, Secret
// and Overlay.
//
// The types describe shape only. Structural rules, such as closed enums and
// required fields, are checked by the kind schemas, and semantic rules, such
// as exactly one owner, by the code that uses each kind. Free-form parts
// (JSON Schema, templates, patches, call arguments) stay in the value model
// of package value, so their numbers keep their text.
//
// Decoding never fills in defaults: a spec is kept exactly as it was
// written, and a default is read through a method of its type. Where an
// absent field means something different from an empty one, the field is a
// pointer.
package kinds
