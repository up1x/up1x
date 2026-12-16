// Package template splits the string values of a spec that hold ${...}
// expressions, for a plugin that evaluates them itself, such as the fields
// that the kernel leaves as text.
//
// A ${ starts an expression, and the } that closes it is found as the CEL
// lexer finds it: brackets nest, and a } inside a string literal or a
// comment closes nothing, so ${"}"} is the string }. $${ is the literal
// text ${.
package template

import (
	"fmt"
	"strings"
)

// Part is literal text, or the source of an expression when Expr is set.
type Part struct {
	Text string
	Expr bool
}

// Is reports whether s has to be read as a template: it has a ${...}
// expression or a $${ that stands for ${.
func Is(s string) bool { return strings.Contains(s, "${") }

// Split splits s into literal text and expressions, in order. A string
// without expressions is one Part of text.
func Split(s string) ([]Part, error) {
	var parts []Part
	var lit strings.Builder
	for i := 0; i < len(s); {
		switch {
		case strings.HasPrefix(s[i:], "$${"):
			lit.WriteString("${")
			i += 3
		case strings.HasPrefix(s[i:], "${"):
			end, ok := exprEnd(s, i+2)
			if !ok {
				return nil, fmt.Errorf("the ${ at offset %d is never closed with }", i)
			}
			src := s[i+2 : end]
			if strings.TrimSpace(src) == "" {
				return nil, fmt.Errorf("the ${} at offset %d is empty", i)
			}
			if lit.Len() > 0 {
				parts = append(parts, Part{Text: lit.String()})
				lit.Reset()
			}
			parts = append(parts, Part{Text: src, Expr: true})
			i = end + 1
		default:
			lit.WriteByte(s[i])
			i++
		}
	}
	if lit.Len() > 0 || len(parts) == 0 {
		parts = append(parts, Part{Text: lit.String()})
	}
	return parts, nil
}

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
// starts at s[i], just after its ${, and false when nothing closes it.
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
