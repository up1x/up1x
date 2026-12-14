package main

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// quote returns s as one word of a POSIX shell: in single quotes, where
// nothing is special. Each single quote in s ends the quotes, comes
// escaped with a backslash, and opens them again.
func quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// words returns args as words of a POSIX shell, each quoted on its own and
// separated by spaces, so that the shell reads back exactly args.
func words(args []string) string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = quote(a)
	}
	return strings.Join(out, " ")
}

// envBlock returns env as the block that the fixed reader of a remote
// command reads from its standard input: one line per variable, its name, a
// space and each byte of its value as an octal escape of printf, then an
// empty line. Values thus never hold a line break or anything a shell or
// printf reads as more than a byte.
func envBlock(env map[string]string) (string, error) {
	var b strings.Builder
	for _, name := range slices.Sorted(maps.Keys(env)) {
		if !validEnvName(name) {
			return "", invalid("InvalidEnvName", fmt.Sprintf("%q cannot name an environment variable on another machine", name))
		}
		v := env[name]
		if strings.ContainsRune(v, 0) {
			return "", invalid("InvalidInput", "the value of "+name+" holds a NUL byte, which no environment variable can")
		}
		b.WriteString(name)
		b.WriteByte(' ')
		for i := range len(v) {
			fmt.Fprintf(&b, `\%03o`, v[i])
		}
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
	return b.String(), nil
}

// validEnvName reports whether name is a name that a POSIX shell can
// export.
func validEnvName(name string) bool {
	if name == "" || name[0] >= '0' && name[0] <= '9' {
		return false
	}
	for _, c := range []byte(name) {
		if c != '_' && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}
