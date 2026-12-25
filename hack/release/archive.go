package main

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path/filepath"
)

// writeArchive writes the archive named name, a .tar.gz of files without their
// folders, in their order. The same content gives the same bytes on every
// machine, which the tar and gzip of different systems do not: the archive
// holds no time and no user.
func writeArchive(name string, files []string) (err error) {
	out, err := os.Create(name) //nolint:gosec // the file that the caller asks for
	if err != nil {
		return err
	}
	z := gzip.NewWriter(out)
	t := tar.NewWriter(z)
	defer func() { err = errors.Join(err, t.Close(), z.Close(), out.Close()) }()
	for _, file := range files {
		if err := add(t, file); err != nil {
			return err
		}
	}
	return nil
}

// add adds file to t, executable when it is so for its owner.
func add(t *tar.Writer, file string) error {
	f, err := os.Open(file) //nolint:gosec // a file that the caller names
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	mode := int64(0o644)
	if info.Mode()&0o100 != 0 {
		mode = 0o755
	}
	if err := t.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: filepath.Base(file), Mode: mode, Size: info.Size()}); err != nil {
		return err
	}
	_, err = io.Copy(t, f)
	return err
}
