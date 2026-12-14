package sudoers_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/sudoers"
)

func TestRuleNamesTheExactCommand(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, user string
		argv       []string
		want       string
	}{
		{"arguments", "budi", []string{"/usr/bin/apt", "update"}, `budi ALL=(root) NOPASSWD: /usr/bin/apt update`},
		// Without "" the rule would hold for any arguments.
		{"no arguments", "budi", []string{"/usr/bin/id"}, `budi ALL=(root) NOPASSWD: /usr/bin/id ""`},
		{"what sudoers reads", "budi", []string{"/usr/bin/x", `a,b:c=d#e`}, `budi ALL=(root) NOPASSWD: /usr/bin/x a\,b\:c\=d\#e`},
		{"patterns", "budi", []string{"/usr/bin/x", `*?[a-z]!b`}, `budi ALL=(root) NOPASSWD: /usr/bin/x \*\?\[a-z\]!b`},
		// One backslash quotes the next character twice: for sudoers, and in
		// the pattern it makes of the arguments.
		{"a backslash", "budi", []string{"/usr/bin/x", `a\b`}, `budi ALL=(root) NOPASSWD: /usr/bin/x a\\\\b`},
		{"a tag", "budi", []string{"/usr/bin/x", `SETENV:`, `ALL`}, `budi ALL=(root) NOPASSWD: /usr/bin/x SETENV\: ALL`},
		{"a path", "budi", []string{"/opt/a b/x:y", "é"}, `budi ALL=(root) NOPASSWD: /opt/a\ b/x\:y é`},
		{"a user named like an alias", "ALL", []string{"/usr/bin/x", "y"}, `#501 ALL=(root) NOPASSWD: /usr/bin/x y`},
		{"a user named like a group", "%admin", []string{"/usr/bin/x", "y"}, `#501 ALL=(root) NOPASSWD: /usr/bin/x y`},
		{"a user with a line end", "a\nb ALL", []string{"/usr/bin/x", "y"}, `#501 ALL=(root) NOPASSWD: /usr/bin/x y`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := sudoers.Rule(tc.user, 501, tc.argv)
			if err != nil || got != tc.want {
				t.Errorf("Rule(%q) = %q, %v; want %q", tc.argv, got, err, tc.want)
			}
		})
	}
}

func TestRuleRefusesWhatSudoersCannotName(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		argv []string
		why  string
	}{
		"nothing":                  {nil, "no program"},
		"a name":                   {[]string{"apt", "update"}, "absolute path"},
		"a relative path":          {[]string{"./apt"}, "absolute path"},
		"a path not clean":         {[]string{"/usr/bin/../bin/apt"}, "absolute path"},
		"a folder":                 {[]string{"/usr/bin/"}, "absolute path"},
		"the root":                 {[]string{"/"}, "absolute path"},
		"a pattern as program":     {[]string{"/usr/bin/*"}, "pattern"},
		"sudoedit":                 {[]string{"/usr/bin/sudoedit", "/etc/hosts"}, "sudoedit"},
		"a line end in the path":   {[]string{"/usr/bin/x\nbudi ALL=(ALL) NOPASSWD: ALL"}, "printed"},
		"an empty argument":        {[]string{"/usr/bin/x", ""}, "empty argument"},
		"an argument with a space": {[]string{"/usr/bin/x", "a b"}, "holds a space"},
		"a line end":               {[]string{"/usr/bin/x", "y\nbudi"}, "printed"},
		"a tab":                    {[]string{"/usr/bin/x", "y\tz"}, "printed"},
		"an escape":                {[]string{"/usr/bin/x", "\x1b[2K"}, "printed"},
		"reordered text":           {[]string{"/usr/bin/x", "a\u202eb"}, "printed"},
		"a space of another kind":  {[]string{"/usr/bin/x", "a\u00a0b"}, "printed"},
		"text that is not UTF-8":   {[]string{"/usr/bin/x", "a\xff"}, "printed"},
		"a regular expression":     {[]string{"/usr/bin/x", "^a", "b$"}, "another meaning"},
		"two quotes":               {[]string{"/usr/bin/x", `""`}, "another meaning"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := sudoers.Rule("budi", 501, tc.argv)
			if err == nil || got != "" || !strings.Contains(err.Error(), tc.why) {
				t.Fatalf("Rule(%q) = %q, %v; want a refusal that says %q", tc.argv, got, err, tc.why)
			}
			if sudoers.Printable(err.Error()) != err.Error() {
				t.Errorf("the refusal holds control characters: %q", err)
			}
		})
	}
}

