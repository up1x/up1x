package cli

import (
	"context"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/packages"
	"github.com/up1x/up1x/kernel/value"
)

// ownKinds returns the kinds that every workspace has, those of the kernel and of the
// Packages of up1x, with what the CLI reads of them. It asks no kernel.
func ownKinds(ctx context.Context, env *Env) ([]api.KindInfo, error) {
	var out []api.KindInfo
	for _, n := range kinds.KernelNames() {
		out = append(out, api.KindInfo{APIVersion: kinds.APIVersion, Names: n})
	}
	pkgs, err := packages.LoadBundled(ctx, env.Bundles, env.Version, env.Build)
	if err != nil {
		return nil, err
	}
	for _, p := range pkgs {
		for i := range p.Definitions {
			var d kinds.DefinitionSpec
			if err := value.UnmarshalValue(p.Definitions[i].Object.Spec, &d); err != nil {
				return nil, err
			}
			out = append(out, api.KindInfo{
				APIVersion: d.Group + "/" + d.Versions[0].Name, Names: d.Names, Package: p.Name(), Abstract: d.Abstract,
				Shorthand: d.Shorthand, DefaultAction: d.DefaultAction, Lifecycle: d.Lifecycle,
			})
		}
	}
	return out, nil
}
