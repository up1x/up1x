package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
)

// licenseFile matches the names of the files with the terms of a module, such
// as LICENSE-3RD-PARTY.md, but not source code such as license.go.
var licenseFile = regexp.MustCompile(`(?i)^(licen[cs]e|notice|copying)([-._].*)?$`)

// linked is a package that is in a program, as go list prints it.
type linked struct {
	Dir, Root string
	Standard  bool
	Module    *struct{ Path, Version, Dir string }
}

// listLinked returns the packages in the program of the package in folder when
// it is built for system, written <os>/<arch>.
func listLinked(ctx context.Context, folder, system string) ([]linked, error) {
	goos, arch, _ := strings.Cut(system, "/")
	cmd := exec.CommandContext(ctx, "go", "list", "-deps", "-json=Dir,Root,Standard,Module", ".")
	cmd.Dir, cmd.Stderr = folder, os.Stderr
	cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+arch)
	list, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("list the packages in %s for %s: %w", folder, system, err)
	}
	var out []linked
	for d := json.NewDecoder(bytes.NewReader(list)); ; {
		var p linked
		if err := d.Decode(&p); errors.Is(err, io.EOF) {
			return out, nil
		} else if err != nil {
			return nil, err
		}
		if !p.Standard && p.Module == nil {
			return nil, fmt.Errorf("the package in %s has no module", p.Dir)
		}
		out = append(out, p)
	}
}

// writeLicenses writes to out the terms of what is in the program of the
// package in folder and is not part of up1x: Go, and each module that has a
// package in it on one of systems.
func writeLicenses(ctx context.Context, out io.Writer, folder string, systems []string) error {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return errors.New("the program has no build info")
	}
	// The root of each module, by its path and version, and the folders of its
	// packages.
	roots, folders := map[string]string{}, map[string]map[string]bool{}
	for _, system := range systems {
		packages, err := listLinked(ctx, folder, system)
		if err != nil {
			return err
		}
		for _, p := range packages {
			name, root := "Go "+strings.TrimPrefix(runtime.Version(), "go"), p.Root
			if !p.Standard {
				if p.Module.Path == info.Main.Path || strings.HasPrefix(p.Module.Path, info.Main.Path+"/") {
					continue
				}
				name, root = p.Module.Path+" "+p.Module.Version, p.Module.Dir
			}
			if folders[name] == nil {
				roots[name], folders[name] = root, map[string]bool{}
			}
			folders[name][p.Dir] = true
		}
	}
	w := bufio.NewWriter(out)
	for _, name := range slices.Sorted(maps.Keys(roots)) {
		files, err := licenseFiles(roots[name], slices.Collect(maps.Keys(folders[name])))
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		for _, f := range files {
			text, err := fs.ReadFile(os.DirFS(roots[name]), f)
			if err != nil {
				return err
			}
			line := strings.Repeat("=", 80)
			_, _ = fmt.Fprintf(w, "%s\n%s: %s\n%s\n\n%s\n\n", line, name, f, line, strings.TrimSpace(string(text)))
		}
	}
	return w.Flush()
}

// licenseFiles returns the paths under root, sorted, of the files with terms
// in folders and in those above them up to root: the terms of a folder in a
// module may differ. None at all is an error.
func licenseFiles(root string, folders []string) ([]string, error) {
	found := map[string]bool{}
	for _, dir := range folders {
		rel, err := filepath.Rel(root, dir)
		if err != nil || !filepath.IsLocal(rel) {
			return nil, fmt.Errorf("its package in %s is not under %s", dir, root)
		}
		for ; ; rel = filepath.Dir(rel) {
			entries, err := os.ReadDir(filepath.Join(root, rel))
			if err != nil {
				return nil, err
			}
			for _, e := range entries {
				if e.Type().IsRegular() && licenseFile.MatchString(e.Name()) && filepath.Ext(e.Name()) != ".go" {
					found[filepath.ToSlash(filepath.Join(rel, e.Name()))] = true
				}
			}
			if rel == "." {
				break
			}
		}
	}
	if len(found) == 0 {
		return nil, errors.New("it has no file with its license")
	}
	// Those of the module itself come first.
	return slices.SortedFunc(maps.Keys(found), func(a, b string) int {
		return cmp.Or(cmp.Compare(strings.Count(a, "/"), strings.Count(b, "/")), strings.Compare(a, b))
	}), nil
}
