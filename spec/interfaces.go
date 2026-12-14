package spec

import (
	"embed"
	"io/fs"
)

//go:embed interfaces/*.yaml
var interfaces embed.FS

// Interfaces returns the folder of the Interfaces that the kernel brings
// to every Project: one YAML file per Interface, which holds its abstract
// Definition.
func Interfaces() fs.FS {
	sub, err := fs.Sub(interfaces, "interfaces")
	if err != nil {
		// The folder is embedded, so it is always there.
		panic(err)
	}
	return sub
}
