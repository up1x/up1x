// Package userconfig reads what belongs to a user rather than to a
// workspace: config.yaml, which the user writes, and the record of trusted
// workspaces in trust.yaml, which only up1x writes.
//
// Both live in the configuration folder of the user. The folder is checked
// before anything in it is read: it must belong to the user who runs up1x
// and must not be open to other users, and every file read in it must
// belong to that user. Values come only from these files, never from the
// environment or from a workspace.
package userconfig
