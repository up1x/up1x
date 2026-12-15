package plugin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRootOnlyFolderFollowsLinksAsTheSystemDoes(t *testing.T) {
	if os.Getuid() != 0 || os.Getenv("UP1X_TEST_ROOT") == "" {
		t.Skip("needs root in the container of make test-root")
	}
	t.Parallel()
	// theirs belongs to another user and holds a link to /usr/bin and a
	// folder x; base holds a link into theirs and a folder x too.
	base := t.TempDir()
	theirs := filepath.Join(base, "theirs")
	for _, d := range []string{"theirs/inner", "theirs/x", "x"} {
		if err := os.MkdirAll(filepath.Join(base, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chown(theirs, 65534, 65534); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{"theirs/bin": "/usr/bin", "hop": "theirs/inner"} {
		if err := os.Symlink(target, filepath.Join(base, link)); err != nil {
			t.Fatal(err)
		}
	}
	for name, d := range map[string]string{
		// The other user may point the link elsewhere, though it leads
		// to a folder of root.
		"link in a folder of another user": filepath.Join(theirs, "bin"),
		// The .. follows hop into theirs; the text says base/x.
		"dot dot after a link": base + "/hop/../x",
	} {
		if err := rootOnlyFolder(d); err == nil || !strings.Contains(err.Error(), "belongs to user 65534") {
			t.Errorf("%s: rootOnlyFolder(%s) = %v, want it refused", name, d, err)
		}
	}
	if err := rootOnlyFolder(base + "/x/../x"); err != nil {
		t.Errorf("rootOnlyFolder of a folder of root = %v", err)
	}
}
