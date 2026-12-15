package sudoers

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/internal/shebang"
)

func TestTheUserCannotChangeAProgramOfTheSystem(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root can change any file")
	}
	if err := CheckProgram("/bin/sh"); err != nil {
		t.Errorf("CheckProgram(/bin/sh) = %v", err)
	}
}

func TestAProgramTheUserOwnsIsRefused(t *testing.T) {
	t.Parallel()
	// Without any right to write: its owner can take that right.
	p := filepath.Join(t.TempDir(), "tool")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o500); err != nil {
		t.Fatal(err)
	}
	if err := CheckProgram(p); err == nil || !strings.Contains(err.Error(), "the user can change") {
		t.Errorf("CheckProgram = %v, want it refused", err)
	}
}

// TestEveryFolderOnTheWayIsChecked walks a tree in which only the paths named
// in change can be changed.
func TestEveryFolderOnTheWayIsChecked(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"usr/bin", "opt/tool/bin", "links"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"usr/bin/plain", "opt/tool/bin/real"} {
		if err := os.WriteFile(filepath.Join(root, f), nil, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "usr/bin/data"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for link, to := range map[string]string{
		"usr/bin/direct":   filepath.Join(root, "opt/tool/bin/real"),
		"usr/bin/relative": "../../links/hop",
		"links/hop":        "../opt/tool/bin/real",
		"usr/sbin":         "bin",
		"usr/bin/loop":     "loop",
		"usr/bin/gone":     "nothing",
	} {
		if err := os.Symlink(to, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, path, change, want string
	}{
		{"nothing can be changed", "usr/bin/plain", "", ""},
		{"nor behind links", "usr/bin/relative", "", ""},
		{"the file", "usr/bin/plain", "usr/bin/plain", "usr/bin/plain"},
		{"its folder", "usr/bin/plain", "usr/bin", "usr/bin"},
		{"a folder above", "usr/bin/plain", "usr", "usr"},
		{"another folder", "usr/bin/plain", "opt", ""},
		{"the folder of a link", "usr/bin/direct", "usr/bin", "usr/bin"},
		{"what a link leads to", "usr/bin/direct", "opt/tool/bin/real", "opt/tool/bin/real"},
		{"a folder of what it leads to", "usr/bin/direct", "opt/tool", "opt/tool"},
		{"the folder of a link on the way", "usr/bin/relative", "links", "links"},
		{"behind a link to a folder", "usr/sbin/plain", "usr/bin", "usr/bin"},
		{"a link to itself", "usr/bin/loop", "", "too many symbolic links"},
		{"a link to nothing", "usr/bin/gone", "", "no such file"},
		{"a missing program", "usr/bin/missing", "", "no such file"},
		{"a file that is no program", "usr/bin/data", "", "is not a program"},
		{"a folder as program", "usr/bin", "", "is not a program"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := checkProgram(filepath.Join(root, tc.path), func(p string, _ fs.FileInfo) (bool, error) {
				return tc.change != "" && p == filepath.Join(root, tc.change), nil
			}, 0)
			if tc.want == "" {
				if err != nil {
					t.Errorf("checkProgram = %v, want none", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("checkProgram = %v, want it to name %s", err, tc.want)
			}
		})
	}
	err = checkProgram(filepath.Join(root, "usr/bin/plain"), func(string, fs.FileInfo) (bool, error) { return false, errors.New("no answer") }, 0)
	if err == nil || !strings.Contains(err.Error(), "cannot tell who may change /") {
		t.Errorf("checkProgram = %v, want a program that cannot be checked refused", err)
	}
}

// TestTheInterpreterOfAScriptIsChecked walks a tree of scripts in which only
// the paths named in change can be changed: the interpreter of a script runs
// as root as much as the script does.
func TestTheInterpreterOfAScriptIsChecked(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	at := func(name string) string { return filepath.Join(root, "bin", name) }
	files := map[string]string{
		"interp":   "\x7fELF",
		"script":   "#!" + at("interp") + " -e\necho\n",
		"spaced":   "#! \t" + at("interp") + "\n",
		"unended":  "#!" + at("interp"),
		"nested":   "#!" + at("script") + "\n",
		"env":      "#!/usr/bin/env python3\n",
		"relative": "#!interp\n",
		"empty":    "#!\n",
		"long":     "#!" + at("interp") + " " + strings.Repeat("x", shebang.LineSize) + "\n",
		"folder":   "#!" + filepath.Join(root, "bin") + "\n",
		"missing":  "#!" + at("nothing") + "\n",
		"linked":   "#!" + at("link") + "\n",
	}
	// Each script names the one before it, so the last leads through one
	// script too many.
	for i := range shebang.MaxScripts + 1 {
		to := at("interp")
		if i > 0 {
			to = at(fmt.Sprint("chain", i-1))
		}
		files[fmt.Sprint("chain", i)] = "#!" + to + "\n"
	}
	for name, content := range files {
		if err := os.WriteFile(at(name), []byte(content), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("interp", at("link")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, program, change, want string
	}{
		{"no script", "interp", "", ""},
		{"nothing can be changed", "script", "", ""},
		{"blanks before the interpreter", "spaced", "", ""},
		{"a first line without its end", "unended", "", ""},
		{"a script as interpreter", "nested", "", ""},
		{"the interpreter behind a link", "linked", "", ""},
		{"as many scripts as Linux allows", fmt.Sprint("chain", shebang.MaxScripts-1), "", ""},
		{"the interpreter", "script", "bin/interp", "the interpreter of the script " + at("script") + ": the user can change " + at("interp")},
		{"the interpreter of the interpreter", "nested", "bin/interp", "the user can change " + at("interp")},
		{"what the link to the interpreter leads to", "linked", "bin/interp", "the user can change " + at("interp")},
		{"the script still", "script", "bin/script", "the user can change " + at("script")},
		{"an interpreter found through PATH", "env", "", "finds the interpreter in the PATH that sudo sets"},
		{"a relative interpreter", "relative", "", `names its interpreter "interp" without an absolute path`},
		{"no interpreter", "empty", "", "its first line names no interpreter"},
		{"a first line too long", "long", "", "its first line is longer than"},
		{"a folder as interpreter", "folder", "", "is not a program"},
		{"a missing interpreter", "missing", "", "no such file"},
		{"too many scripts", fmt.Sprint("chain", shebang.MaxScripts), "", "leads through more than"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := checkProgram(at(tc.program), func(p string, _ fs.FileInfo) (bool, error) {
				return tc.change != "" && p == filepath.Join(root, tc.change), nil
			}, 0)
			if tc.want == "" {
				if err != nil {
					t.Errorf("checkProgram = %v, want none", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("checkProgram = %v, want it to say %s", err, tc.want)
			}
		})
	}
}

func TestAProgramThatCannotBeReadIsRefused(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root can read any file")
	}
	p := filepath.Join(t.TempDir(), "tool")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o100); err != nil {
		t.Fatal(err)
	}
	err := checkProgram(p, func(string, fs.FileInfo) (bool, error) { return false, nil }, 0)
	if err == nil || !strings.Contains(err.Error(), "cannot tell whether "+p+" is a script") {
		t.Errorf("checkProgram = %v, want a program that cannot be read refused", err)
	}
}
