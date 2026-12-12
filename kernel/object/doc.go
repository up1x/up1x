// Package object defines the envelope every kernel object shares and checks
// the syntax of its identifying fields.
//
// An object has an apiVersion, a kind, metadata, a spec and a status. The
// metadata has the JSON shape of Kubernetes ObjectMeta, restricted to the
// fields the kernel uses, plus ownership. Spec and status are kept in the
// value model of package value, so numbers keep their text.
//
// Metadata has no creationTimestamp: the uid is a version 7 UUID, which
// already holds the creation time. It has no managedFields either: which
// manager owns which field is kept by the store.
package object
