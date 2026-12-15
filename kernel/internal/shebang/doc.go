// Package shebang reads the interpreter that the first line of a script
// names, and the program that env runs as such an interpreter, so that up1x
// can check what runs as root besides the script itself.
//
// The SDK keeps a copy of read.go, which a test keeps in step with it.
package shebang
