package packages

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"

	"github.com/up1x/up1x/kernel/yamlval"
)

// bundledItem is the Item of the Source of a Bundled Package, which no item
// of packages names.
const bundledItem = "built-in"

// Bundle is a Package that is part of the up1x program.
type Bundle struct {
	// Name is the name of the Package, and Files the files of its folder.
	Name  string
	Files fs.FS
	// Args are the arguments with which the up1x program runs its plugin.
	Args []string
}

// LoadBundled loads the Packages that are part of an up1x of the version
// version. They have that version, so their files write none, and build, which
// tells apart two programs of one version, is part of their digest: that of the
// files alone would not tell that the program of the plugin is another.
func LoadBundled(ctx context.Context, bundles []Bundle, version, build string) ([]*Package, error) {
	l := &loader{}
	var out []*Package
	for _, b := range bundles {
		pl := l.folder(b.Files, &Package{Source: Source{Item: bundledItem, Kind: Bundled, Folder: b.Name}, Args: b.Args}, nil, yamlval.Position{})
		pl.version = version
		sum := sha256.Sum256([]byte(version + "\n" + build))
		pl.p.hashes[programPath] = hex.EncodeToString(sum[:])
		if p := pl.load(ctx); p != nil {
			out = append(out, p)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(l.errs) > 0 {
		l.errs.Sort()
		return nil, fmt.Errorf("the Packages of up1x: %w", l.errs)
	}
	return out, nil
}
