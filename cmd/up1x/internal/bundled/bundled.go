// Package bundled gives the kernel the plugins that are part of up1x, which it
// knows by no name.
package bundled

import (
	"github.com/up1x/up1x/kernel/packages"
	"github.com/up1x/up1x/plugins"
)

// Packages returns the Packages of the plugins that are part of up1x.
func Packages() []packages.Bundle {
	all := plugins.All()
	out := make([]packages.Bundle, len(all))
	for i, p := range all {
		out[i] = packages.Bundle{Name: p.Name, Files: p.Files, Args: p.Args()}
	}
	return out
}
