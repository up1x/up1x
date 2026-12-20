package lock

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"go.yaml.in/yaml/v4"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/internal/atomicfile"
	"github.com/up1x/up1x/kernel/internal/rootfile"
	"github.com/up1x/up1x/kernel/packages"
	"github.com/up1x/up1x/kernel/policy"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/userconfig"
	"github.com/up1x/up1x/kernel/value"
	"github.com/up1x/up1x/kernel/yamlval"
	"github.com/up1x/up1x/spec"
)

// File is the name of the lock file at the root of a workspace.
const File = "up1x.lock"

// SchemaVersion is the version of the format of the lock file that this
// package reads and writes.
const SchemaVersion = 1

// header is the comment on the first line of the lock file.
const header = "# up1x.lock is written by up1x. Do not edit it by hand.\n"

var lockSchema = sync.OnceValues(func() (*schema.Schema, error) {
	doc, err := value.Decode(spec.LockSchema())
	if err != nil {
		return nil, fmt.Errorf("schema of %s: %w", File, err)
	}
	s, err := schema.Compile(doc)
	if err != nil {
		return nil, fmt.Errorf("schema of %s: %w", File, err)
	}
	return s, nil
})

// Lock is what a workspace has installed.
type Lock struct {
	SchemaVersion int `json:"schemaVersion" yaml:"schemaVersion"`
	// Policies is the digest of the Policies of the workspace, or empty
	// when no set of Policies was given.
	Policies string `json:"policies,omitzero" yaml:"policies,omitempty"`
	// Interfaces are the Interfaces that the kernel brings to every
	// Project, sorted by name.
	Interfaces []Definition `json:"interfaces,omitzero" yaml:"interfaces,omitempty"`
	// Packages are sorted by name.
	Packages []Package `json:"packages,omitzero" yaml:"packages,omitempty"`
}

// Package is an installed Package.
type Package struct {
	Name string `json:"name" yaml:"name"`
	// Source is the item of packages that names the Package, as written.
	Source  string `json:"source" yaml:"source"`
	Version string `json:"version" yaml:"version"`
	// Commit is the git commit of a Package that is not local.
	Commit string `json:"commit,omitzero" yaml:"commit,omitempty"`
	// Digest is the digest of the content of the Package.
	Digest string `json:"digest" yaml:"digest"`
	// Binaries are the archives that hold the program of the plugin of a
	// Package from git, sorted by name.
	Binaries []packages.Binary `json:"binaries,omitzero" yaml:"binaries,omitempty"`
	// OfficialSource marks a Package accepted through an official source of
	// the user configuration.
	OfficialSource bool `json:"officialSource,omitzero" yaml:"officialSource,omitempty"`
	// Definitions are sorted by name.
	Definitions []Definition `json:"definitions,omitzero" yaml:"definitions,omitempty"`
	// Proposals are the policy proposals of the Package that the root files
	// refer to, sorted by name.
	Proposals []Proposal `json:"proposals,omitzero" yaml:"proposals,omitempty"`
}

// Proposal is a policy proposal of an installed Package that the root files
// refer to.
type Proposal struct {
	Name string `json:"name" yaml:"name"`
	// Digest is the digest of the proposal.
	Digest string `json:"digest" yaml:"digest"`
}

// Definition is a Definition of an installed Package, or of an Interface
// that the kernel brings.
type Definition struct {
	Name string `json:"name" yaml:"name"`
	// Schema is the digest of the schema of its version; for an Interface
	// that the kernel brings, of its whole spec.
	Schema string `json:"schema" yaml:"schema"`
}

// Compute returns the lock of the Packages pkgs, which Install has made the
// catalog cat of, and of the Policies set loaded against it. A nil set
// leaves the Policies out.
func Compute(cat *catalog.Catalog, pkgs []*packages.Package, set *policy.Set) *Lock {
	l := &Lock{SchemaVersion: SchemaVersion}
	proposals := map[string][]Proposal{}
	if set != nil {
		l.Policies = set.Digest()
		for ref, digest := range set.Proposals {
			pkg, name, _ := strings.Cut(ref, "/")
			proposals[pkg] = append(proposals[pkg], Proposal{Name: name, Digest: digest})
		}
	}
	defs := map[*packages.Package][]Definition{}
	for _, k := range cat.Kinds() {
		def := func() Definition {
			return Definition{Name: k.Definition.Object.Metadata.Name, Schema: k.SchemaDigest}
		}
		switch {
		case k.Package != nil:
			defs[k.Package] = append(defs[k.Package], def())
		case k.BuiltIn():
			l.Interfaces = append(l.Interfaces, def())
		}
	}
	for _, p := range pkgs {
		l.Packages = append(l.Packages, Package{
			Name:           p.Name(),
			Source:         p.Source.Item,
			Version:        p.Version.String(),
			Commit:         p.Commit,
			Digest:         p.Digest,
			Binaries:       p.Binaries,
			OfficialSource: cat.OfficialSource(p),
			Definitions:    defs[p],
			Proposals:      proposals[p.Name()],
		})
	}
	l.sort()
	return l
}

// Pins returns what l records of each Package from git, by its source.
func (l *Lock) Pins() map[string]packages.Pin {
	pins := map[string]packages.Pin{}
	for _, p := range l.Packages {
		if p.Commit != "" {
			pins[p.Source] = packages.Pin{Version: p.Version, Commit: p.Commit, Digest: p.Digest, Binaries: p.Binaries}
		}
	}
	return pins
}

