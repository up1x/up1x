package expr

import "strings"

// skip returns the index just past the string literal or comment that
// starts at s[i], or i when none starts there. ok is false for a string
// literal that is never closed.
func skip(s string, i int) (end int, ok bool) {
	switch {
	case s[i] == '"' || s[i] == '\'':
		return skipString(s, i, rawAt(s, i))
	case s[i] == '/' && i+1 < len(s) && s[i+1] == '/':
		if nl := strings.IndexByte(s[i:], '\n'); nl >= 0 {
			return i + nl + 1, true
		}
		return len(s), true
	}
	return i, true
}

// rawAt reports whether the quote at s[i] starts a raw string: an r or R,
// maybe with a b or B, written right before it.
func rawAt(s string, i int) bool {
	j := i
	for j > 0 && j > i-2 && strings.IndexByte("rRbB", s[j-1]) >= 0 {
		j--
	}
	if j > 0 && isIdentChar(s[j-1]) {
		return false
	}
	return strings.ContainsAny(s[j:i], "rR")
}

// skipString returns the index just past the string literal whose opening
// quote is at s[i]. A string in raw form takes no escapes.
func skipString(s string, i int, raw bool) (int, bool) {
	q := s[i : i+1]
	if strings.HasPrefix(s[i:], q+q+q) {
		q = q + q + q
	}
	j := i + len(q)
	for j < len(s) {
		switch {
		case s[j] == '\\' && !raw:
			j += 2
		case strings.HasPrefix(s[j:], q):
			return j + len(q), true
		case len(q) == 1 && (s[j] == '\n' || s[j] == '\r'):
			return 0, false
		default:
			j++
		}
	}
	return 0, false
}

func isIdentChar(c byte) bool {
	return c == '_' || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') || ('0' <= c && c <= '9')
}

// exprEnd returns the index of the } that closes the expression that
// starts at s[i], just after its ${, and false when nothing closes it. It
// reads the expression as the CEL lexer does: brackets nest, and a }
// inside a string literal or a comment closes nothing.
func exprEnd(s string, i int) (int, bool) {
	depth := 0
	for i < len(s) {
		if end, ok := skip(s, i); !ok {
			return 0, false
		} else if end > i {
			i = end
			continue
		}
		switch s[i] {
		case '(', '[', '{':
			depth++
		case ')', ']':
			if depth == 0 {
				return 0, false
			}
			depth--
		case '}':
			if depth == 0 {
				return i, true
			}
			depth--
		}
		i++
	}
	return 0, false
}

// rewriteKeys writes each <variable>.<name> whose name has a dash as
// <variable>["<name>"], outside string literals and comments, so that CEL does not
// read the dashes of the name of an object or a step as minus signs.
func rewriteKeys(src, variable string) string {
	var b strings.Builder
	last := 0
	for i := 0; i < len(src); {
		if end, ok := skip(src, i); !ok {
			break
		} else if end > i {
			i = end
			continue
		}
		name, n := dashedKey(src, i, variable+".")
		if n == 0 {
			i++
			continue
		}
		b.WriteString(src[last:i])
		b.WriteString(variable + `["` + name + `"]`)
		i += n
		last = i
	}
	if last == 0 {
		return src
	}
	b.WriteString(src[last:])
	return b.String()
}

// dashedKey returns the name of the <prefix><name> at src[i] and its length,
// when the name is that of an object with a dash in it, or a length of zero.
func dashedKey(src string, i int, prefix string) (name string, n int) {
	if !strings.HasPrefix(src[i:], prefix) || (i > 0 && (isIdentChar(src[i-1]) || src[i-1] == '.')) {
		return "", 0
	}
	j := i + len(prefix)
	k := j
	for k < len(src) && (('a' <= src[k] && src[k] <= 'z') || ('0' <= src[k] && src[k] <= '9') || src[k] == '-') {
		k++
	}
	for k > j && src[k-1] == '-' {
		k--
	}
	name = src[j:k]
	if name == "" || name[0] == '-' || !strings.Contains(name, "-") || (k < len(src) && isIdentChar(src[k])) {
		return "", 0
	}
	return name, k - i
}
