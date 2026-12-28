package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"debug/elf"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// maxProgram is the most bytes that the archive of up1x for linux/amd64 has. Without a
// limit, nobody sees what makes every download larger.
const maxProgram = 13_000_000

// TestWhatMakeDistMadeHasNoSymbols looks into the archives for Linux in the folder
// UP1X_TEST_DIST, as make dist wrote them.
func TestWhatMakeDistMadeHasNoSymbols(t *testing.T) {
	t.Parallel()
	dist := os.Getenv("UP1X_TEST_DIST")
	if dist == "" {
		t.Skip("UP1X_TEST_DIST does not name the folder that make dist wrote to")
	}
	archives, err := filepath.Glob(filepath.Join(dist, "*_linux_*.tar.gz"))
	if err != nil || len(archives) == 0 {
		t.Fatalf("archives for Linux in %s = %q, %v; want some", dist, archives, err)
	}
	for _, name := range archives {
		for _, s := range programIn(t, name).Sections {
			if s.Name == ".symtab" || strings.HasPrefix(s.Name, ".debug_") {
				t.Errorf("the program in %s has the section %s", filepath.Base(name), s.Name)
			}
		}
	}
	up1x, err := filepath.Glob(filepath.Join(dist, "up1x_*_linux_amd64.tar.gz"))
	if err != nil || len(up1x) != 1 {
		t.Fatalf("archives of up1x = %q, %v; want one", up1x, err)
	}
	if info, err := os.Stat(up1x[0]); err != nil || info.Size() >= maxProgram {
		t.Errorf("%s has %d bytes, %v; want less than %d", filepath.Base(up1x[0]), info.Size(), err, maxProgram)
	}
}

// programIn returns the one ELF program in the archive name.
func programIn(t *testing.T, name string) *elf.File {
	t.Helper()
	f, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	for r := tar.NewReader(z); ; {
		if _, err := r.Next(); err != nil {
			t.Fatalf("%s has no ELF program: %v", name, err)
		}
		data, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		if p, err := elf.NewFile(bytes.NewReader(data)); err == nil {
			return p
		}
	}
}
