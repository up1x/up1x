package lock_test

import (
	"os"
	"path/filepath"
	"testing"
	"unicode/utf8"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/lock"
)

// FuzzEncodeReadsBack checks that any lock reads back as it was written,
// whatever its strings look like in YAML.
func FuzzEncodeReadsBack(f *testing.F) {
	for _, seed := range [][3]string{
		{"exec", "./plugins/exec", "0.1.0-alpha.1"},
		{"123", "on", "1e3"},
		{"null", "~", "true"},
		{"- a", "#x", "'\"\\\t"},
	} {
		f.Add(seed[0], seed[1], seed[2])
	}
	digest := "sha256:" + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	f.Fuzz(func(t *testing.T, name, source, version string) {
		for _, s := range []string{name, source, version} {
			if !utf8.ValidString(s) {
				t.Skip()
			}
		}
		l := &lock.Lock{SchemaVersion: 1, Packages: []lock.Package{{
			Name: name, Source: source, Version: version, Commit: commit, Digest: digest,
			Definitions: []lock.Definition{{Name: version, Schema: digest}},
		}}}
		data, err := lock.Encode(l)
		if err != nil {
			t.Fatalf("Encode: %v", err)
		}
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, lock.File), data, 0o600); err != nil {
			t.Fatal(err)
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = root.Close() }()
		got, err := lock.Read(root)
		if err != nil {
			t.Fatalf("Read: %v\n%s", err, data)
		}
		if diff := cmp.Diff(l, got); diff != "" {
			t.Fatalf("read back (-written +read):\n%s\n%s", diff, data)
		}
	})
}
