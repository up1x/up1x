package catalog

import (
	"fmt"
	"strings"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/manifest"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/workspace"
	"github.com/up1x/up1x/kernel/yamlval"
)

// Resolve returns the objects of Package kinds that the root files declare:
// first each item under a shorthand key, as an object of the kind
// registered for the key, in the order of files.Shorthands, then each
// manifest of a Package kind, in the order of files.Manifests.
//
// A shorthand key that no kind is registered for, a manifest that does not
// name an installed kind and version, an object of an Interface, and an
// object that a manifest declares again are problems, returned together as
// a yamlval.Errors sorted by file, line and column. The specs are
// validated later, against the schemas of their kinds.
func (c *Catalog) Resolve(files *workspace.Files) ([]manifest.Manifest, error) {
	var errs yamlval.Errors
	var out []manifest.Manifest
	declared := map[object.Key]yamlval.Position{}
	for i := range files.Shorthands {
		s := &files.Shorthands[i]
		k, err := c.Shorthand(s.Key)
		if err != nil {
			// Once for all the items under the key.
			if i == 0 || files.Shorthands[i-1].Key != s.Key {
				errs.Add(s.KeyPosition, err.Error())
			}
			continue
		}
		m := manifest.New(object.Object{
			APIVersion: k.APIVersion(),
			Kind:       k.Names.Kind,
			Metadata:   s.Metadata,
			Spec:       s.Spec,
		}, s.Source())
		declared[m.Object.Key()] = m.Position("/metadata/name")
		out = append(out, m)
	}
	for _, m := range files.Manifests {
		if strings.HasPrefix(m.Object.APIVersion, kinds.Group+"/") {
			continue
		}
		k, err := c.ForObject(m.Object.APIVersion, m.Object.Kind)
		switch {
		case err != nil:
			errs.Add(m.Position("/kind"), err.Error())
			continue
		case k.Abstract():
			errs.Add(m.Position("/kind"), fmt.Sprintf("%s is an Interface, which has no objects of its own; declare an object of a kind that implements it", k.Name()))
			continue
		}
		key := m.Object.Key()
		if first, dup := declared[key]; dup {
			errs.Add(m.Position("/metadata/name"), fmt.Sprintf("%s %s is declared twice; it is first declared at %s", key.Kind, key.Name, first))
			continue
		}
		out = append(out, m)
	}
	if len(errs) > 0 {
		errs.Sort()
		return nil, errs
	}
	return out, nil
}
