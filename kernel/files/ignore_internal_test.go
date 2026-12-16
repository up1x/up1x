package files

import "testing"

func TestIgnorePatternsMatchAsGitDoes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		pattern, path string
		dir, want     bool
	}{
		{"foo", "foo", false, true},
		{"foo", "a/b/foo", true, true},
		{"foo/", "a/foo", false, false},
		{"foo/", "a/foo", true, true},
		{"doc/frotz/", "doc/frotz", true, true},
		{"doc/frotz/", "a/doc/frotz", true, false},
		{"/foo", "a/foo", false, false},
		{"/foo", "foo", false, true},
		{"*.o", "x/y.o", false, true},
		{"a*b", "a/b", false, false},
		{"?.c", "x.c", false, true},
		{"[!a]x", "bx", false, true},
		{"[!a]x", "ax", false, false},
		{"**/foo", "a/b/foo", false, true},
		{"**/foo/bar", "x/foo/bar", false, true},
		{"abc/**", "abc/x/y", false, true},
		{"abc/**", "abc", true, false},
		{"a/**/b", "a/b", false, true},
		{"a/**/b", "a/x/y/b", false, true},
		{`\#x`, "#x", false, true},
		{`\!x`, "!x", false, true},
		{`\*`, "*", false, true},
		{`\*`, "a", false, false},
		{`trail\ `, "trail ", false, true},
		{"trail   ", "trail", false, true},
	} {
		pats := parseIgnore(".", []byte(tc.pattern+"\n"))
		if got := ignored(pats, tc.path, tc.dir); got != tc.want {
			t.Errorf("%q on %q (dir %v) = %v, want %v", tc.pattern, tc.path, tc.dir, got, tc.want)
		}
	}
}

func TestTheLastMatchingIgnorePatternDecides(t *testing.T) {
	t.Parallel()
	pats := append(parseIgnore(".", []byte("*.log\n# a comment\n\n")), parseIgnore("sub", []byte("!keep.log\n"))...)
	for path, want := range map[string]bool{"a.log": true, "sub/a.log": true, "sub/keep.log": false, "keep.log": true} {
		if got := ignored(pats, path, false); got != want {
			t.Errorf("%s = %v, want %v", path, got, want)
		}
	}
}
