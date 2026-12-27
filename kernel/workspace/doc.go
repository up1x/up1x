// Package workspace finds the entry file of a workspace and loads its root
// files: the entry file and the files its include patterns match.
//
// Find picks the entry file from the command line, the environment, the
// user workspace, or a search upward from the working folder that stops
// before the home folder, at the edge of the file system, and before folders of other users.
//
// The entry file holds the one Project of the workspace, either in the short
// form, as its first document, or as a Project manifest, plus any other
// manifests. Included files hold manifests only. Every file is read through
// an os.Root, so no path, symbolic links included, can leave the workspace.
//
// Include patterns are doublestar globs relative to the workspace. They never
// match the entry file, the entry and layer files at the root of the
// workspace (up1x.yaml and up1x.<layer>.yaml, or .yml), or anything in the
// .up1x folder at the root, and they never reach into a folder that has an
// up1x.yaml or up1x.yml of its own: that folder is another workspace. The
// walk does not follow symbolic links to folders. A symbolic link to a file
// is read when it stays inside the workspace and rejected when it does not.
//
// A layer file, up1x.<layer>.yaml or .yml at the root, holds Overlays that
// apply only while its layer is active. Load lists the layers and rejects a
// layer file whose layer name is not a DNS-1123 label; LoadLayer reads the
// file of the active layer.
//
// Manifests of kernel kinds are validated here. Objects of plugin kinds, and
// the objects written under shorthand keys, are only checked for what makes
// their identity; their specs are validated once the Definitions of their
// kinds are installed.
package workspace
