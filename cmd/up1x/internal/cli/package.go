package cli

import (
	"cmp"
	"context"
	"errors"
	"path/filepath"
	"runtime"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/packages"
)

// cmdPackage checks a Package for its author and writes the files of its
// release. It runs nothing of the Package.
func cmdPackage(ctx context.Context, env *Env, args []string) error {
	f, err := parseFlags("package", args)
	if err != nil {
		return err
	}
	if len(f.args) != 1 || f.args[0] != "build" {
		return usage("usage: up1x package build [-f <manifest>] [--os <os>] [--arch <arch>] [-o <folder>]")
	}
	cfg, err := readConfig()
	if err != nil {
		return err
	}
	warnConfig(env, cfg)
	// under returns a path that the user wrote, relative to -C.
	under := func(p string) string {
		if filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(f.dir, p)
	}
	dir, file := cmp.Or(f.dir, "."), ""
	if f.file != "" {
		dir, file = filepath.Dir(under(f.file)), filepath.Base(f.file)
	}
	p, err := packages.LoadFile(ctx, dir, file)
	if err != nil {
		return usage("%v", err)
	}
	warns, err := catalog.Check(p, cfg)
	for _, w := range p.Warnings {
		say(env.Stderr, "warning: %s\n", w)
	}
	for _, w := range warns {
		say(env.Stderr, "warning: %v\n", w)
	}
	if err != nil {
		return usage("%v", err)
	}
	if p.Spec.Plugin == nil {
		say(env.Stdout, "%s\n%s\n", msg(msgPackageValid, p.Name(), p.Version, p.Digest), msg(msgPackageNoRelease))
		return nil
	}
	rel, err := packages.WriteRelease(p, under(cmp.Or(f.out, "dist")), cmp.Or(f.goos, runtime.GOOS), cmp.Or(f.goarch, runtime.GOARCH))
	if errors.Is(err, packages.ErrSystem) {
		return usage("%v", err)
	}
	if err != nil {
		return err
	}
	say(env.Stdout, "%s\n%s\n", msg(msgPackageWritten, rel.Archive), msg(msgPackageWritten, rel.Checksums))
	say(env.Stdout, "%s\n", msg(msgPackageValid, p.Name(), p.Version, rel.Digest))
	return nil
}
