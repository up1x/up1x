package plugin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestASystemProgramIsOneThatOnlyRootCanChange(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root owns the files it makes")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks("/bin/sh")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := programIn(dir+":/up1x-none:/bin", "sh"); err != nil || got != want {
		t.Errorf("sh = %q, %v, want %s", got, err, want)
	}
	if got, err := programIn(dir, "sh"); err == nil || !strings.Contains(err.Error(), "where only root can change it: the ") {
		t.Errorf("sh of the user = %q, %v, want it passed over, with why", got, err)
	}
	// Whoever can change a folder does not matter while it holds no such program.
	if got, err := programIn(dir+":/bin", "up1x-no-such-program"); err == nil || !strings.Contains(err.Error(), "is in none of") {
		t.Errorf("a program that is nowhere = %q, %v", got, err)
	}
}

func TestTheInterpreterOfAScriptThatRunsAsRootIsChecked(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root owns the files it makes")
	}
	// The script itself is checked by the one who starts it; what it starts
	// runs as root too, by the path it names.
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mine := filepath.Join(dir, "tool")
	if err := os.WriteFile(mine, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	system := "/usr/bin:/bin"
	// env passes over /usr, a folder, and runs the usr of the user after it.
	if err := os.WriteFile(filepath.Join(dir, "usr"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// It passes over a sh of the user without an execute bit, which the user
	// may give it.
	plain := filepath.Join(dir, "plain")
	if err := os.Mkdir(plain, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plain, "sh"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ first, path, want string }{
		"no script":                                       {"\x7fELF", system, ""},
		"an interpreter of root":                          {"#!/bin/sh -e", system, ""},
		"env and a program of root":                       {"#!/usr/bin/env sh", system, ""},
		"an interpreter of the user":                      {"#!" + mine, system, "the interpreter of the script %s: the folder /"},
		"env and a program of the user":                   {"#!/usr/bin/env tool", dir + ":" + system, "the program that the script %s starts through /usr/bin/env: the folder /"},
		"env -S and a program of root":                    {"#!/usr/bin/env -S A=1 sh -e", system, ""},
		"env -S and a program of the user":                {"#!/usr/bin/env -S A=1 tool -u", dir + ":" + system, "the program that the script %s starts through /usr/bin/env: the folder /"},
		"env -S and a PATH":                               {"#!/usr/bin/env -S PATH=" + dir + " sh", system, "sets the PATH that env looks for the program in"},
		"env and a PATH":                                  {"#!/usr/bin/env PATH=" + dir + " sh", system, "sets the PATH that env looks for the program in"},
		"env -S, a carriage return and a PATH":            {"#!/usr/bin/env -S X=1\rPATH=" + dir + " sh", system, "with the byte 0x0d, which env may split at"},
		"env and a folder before a program of the user":   {"#!/usr/bin/env usr", "/:" + dir, "the program that the script %s starts through /usr/bin/env: the folder /"},
		"env and a file of the user that env passes over": {"#!/usr/bin/env sh", plain + ":" + system, plain + "/sh, which env passes over as no executable file"},
		"env and another option":                          {"#!/usr/bin/env -i sh", system, `the option "-i sh", which is not read here: only -S is`},
		"env and nothing found":                           {"#!/usr/bin/env up1x-no-such-program", system, "env finds no up1x-no-such-program"},
		"a relative interpreter":                          {"#!sh", system, `the program "sh" is not an absolute path`},
		"a folder as interpreter":                         {"#!/usr", system, "/usr is not an executable file"},
		"a missing interpreter":                           {"#!/up1x-none", system, "no such file"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			script := filepath.Join(dir, strings.ReplaceAll(name, " ", "-"))
			if err := os.WriteFile(script, []byte(tc.first+"\necho\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			err := checkInterpreter(script, tc.path, 0)
			if tc.want == "" {
				if err != nil {
					t.Errorf("checkInterpreter = %v, want none", err)
				}
				return
			}
			want := strings.ReplaceAll(tc.want, "%s", script)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("checkInterpreter = %v, want it to say %s", err, want)
			}
		})
	}
}
