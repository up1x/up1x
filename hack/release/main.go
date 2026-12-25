// Command release makes parts of a release of up1x or of a plugin: the archive
// of up1x, the licenses of what is in a program, and the notes of the release.
// dist.sh makes the rest.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
)

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "release:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer) error {
	switch {
	case len(args) >= 3 && args[0] == "archive":
		return writeArchive(args[1], args[2:])
	case len(args) >= 3 && args[0] == "licenses":
		return writeLicenses(ctx, out, args[1], args[2:])
	case len(args) == 3 && args[0] == "notes":
		return writeNotes(ctx, out, args[1], args[2])
	}
	return errors.New("usage: release archive <archive> <file>..., release licenses <folder> <os>/<arch>..., or release notes <component> <version>")
}
