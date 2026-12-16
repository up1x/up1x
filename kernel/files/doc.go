// Package files reads the files and folders of a workspace that a spec
// names, and keeps their content as blobs of the store.
//
// A field with the format up1x-file holds the path of a file, relative to
// the workspace. Read keeps the content of the file as a blob and gives
// {path, digest, size}. A field with the format up1x-dir holds the path of
// a folder: Read takes a snapshot of the files in it, leaving out those
// that .gitignore and .up1xignore files ignore, keeps the snapshot as one
// blob, a tar archive, and gives {path, digest, files, size}.
//
// No path leaves the workspace, through symbolic links neither. The same
// content always gives the same digest: a file that changes changes the
// digest, and a file that is ignored does not.
//
// Extract writes a snapshot into a folder, read-only, for a plugin that
// runs on the same machine.
package files