func TestPrintableKeepsTextOnOneLine(t *testing.T) {
	t.Parallel()
	if got, want := sudoers.Printable("a\r\nb\tc\x1b[31m\u202ed é"), "a  b c\ufffd[31m\ufffdd é"; got != want {
		t.Errorf("Printable = %q, want %q", got, want)
	}
}

// readCommand reads the command of a rule as sudo does: it returns the path,
// and the one text that the arguments must be, or ok false when sudo reads
// more than one text in it.
func readCommand(rule string) (path, args string, ok bool) {
	_, rest, ok := strings.Cut(rule, " NOPASSWD: ")
	if !ok {
		return "", "", false
	}
	// The lexer of sudoers takes a backslash away, except one that quotes a
	// character of a pattern.
	var lexed strings.Builder
	end := -1
	for i := 0; i < len(rest); i++ {
		switch c := rest[i]; {
		case c == '\\' && i+1 < len(rest) && strings.IndexByte(`:\,= #`, rest[i+1]) >= 0:
			i++
			lexed.WriteByte(rest[i])
		case c == '\\' && i+1 < len(rest) && strings.IndexByte(`*?[]!^`, rest[i+1]) >= 0:
			i++
			lexed.WriteString(rest[i-1 : i+1])
		case strings.IndexByte("\\#:,=\r\n", c) >= 0:
			return "", "", false
		case c == ' ' && end < 0:
			end = lexed.Len()
			lexed.WriteByte(c)
		default:
			lexed.WriteByte(c)
		}
	}
	if end < 0 {
		return "", "", false
	}
	path, pattern := lexed.String()[:end], lexed.String()[end+1:]
	if strings.ContainsAny(path, `*?[]\`) || pattern == "" || pattern[0] == '^' {
		return "", "", false
	}
	if pattern == `""` {
		return path, "", true
	}
	var text strings.Builder
	for i := 0; i < len(pattern); i++ {
		switch c := pattern[i]; c {
		case '*', '?', '[':
			return "", "", false
		case '\\':
			if i++; i == len(pattern) {
				return "", "", false
			}
			text.WriteByte(pattern[i])
		default:
			text.WriteByte(c)
		}
	}
	return path, text.String(), true
}

func FuzzRuleHoldsForItsCommandAlone(f *testing.F) {
	for _, s := range []string{"update", "a b", `a\b`, `\`, `\*`, "*", "[a]", "a,b:c=d#e", "^a$", `""`, "", "a\nb", "é", "!x", "\x1b"} {
		f.Add("/usr/bin/x", s, "last")
	}
	f.Add(`/opt/a b,c/x`, "y", `z\`)
	f.Fuzz(func(t *testing.T, path, a, b string) {
		argv := []string{path, a, b}
		rule, err := sudoers.Rule("budi", 501, argv)
		if err != nil {
			return
		}
		if sudoers.Printable(rule) != rule {
			t.Fatalf("rule %q holds control characters", rule)
		}
		gotPath, gotArgs, ok := readCommand(rule)
		if !ok || gotPath != path || !slices.Equal(strings.Split(gotArgs, " "), []string{a, b}) {
			t.Errorf("rule %q reads as %q %q, %t; want %q", rule, gotPath, gotArgs, ok, argv)
		}
	})
}
