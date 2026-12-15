package plugin

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestAnACLThatAllowsWhatTheModeRefusesIsRefused(t *testing.T) {
	dir := t.TempDir()
	for name, entry := range map[string]string{
		"plain": "", "denies": "everyone deny write", "allows": "everyone allow write", "folder": "staff allow add_file",
	} {
		p := filepath.Join(dir, name)
		var err error
		if name == "folder" {
			err = os.Mkdir(p, 0o755)
		} else {
			err = os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755)
		}
		if err != nil {
			t.Fatal(err)
		}
		if entry != "" {
			if out, err := exec.CommandContext(t.Context(), "/bin/chmod", "+a", entry, p).CombinedOutput(); err != nil {
				t.Fatalf("chmod +a %q: %v: %s", entry, err, out)
			}
		}
		err = aclGrants(p, "file")
		if want := name == "allows" || name == "folder"; (err != nil) != want {
			t.Errorf("%s: aclGrants = %v, want an error %t", name, err, want)
		}
	}
}
