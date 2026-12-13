// Package policy loads the Policies of a workspace and judges Runs by them.
//
// Policies come from the root files alone: manifests, items of the short
// form in the Project, files those items name, and the proposals of
// Packages that the root files refer to. A Policy that is not valid fails
// the whole load.
//
// A Run is denied when any Policy that matches denies it. Otherwise its
// obligations are the merged requires of the Policies that match, plus a
// default obligation for irreversible and root actions and for agents, which
// only an allow that names it removes. Labels and specs written through the
// API never make an allow match; they still count for deny and require.
package policy
