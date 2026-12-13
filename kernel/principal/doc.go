// Package principal names who a Run acts for and how it reached the kernel.
//
// Every Run has an origin principal: the user or agent responsible for it,
// written user:<name> or agent:<user>. Policy, the defaults for agents and
// approvals all judge a Run by its origin principal, also when the kernel, a
// controller or a plugin created it; createdBy and the cause of a Run are
// recorded for audit only and never grant anything. group:<name> only ever
// appears in matches: group:owner holds the owner, and a Project declares
// its local groups.
//
// An agent runs as the same operating system user as the owner, so the
// kernel tells it apart by how it came in: through the surface mcp, or
// through a CLI whose process carries an agent marker in its environment.
// A marker can only lower what a caller may do. It is not a security
// boundary, since a dishonest agent can drop it, but it makes the defaults
// for agents apply to honest ones.
//
// A Run that the kernel derives from another inherits its origin principal,
// and an agent anywhere in the chain of causes makes the derived Run an
// agent's Run.
package principal
