package sdk

import "fmt"

// ScopeShort returns the last 8 characters of a fencingScope, for names
// that have little room, such as the names of service units.
func ScopeShort(scope string) string {
	if len(scope) <= 8 {
		return scope
	}
	return scope[len(scope)-8:]
}

// CheckScope compares the fencingScope a resource is marked with, found in
// a label or tag the plugin wrote when it created the resource, with the
// fencingScope of the Request. A resource without a mark (found is empty)
// passes. A resource marked by another Store is a Conflict: it is taken
// over only through up1x adopt.
func CheckScope(found, want string) error {
	if found == "" || found == want {
		return nil
	}
	return &Error{
		Code:    CodeConflict,
		Reason:  "ScopeConflict",
		Message: fmt.Sprintf("resource belongs to fencingScope %s, not %s; take it over with up1x adopt", found, want),
	}
}