// sort puts the Interfaces, the Packages and their Definitions in name
// order.
func (l *Lock) sort() {
	slices.SortFunc(l.Interfaces, func(a, b Definition) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortFunc(l.Packages, func(a, b Package) int { return cmp.Compare(a.Name, b.Name) })
	for i := range l.Packages {
		slices.SortFunc(l.Packages[i].Definitions, func(a, b Definition) int { return cmp.Compare(a.Name, b.Name) })
		slices.SortFunc(l.Packages[i].Proposals, func(a, b Proposal) int { return cmp.Compare(a.Name, b.Name) })
	}
}

// Read reads the lock file of the workspace at root. A missing file gives
// an error that wraps fs.ErrNotExist. Problems in the file are returned
// together as a yamlval.Errors.
func Read(root *os.Root) (*Lock, error) {
	data, err := rootfile.Read(root, File)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", File, err)
	}
	docs, err := yamlval.Parse(File, data)
	if err != nil {
		return nil, err
	}
	if len(docs) != 1 {
		return nil, yamlval.Errors{{Pos: yamlval.Position{File: File}, Msg: File + " holds one document; write it again with up1x"}}
	}
	d := &docs[0]
	if v, ok := d.Value["schemaVersion"].(json.Number); ok {
		if n, err := v.Int64(); err == nil && n > SchemaVersion {
			return nil, yamlval.Errors{d.ErrorAt("/schemaVersion", fmt.Sprintf("%s is written in format version %d, newer than version %d that this up1x reads; update up1x", File, n, SchemaVersion))}
		}
	}
	s, err := lockSchema()
	if err != nil {
		return nil, err
	}
	if err := s.Validate(d.Value); err != nil {
		ve, ok := errors.AsType[*schema.ValidationError](err)
		if !ok {
			return nil, err
		}
		var errs yamlval.Errors
		for _, p := range ve.Problems {
			errs.Add(d.Position(p.Pointer), p.Message)
		}
		return nil, errs
	}
	l := &Lock{}
	if err := value.UnmarshalValue(d.Value, l); err != nil {
		return nil, fmt.Errorf("read %s: %w", File, err)
	}
	if errs := duplicates(d, l); len(errs) > 0 {
		return nil, errs
	}
	return l, nil
}

// duplicates returns a problem for each Package of l, read from d, whose
// name an earlier Package has, and for each Definition whose name an
// earlier Definition of the same Package has, and the same for its archives.
// A lock lists each once.
func duplicates(d *yamlval.Document, l *Lock) yamlval.Errors {
	var errs yamlval.Errors
	pkgs := map[string]bool{}
	for i, p := range l.Packages {
		if pkgs[p.Name] {
			errs.Add(d.Position(fmt.Sprintf("/packages/%d/name", i)), fmt.Sprintf("Package %s is listed twice in %s; write the lock again with up1x", p.Name, File))
		}
		pkgs[p.Name] = true
		defs := map[string]bool{}
		for j, def := range p.Definitions {
			if defs[def.Name] {
				errs.Add(d.Position(fmt.Sprintf("/packages/%d/definitions/%d/name", i, j)), fmt.Sprintf("Definition %s of Package %s is listed twice in %s; write the lock again with up1x", def.Name, p.Name, File))
			}
			defs[def.Name] = true
		}
		binaries := map[string]bool{}
		for j, b := range p.Binaries {
			if binaries[b.Name] {
				errs.Add(d.Position(fmt.Sprintf("/packages/%d/binaries/%d/name", i, j)), fmt.Sprintf("archive %s of Package %s is listed twice in %s; write the lock again with up1x", b.Name, p.Name, File))
			}
			binaries[b.Name] = true
		}
	}
	return errs
}

// Encode returns the lock file of l. The same lock always gives the same
// bytes.
func Encode(l *Lock) ([]byte, error) {
	c := *l
	c.Packages = slices.Clone(l.Packages)
	for i := range c.Packages {
		c.Packages[i].Definitions = slices.Clone(c.Packages[i].Definitions)
		c.Packages[i].Proposals = slices.Clone(c.Packages[i].Proposals)
	}
	c.sort()
	var buf bytes.Buffer
	buf.WriteString(header)
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&c); err != nil {
		return nil, fmt.Errorf("encode %s: %w", File, err)
	}
	if err := enc.Close(); err != nil {
		return nil, fmt.Errorf("encode %s: %w", File, err)
	}
	return buf.Bytes(), nil
}

// Write replaces the lock file of the workspace at root with l.
func Write(root *os.Root, l *Lock) error {
	data, err := Encode(l)
	if err != nil {
		return err
	}
	return atomicfile.Write(root, File, data, 0o644)
}

// FileDigest returns the digest of the bytes of the lock file of the
// workspace at root, "sha256:" and their lowercase hex SHA-256, or an empty
// string when the workspace has no lock file.
func FileDigest(root *os.Root) (string, error) {
	data, err := rootfile.Read(root, File)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read %s: %w", File, err)
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// CheckOfficialSources returns an error, naming dev.officialSources, for
// each Package of l that was accepted through an official source when the
// user configuration cfg does not cover its folder. dir is the workspace
// folder, which local sources are relative to.
func (l *Lock) CheckOfficialSources(dir string, cfg *userconfig.Config) error {
	var errs []error
	for _, p := range l.Packages {
		if !p.OfficialSource {
			continue
		}
		if cfg != nil && cfg.OfficialSource(filepath.Join(dir, filepath.FromSlash(p.Source))) {
			continue
		}
		errs = append(errs, fmt.Errorf("%s installs Package %s from %s as an official source of up1x, but dev.officialSources in the user configuration does not cover that folder; add the working copy of up1x to dev.officialSources", File, p.Name, p.Source))
	}
	return errors.Join(errs...)
}
