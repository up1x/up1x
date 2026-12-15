package sdk

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSudoIsNeverTakenFromThePATHOfTheUser(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"sudo", "ssh", "sh"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	for _, name := range []string{"sudo", "ssh", "sh"} {
		got, err := SystemProgram(name)
		if strings.HasPrefix(got, dir) {
			t.Errorf("SystemProgram(%s) = %s, the one in the PATH of the user", name, got)
		}
		if err != nil && name == "sh" {
			t.Errorf("SystemProgram(sh) = %v, want the sh of the system", err)
		}
	}
	if got, _ := realSystem().sudo(); strings.HasPrefix(got, dir) {
		t.Errorf("Sudo runs %s, the sudo in the PATH of the user", got)
	}
}

func TestSystemProgramsAreOnlyThoseRootAloneCanChange(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root owns the files it makes")
	}
	dir := t.TempDir()
	mine := filepath.Join(dir, "tool")
	if err := os.WriteFile(mine, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	sh, err := SystemProgram("sh")
	if err != nil {
		t.Fatal(err)
	}
	// A link that the user may replace leads to a file of root.
	link := filepath.Join(dir, "link")
	if err := os.Symlink(sh, link); err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]string{"a file of the user": mine, "a link in a folder of the user": link} {
		if got, err := rootOnly(p); err == nil {
			t.Errorf("%s: rootOnly = %s, want an error", name, got)
		}
	}
	if got, err := rootOnly(sh); err != nil || got != sh {
		t.Errorf("rootOnly(%s) = %s, %v", sh, got, err)
	}
	if _, err := SystemProgram("up1x-no-such-program"); err == nil || !strings.Contains(err.Error(), SystemDirs) {
		t.Errorf("a missing program = %v, want an error naming the folders", err)
	}
}

func TestRootProgramsGetTheEnvironmentOfRoot(t *testing.T) {
	env := map[string]string{}
	for _, kv := range rootEnv() {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}
	if env["USER"] != "root" || env["PATH"] != "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin" || env["HOME"] == "" || env["HOME"] == os.Getenv("HOME") && os.Geteuid() != 0 {
		t.Errorf("rootEnv = %v, want USER root, the fixed PATH and the home of root", env)
	}
	t.Setenv("PATH", t.TempDir())
	if p, err := lookSystem("sh"); err != nil || !strings.HasSuffix(p, "/sh") || !strings.HasPrefix(p, "/") {
		t.Errorf("lookSystem(sh) = %s, %v", p, err)
	}
	if p, err := lookSystem("./x"); err != nil || p != "./x" {
		t.Errorf("lookSystem(./x) = %s, %v", p, err)
	}
}
