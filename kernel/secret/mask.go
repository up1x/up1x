package secret

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"unicode/utf16"
	"unicode/utf8"
)

// Marker is what a masked secret is replaced with.
const Marker = "***"

// MinMaskLength is the length, in characters, below which a secret is
// masked only where a whole string is that secret, so that a short secret
// does not mask pieces of words.
const MinMaskLength = 6

// Masker masks the secrets of one Run in what the Run writes: the values
// it resolved and the values derived from them that its plugin registered.
// It masks each secret as it is, in standard and URL base64 with and
// without padding, percent-encoded with upper or lower case hex digits,
// and escaped as in a JSON string, also with every character beyond ASCII
// escaped as \uXXXX in upper or lower case hex digits, and escaped as a
// token of a JSON Pointer.
//
// A nil *Masker masks nothing. A Masker is safe for concurrent use.
type Masker struct {
	mu sync.RWMutex
	// forms holds every form of every secret that is masked wherever it
	// occurs.
	forms map[string]struct{}
	// whole holds every form of every short secret: masked only where it
	// is a whole string.
	whole    map[string]struct{}
	replacer *strings.Replacer
	// longest is the length in bytes of the longest form.
	longest int
}

// NewMasker returns a Masker that masks nothing yet.
func NewMasker() *Masker {
	return &Masker{forms: map[string]struct{}{}, whole: map[string]struct{}{}}
}

// Add masks secret from now on. An empty secret is ignored.
func (m *Masker) Add(secret string) {
	if m == nil || secret == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	into := m.forms
	if utf8.RuneCountInString(secret) < MinMaskLength {
		into = m.whole
	}
	added := false
	for _, f := range forms(secret) {
		if _, ok := into[f]; !ok {
			into[f] = struct{}{}
			added = true
			m.longest = max(m.longest, len(f))
		}
	}
	if added && len(m.forms) > 0 {
		m.replacer = newReplacer(m.forms)
	}
}

