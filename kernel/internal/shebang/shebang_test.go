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
