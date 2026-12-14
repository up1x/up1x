package sudoers

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// plainName matches the names of users that sudoers reads as they are, and
// never as ALL, an alias, a group or an id.
var plainName = regexp.MustCompile(`^[a-z_][a-z0-9._-]*$`)

// Rule returns the rule of sudoers that lets the user, named name with the id
// uid, run argv as root without a password, or an error that says why no rule
// names argv exactly.
//
// Sudo compares the arguments of a command as one text, joined by spaces, so
// an argument that is empty or holds a space cannot be told from others. In
// that text it reads patterns.
func Rule(name string, uid int, argv []string) (string, error) {
	if len(argv) == 0 {
		return "", errors.New("it names no program")
	}
	path, args := argv[0], argv[1:]
	if err := checkPath(path); err != nil {
		return "", err
	}
	user := name
	if !plainName.MatchString(name) {
		user = "#" + strconv.Itoa(uid)
	}
	var b strings.Builder
	b.WriteString(user + " ALL=(root) NOPASSWD: " + escape(path))
	if len(args) == 0 {
		// Without it the rule holds for any arguments.
		b.WriteString(` ""`)
	}
	for i, a := range args {
		if err := checkArg(a); err != nil {
			return "", err
		}
		if i == 0 && (a[0] == '^' || a == `""`) {
			return "", fmt.Errorf("sudoers gives a first argument such as %q another meaning", a)
		}
		b.WriteString(" " + escape(a))
	}
	return b.String(), nil
}

func checkPath(path string) error {
	switch {
	case !printable(path):
		return fmt.Errorf("the path of its program, %q, holds a character that cannot be printed", path)
	case !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/":
		return fmt.Errorf("%q is not the plain absolute path of a program", path)
	case strings.ContainsAny(path, `*?[]\`):
		return fmt.Errorf("sudoers reads a pattern in the path of its program, %q", path)
	case filepath.Base(path) == "sudoedit":
		return errors.New("sudoers gives sudoedit another meaning")
	}
	return nil
}

func checkArg(a string) error {
	switch {
	case a == "":
		return errors.New("it has an empty argument, which sudo cannot tell from none")
	case strings.Contains(a, " "):
		return fmt.Errorf("sudo cannot tell the argument %q, which holds a space, from several", a)
	case !printable(a):
		return fmt.Errorf("the argument %q holds a character that cannot be printed", a)
	}
	return nil
}

// printable reports whether a line of text can show s as it is: without line
// ends, control characters, and characters that reorder or hide others.
func printable(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) })
}

// Printable returns s with each character that a line of text cannot show
// replaced: a line end by a space, any other by U+FFFD.
func Printable(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			return ' '
		case !unicode.IsPrint(r):
			return utf8.RuneError
		}
		return r
	}, s)
}

// escape writes s, the path of a program or an argument, as sudoers reads it.
// Reading a rule takes one backslash away; a backslash that is left quotes the
// next character from being a pattern, so a backslash itself is written four
// times.
func escape(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\\`)
		case ',', ':', '=', '#', ' ', '*', '?', '[', ']':
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}