// forms returns secret and the forms in which it is usually written.
func forms(secret string) []string {
	b := []byte(secret)
	out := []string{
		secret,
		base64.StdEncoding.EncodeToString(b),
		base64.RawStdEncoding.EncodeToString(b),
		base64.URLEncoding.EncodeToString(b),
		base64.RawURLEncoding.EncodeToString(b),
	}
	// Errors and logs name the place of a value with a JSON Pointer.
	out = append(out, strings.NewReplacer("~", "~0", "/", "~1").Replace(secret))
	for _, p := range []string{url.QueryEscape(secret), url.PathEscape(secret)} {
		out = append(out, p, lowerPercent(p))
	}
	// Escaped as in a JSON string, without the quotes: as encoding/json/v2
	// writes it, and with <, > and & escaped as encoding/json writes it.
	for _, marshal := range []func(any) ([]byte, error){
		func(v any) ([]byte, error) { return jsonv2.Marshal(v) },
		json.Marshal,
	} {
		if q, err := marshal(secret); err == nil && len(q) >= 2 {
			esc := string(q[1 : len(q)-1])
			out = append(out, esc, asciiEscape(esc, "\\u%04X"), asciiEscape(esc, "\\u%04x"))
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// lowerPercent returns the percent-encoded s with its hex digits in lower
// case.
func lowerPercent(s string) string {
	b := []byte(s)
	for i := 0; i+2 < len(b); i++ {
		if b[i] == '%' {
			b[i+1], b[i+2] = lowerHex(b[i+1]), lowerHex(b[i+2])
			i += 2
		}
	}
	return string(b)
}

func lowerHex(c byte) byte {
	if c >= 'A' && c <= 'F' {
		return c + 'a' - 'A'
	}
	return c
}

// asciiEscape returns s, the inside of a JSON string, with each character
// beyond ASCII escaped with format: a character beyond the Basic
// Multilingual Plane as its UTF-16 surrogate pair.
func asciiEscape(s, format string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r < utf8.RuneSelf:
			b.WriteRune(r)
		case r > 0xFFFF:
			hi, lo := utf16.EncodeRune(r)
			fmt.Fprintf(&b, format+format, hi, lo)
		default:
			fmt.Fprintf(&b, format, r)
		}
	}
	return b.String()
}

// newReplacer returns a Replacer of forms with Marker that prefers the
// longest form where several start at the same place.
func newReplacer(forms map[string]struct{}) *strings.Replacer {
	list := make([]string, 0, len(forms))
	for f := range forms {
		list = append(list, f)
	}
	slices.SortFunc(list, func(a, b string) int {
		return cmp.Or(cmp.Compare(len(b), len(a)), strings.Compare(a, b))
	})
	pairs := make([]string, 0, 2*len(list))
	for _, f := range list {
		pairs = append(pairs, f, Marker)
	}
	return strings.NewReplacer(pairs...)
}

// String returns s, a whole string value, with the secrets masked: s is
// Marker when it is a short secret, and each secret inside s is replaced
// with Marker.
func (m *Masker) String(s string) string {
	if m == nil {
		return s
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.mask(s)
}

func (m *Masker) mask(s string) string {
	if _, ok := m.whole[s]; ok {
		return Marker
	}
	if m.replacer == nil {
		return s
	}
	return m.replacer.Replace(s)
}

// Text returns text, such as a piece of a log, with the secrets masked:
// each line is masked as String masks a whole string, so a short secret
// is masked only where it is a whole line.
func (m *Masker) Text(text string) string {
	if m == nil {
		return text
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.replacer == nil && len(m.whole) == 0 {
		return text
	}
	if m.replacer != nil {
		text = m.replacer.Replace(text)
	}
	if len(m.whole) == 0 {
		return text
	}
	var b strings.Builder
	for line := range strings.SplitAfterSeq(text, "\n") {
		body := strings.TrimSuffix(line, "\n")
		end := line[len(body):]
		trimmed := strings.TrimSuffix(body, "\r")
		if _, ok := m.whole[trimmed]; ok {
			body = Marker + body[len(trimmed):]
		}
		b.WriteString(body)
		b.WriteString(end)
	}
	return b.String()
}

// Value returns a copy of v, a value decoded from JSON, with the secrets
// masked in each of its strings as String masks them, and each number whose
// text is a secret that is not short replaced with the string Marker. The
// names of the members of objects are never changed.
func (m *Masker) Value(v any) any {
	if m == nil {
		return v
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.value(v)
}

// Map returns a copy of v with the secrets masked, as Value does.
func (m *Masker) Map(v map[string]any) map[string]any {
	if v == nil {
		return nil
	}
	out, _ := m.Value(v).(map[string]any)
	return out
}

func (m *Masker) value(v any) any {
	switch x := v.(type) {
	case string:
		return m.mask(x)
	case json.Number:
		if _, ok := m.forms[string(x)]; ok {
			return Marker
		}
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = m.value(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = m.value(e)
		}
		return out
	}
	return v
}

// Hold returns how many bytes at the end of a stream must wait for more
// text before they are masked and written: one less than the longest form
// of a secret, so that no secret is cut in two.
func (m *Masker) Hold() int {
	if m == nil {
		return 0
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return max(m.longest-1, 0)
}

// Cut returns where text may be cut so that the part before is masked and
// written apart from the rest: at or before limit, and never inside a
// secret, in any of its forms, that begins before it.
func (m *Masker) Cut(text string, limit int) int {
	limit = min(max(limit, 0), len(text))
	if m == nil {
		return limit
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for moved := true; moved; {
		moved = false
		for _, set := range []map[string]struct{}{m.forms, m.whole} {
			for f := range set {
				if c := cutBefore(text, f, limit); c < limit {
					limit, moved = c, true
				}
			}
		}
	}
	return limit
}

// cutBefore returns the start of the first occurrence of f in text that
// begins before limit and ends after it, or limit when there is none.
func cutBefore(text, f string, limit int) int {
	from := max(limit-len(f)+1, 0)
	for {
		i := strings.Index(text[from:], f)
		if i < 0 || from+i >= limit {
			return limit
		}
		if from+i+len(f) > limit {
			return from + i
		}
		from += i + 1
	}
}
