// Package rbac judges what a principal may do by the Roles that the
// RoleBindings of the root files give it.
//
// Only a server, which many users share, judges rights: a local kernel has
// one user, and never loads a Set. The Roles, the RoleBindings and the groups
// are those the store holds, so a file that was not applied grants nothing.
//
// Everything that cannot be judged is refused: a rule whose when does not
// compile, fails, or depends on a value not known yet grants nothing, and
// neither does a rule with a when for an object that does not exist.
package rbac
