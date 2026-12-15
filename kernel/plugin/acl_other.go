//go:build !darwin

package plugin

// aclGrants returns nil: elsewhere the mode shows what an access control
// list allows, as the bits of the group hold its mask.
func aclGrants(string, string) error { return nil }
