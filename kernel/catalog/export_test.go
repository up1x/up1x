package catalog

import (
	"io/fs"

	"github.com/up1x/up1x/kernel/manifest"
	"github.com/up1x/up1x/kernel/packages"
	"github.com/up1x/up1x/kernel/userconfig"
	"github.com/up1x/up1x/kernel/yamlval"
)

// InstallWithInterfaces is Install with the Interfaces of the kernel read
// from the YAML files of ifaces instead of those that spec holds.
func InstallWithInterfaces(project *manifest.Manifest, pkgs []*packages.Package, cfg *userconfig.Config, ifaces fs.FS) (*Catalog, yamlval.Errors, error) {
	ms, err := readInterfaces(ifaces)
	if err != nil {
		return nil, nil, err
	}
	return install(&installer{cfg: cfg}, project, pkgs, ms)
}
