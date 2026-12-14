package catalog

import (
	"fmt"
	"io/fs"
	"path"
	"slices"
	"sync"

	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/manifest"
	"github.com/up1x/up1x/kernel/value"
	"github.com/up1x/up1x/kernel/yamlval"
	"github.com/up1x/up1x/spec"
)

// interfacesDir is where the Interfaces that the kernel brings are kept,
// as their problems name it.
const interfacesDir = "spec/interfaces"

// builtInInterfaces are the Definitions of the Interfaces that the kernel
// brings, read once from spec.
var builtInInterfaces = sync.OnceValues(func() ([]manifest.Manifest, error) {
	return readInterfaces(spec.Interfaces())
})

// readInterfaces reads the Definitions in the YAML files of fsys, in the
// order of their names. Each file holds Definitions only.
func readInterfaces(fsys fs.FS) ([]manifest.Manifest, error) {
	names, err := fs.Glob(fsys, "*.yaml")
	if err != nil {
		return nil, fmt.Errorf("list the Interfaces of the kernel: %w", err)
	}
	slices.Sort(names)
	var out []manifest.Manifest
	var errs yamlval.Errors
	for _, name := range names {
		data, err := fs.ReadFile(fsys, name)
		if err != nil {
			return nil, fmt.Errorf("read the Interfaces of the kernel: %w", err)
		}
		docs, err := yamlval.Parse(path.Join(interfacesDir, name), data)
		if err != nil {
			return nil, err
		}
		for i := range docs {
			d := &docs[i]
			if !manifest.Is(d.Value) {
				errs.Add(d.Position(""), "a file of Interfaces holds Definitions only; this document has no apiVersion and kind")
				continue
			}
			m, merrs := manifest.Decode(d)
			if len(merrs) > 0 {
				errs = append(errs, merrs...)
				continue
			}
			if m.Object.Kind != kinds.Definition {
				errs.Add(m.Position("/kind"), "a file of Interfaces holds Definitions only; this manifest is of kind "+m.Object.Kind)
				continue
			}
			if verrs := m.Validate(); len(verrs) > 0 {
				errs = append(errs, verrs...)
				continue
			}
			out = append(out, m)
		}
	}
	if len(errs) > 0 {
		errs.Sort()
		return nil, errs
	}
	return out, nil
}

// interfaces checks the Definitions ms of the Interfaces that the kernel
// brings and adds them to the catalog, like the kernel kinds: every
// Project has them, without a Package.
func (in *installer) interfaces(ms []manifest.Manifest) {
	for i := range ms {
		m := &ms[i]
		k, ok := in.check(nil, m)
		if k == nil {
			continue
		}
		digest, err := jcs.Digest(m.Object.Spec)
		if err != nil {
			in.errs.Add(m.Position("/spec"), err.Error())
			continue
		}
		if !ok || !k.Spec.Abstract {
			continue
		}
		if _, dup := in.c.byName[k.Name()]; dup || in.c.builtIn[k.Group] {
			in.errs.Add(m.Position("/spec/group"), fmt.Sprintf("the kernel brings one Interface of group %s, and kind %s once", k.Group, k.Name()))
			continue
		}
		k.Origin = kinds.OriginKernel
		// The contract of an Interface is its whole spec: its status schema
		// and the inputs, outputs and traits of its actions.
		k.SchemaDigest = digest
		in.c.add(k)
		in.c.builtIn[k.Group] = true
	}
}

// BuiltIn reports whether the kind is an Interface that the kernel brings
// to every Project.
func (k *Kind) BuiltIn() bool {
	return k.Origin == kinds.OriginKernel && k.Definition != nil
}

// InterfaceName returns the name of the Interface that the abstract kind
// k is, <group>/<version>, as an implements and a slot write it.
func (k *Kind) InterfaceName() string {
	return k.Group + "/" + k.Version
}

// SecretSource returns the Interface whose implementors keep the values of
// Secrets elsewhere, and the name of its action that gives a value.
func (c *Catalog) SecretSource() (*Kind, string, error) {
	k, err := c.Interface(secretSourceGroup + "/v1")
	if err != nil {
		return nil, "", err
	}
	return k, secretSourceAction, nil
}

// SecretSourceOutput is the output of the action of the secret source
// Interface that holds the value.
const SecretSourceOutput = "value"

// decodeSpec decodes the spec of the Definition m.
func decodeSpec(m *manifest.Manifest) (*kinds.DefinitionSpec, error) {
	spec := new(kinds.DefinitionSpec)
	if err := value.UnmarshalValue(m.Object.Spec, spec); err != nil {
		return nil, err
	}
	return spec, nil
}
