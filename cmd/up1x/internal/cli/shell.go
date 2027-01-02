package cli

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/up1x/up1x/kernel/expr"
)

var plainWord = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// shellWord returns text as one word of a shell.
func shellWord(text string) string {
	if plainWord.MatchString(text) {
		return text
	}
	return quotedWord(text)
}

func quotedWord(text string) string {
	return "'" + strings.ReplaceAll(text, "'", `'\''`) + "'"
}

// shellKeywords are the words that a shell does not take for a program where one stands.
var shellKeywords = []string{"case", "coproc", "do", "done", "elif", "else", "esac", "fi", "for", "foreach", "function", "if", "in", "nocorrect", "noglob", "repeat", "select", "then", "time", "until", "while", "end"}

// commandLines returns args, a program and its arguments, as a command that a POSIX shell reads
// back as exactly these, also when it is copied with its indent. Nothing in it controls the
// terminal, and an argument adds no line of its own but in quotes. What is known only once the
// Run is under way stands between < and >, which are quoted in an argument. It returns nil when args
// is no such list.
func commandLines(v any) []textLine {
	args, _ := v.([]any)
	if len(args) == 0 {
		return nil
	}
	out := []textLine{{}}
	for i, a := range args {
		if i > 0 && out[len(out)-1].atMargin {
			out[len(out)-1].text += ` \`
			out = append(out, textLine{text: " "})
		}
		text, ok := a.(string)
		attrs, unknown := expr.Unknown(a)
		word := []textLine{{text: shellWord(text)}}
		switch {
		case unknown:
			word[0].text = "<" + unknownText(attrs) + ">"
		case !ok:
			return nil
		case !showsAsItIs(text):
			word = printedWord(text)
		case i == 0 && (strings.Contains(text, "=") || slices.Contains(shellKeywords, text)):
			word[0].text = quotedWord(text)
		}
		if i > 0 {
			out[len(out)-1].text += " "
		}
		out[len(out)-1].text += word[0].text
		out = append(out, word[1:]...)
	}
	return out
}

// printedWord returns the lines of text as a word of a shell that printf makes, one for each
// line of text.
func printedWord(text string) []textLine {
	// A command substitution loses the line breaks at its end, so these come after it.
	body := strings.TrimRight(text, "\n")
	out := []textLine{{text: `"`}}
	if body != "" {
		format, word, lines := `'%s\n'`, quotedWord, strings.Split(body, "\n")
		if slices.ContainsFunc(lines, func(l string) bool { return !showsAsItIs(l) }) {
			format, word = `'%b\n'`, escapedWord
		}
		out[0].text = `"$(printf ` + format
		for _, l := range lines {
			if len(lines) == 1 {
				out[0].text += " " + word(l)
				continue
			}
			out[len(out)-1].text += ` \`
			out = append(out, textLine{text: "  " + word(l)})
		}
		out[len(out)-1].text += ")"
	}
	for range len(text) - len(body) {
		out = append(out, textLine{atMargin: true})
	}
	out[len(out)-1].text += `"`
	return out
}

// showsAsItIs reports whether a line can show text without a change.
func showsAsItIs(text string) bool {
	return utf8.ValidString(text) && !strings.ContainsFunc(text, needsEscape)
}

// needsEscape reports whether a line cannot show r, or uses it in place of what it cannot show.
func needsEscape(r rune) bool { return r == utf8.RuneError || !unicode.IsPrint(r) }

// escapedWord returns text as a word that the %b of printf reads back as text.
func escapedWord(text string) string {
	var b strings.Builder
	for len(text) > 0 {
		r, n := utf8.DecodeRuneInString(text)
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case needsEscape(r):
			for _, c := range []byte(text[:n]) {
				fmt.Fprintf(&b, `\0%03o`, c)
			}
		default:
			b.WriteString(text[:n])
		}
		text = text[n:]
	}
	return quotedWord(b.String())
}
