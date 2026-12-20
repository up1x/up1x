// Package packages loads the Packages that a Project lists under packages.
//
// A local Package is a folder near the workspace, written as a path relative
// to it, such as ./plugins/exec. It must be
// inside the git repository that holds the workspace, or inside the
// workspace when there is no repository, and every path it names must stay
// inside its own folder. Files are read through an os.Root, so no path,
// symbolic links included, leads out.
//
// Any other Package comes from a git repository, through the git of the
// system. Its version is the highest tag that its requirement matches, or
// the one the lock file records, and its files are read from the commit of
// that tag into a cache. Nothing of the repository runs: no hook, filter or
// submodule.
// The program of its plugin comes from the GitHub release of that tag, with the
// checksum that the lock file records.
//
// The folder of a Package holds one up1x-package.yaml, in the short form or
// as a Package manifest. The files its definitions, policies and objects
// patterns match are read as manifests. The digest of its content covers
// exactly the files the Package uses, so editing a README does not change
// it.
package packages
