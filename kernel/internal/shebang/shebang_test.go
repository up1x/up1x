package shebang_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/internal/shebang"
)

func TestReadTakesTheFirstLineAsLinuxDoes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for name, tc := range map[string]struct{ content, interp, arg, err string }{
		"no script":             {"\x7fELF", "", "", ""},
		"empty file":            {"", "", "", ""},
		"interpreter alone":     {"#!/bin/sh\necho\n", "/bin/sh", "", ""},
		"one argument":          {"#!/bin/sh -e\n", "/bin/sh", "-e", ""},
		"blanks all around":     {"#! \t/usr/bin/env \t python3 -u \t\n", "/usr/bin/env", "python3 -u", ""},
		"no end of line":        {"#!/bin/sh", "/bin/sh", "", ""},
		"no interpreter":        {"#! \t\n", "", "", "names no interpreter"},
		"a first line too long": {"#!/bin/sh " + strings.Repeat("x", shebang.LineSize) + "\n", "", "", "longer than"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := filepath.Join(dir, strings.ReplaceAll(name, " ", "-"))
			if err := os.WriteFile(p, []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			interp, arg, err := shebang.Read(p)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Errorf("Read = %q, %q, %v; want an error saying %s", interp, arg, err, tc.err)
				}
				return
			}
			if err != nil || interp != tc.interp || arg != tc.arg {
				t.Errorf("Read = %q, %q, %v; want %q, %q", interp, arg, err, tc.interp, tc.arg)
			}
		})
	}
}

func TestEnvProgramIsWhatEnvRuns(t *testing.T) {
	t.Parallel()
	first, second := t.TempDir(), t.TempDir()
	for p, target := range map[string]string{
		filepath.Join(second, "tool"): "",
		filepath.Join(second, "both"): "",
		filepath.Join(first, "both"):  "",
		filepath.Join(first, "gone"):  filepath.Join(first, "nothing"),
		filepath.Join(second, "gone"): "",
	} {
		var err error
		if target == "" {
			err = os.WriteFile(p, nil, 0o700)
		} else {
			err = os.Symlink(target, p)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	path := first + string(filepath.ListSeparator) + second
	for arg, want := range map[string]string{
		"tool": filepath.Join(second, "tool"),
		"both": filepath.Join(first, "both"),
		// env passes over a link that leads nowhere, as execvp does.
		"gone":    filepath.Join(second, "gone"),
		"/bin/sh": "/bin/sh",
		"":        "error: given no program",
		"-S tool": filepath.Join(second, "tool"),
		// env splits what -S gives it, and sets the variables before the
		// program.
		"-S \tA=b B=c tool -u x": filepath.Join(second, "tool"),
		"-Stool -u":              filepath.Join(second, "tool"),
		"--split-string=both":    filepath.Join(first, "both"),
		"-S /bin/sh -e":          "/bin/sh",
		"-S A=b":                 "error: given no program",
		"-S":                     "error: given no program",
		"-S -i tool":             `error: the option "-i", which is not read here: only -S is`,
		"-i tool":                `error: the option "-i tool", which is not read here`,
		"-u NAME tool":           "error: which is not read here",
		"-S 'tool'":              "error: with quotes, escapes or variables",
		"-S A=b\\ c tool":        "error: with quotes, escapes or variables",
		"-S ${TOOL}":             "error: with quotes, escapes or variables",
		"-S bin/tool":            "error: a path that is not absolute",
		"A=b":                    "error: not the name of a program alone",
		// The program would be looked for in that PATH, not in path.
		"-S PATH=/x tool": `error: "PATH=/x", which sets the PATH that env looks for the program in`,
		"PATH=/x tool":    `error: "PATH=/x tool", which sets the PATH that env looks for the program in`,
		// env splits at these too, so PATH= would be a word of its own.
		"-S X=1\rPATH=/x tool": "error: with the byte 0x0d, which env may split at",
		"-S X=1\vPATH=/x tool": "error: with the byte 0x0b, which env may split at",
		"-S X=1\fPATH=/x tool": "error: with the byte 0x0c, which env may split at",
		"-S\rPATH=/x tool":     "error: with the byte 0x0d, which env may split at",
		"-S tool\x7f":          "error: with the byte 0x7f",
		"-S t\u00f6ol":         "error: with the byte 0xc3",
		"tool -u":              "error: not the name of a program alone",
		"bin/tool":             "error: a path that is not absolute",
		"up1x-none":            "error: finds no up1x-none in the PATH",
	} {
		got, _, err := shebang.EnvProgram(arg, path)
		if why, ok := strings.CutPrefix(want, "error: "); ok {
			if err == nil || !strings.Contains(err.Error(), why) {
				t.Errorf("EnvProgram(%q) = %s, %v; want an error saying %s", arg, got, err, why)
			}
			continue
		}
		if err != nil || got != want {
			t.Errorf("EnvProgram(%q) = %s, %v; want %s", arg, got, err, want)
		}
	}
}

func TestEnvProgramPassesOverWhatExecvpPassesOver(t *testing.T) {
	t.Parallel()
	first, second := t.TempDir(), t.TempDir()
	for p, mode := range map[string]os.FileMode{
		filepath.Join(first, "plain"):  0o644,
		filepath.Join(second, "plain"): 0o755,
		filepath.Join(second, "dir"):   0o755,
		filepath.Join(second, "gone"):  0o755,
	} {
		if err := os.WriteFile(p, nil, mode); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(first, "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(first, "nothing"), filepath.Join(first, "gone")); err != nil {
		t.Fatal(err)
	}
	// A file without an execute bit, a folder and a link that leads nowhere
	// come first: env runs the file after them, and they are returned, as
	// one of them may come to be what env runs.
	path := first + string(filepath.ListSeparator) + second
	for _, name := range []string{"plain", "dir", "gone"} {
		got, passed, err := shebang.EnvProgram(name, path)
		if want := filepath.Join(second, name); err != nil || got != want || len(passed) != 1 || passed[0] != filepath.Join(first, name) {
			t.Errorf("EnvProgram(%q) = %s, %v, %v; want %s after %s", name, got, passed, err, want, filepath.Join(first, name))
		}
	}
}
