// Package catalog knows the kinds a workspace can use: the eleven kernel
// kinds and the kinds that its Packages bring.
//
// Install checks the Packages of a workspace against each other and
// against its Project before anything of them is used: who owns each group
// and kind, which plugin owns which kind and what it may do, the shorthand
// keys, the dependencies, the built-in objects and the traits that the root
// files make heavier. Resolve then turns the objects that the root files
// write under shorthand keys into objects of the kinds that claim the keys,
// and checks that every manifest of a Package kind names an installed kind
// and version.
//
// The kernel knows no kind of any Package in advance, official or not:
// every rule here holds for any kind.
package catalog
