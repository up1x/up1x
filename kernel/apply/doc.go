// Package apply stores the declared spec of objects, as server-side apply:
// each part of a declared object has one field manager that owns it, and an
// apply is the whole intent of one field manager for the objects it sends.
//
// An apply only stores: it renders what it stores and the objects that
// depend on it, but every effect outside the store comes from a Run.
package apply
