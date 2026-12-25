package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestTheTermsOfAModuleAreThoseAboveItsPackages(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for _, name := range []string{
		"LICENSE", "LICENSE-3RD-PARTY.md", "notice.txt", "Copying", "license.go", "licensed.md", "README.md",
		"used/deep/LICENCE", "used/deep/code.go", "unused/LICENSE",
	} {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := licenseFiles(root, []string{root, filepath.Join(root, "used", "deep")})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"Copying", "LICENSE", "LICENSE-3RD-PARTY.md", "notice.txt", "used/deep/LICENCE"}
	if d := cmp.Diff(want, got); d != "" {
		t.Errorf("files (-want +got):\n%s", d)
	}
}

func TestAModuleWithoutALicenseIsRefused(t *testing.T) {
	t.Parallel()
	if got, err := licenseFiles(t.TempDir(), nil); err == nil {
		t.Errorf("files = %v, want an error", got)
	}
}
