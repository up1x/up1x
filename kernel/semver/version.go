package semver

import (
	"cmp"
	"fmt"
	"strconv"
	"strings"
)

// Version is a semantic version.
type Version struct {
	Major, Minor, Patch uint64

	// Pre is the dot-separated pre-release, such as "alpha.1". It is empty
	// for a release.
	Pre string

	// Build is the dot-separated build metadata, such as "20261212". It is
	// empty when the version has none.
	Build string
}

// Parse parses s as a Semantic Versioning 2.0.0 version. It rejects a
// leading "v", leading zeros in numbers, empty identifiers, numbers that do
// not fit in 64 bits, and spaces.
func Parse(s string) (Version, error) {
	v, rest, err := parseVersion(s)
	if err == nil && rest != "" {
		err = fmt.Errorf("unexpected %q", rest)
	}
	if err != nil {
		return Version{}, fmt.Errorf("parse version %q: %w", s, err)
	}
	return v, nil
}

// String returns the version in the form Parse accepts. For a version
// returned by Parse it is the text that was parsed.
func (v Version) String() string {
	s := strconv.FormatUint(v.Major, 10) + "." + strconv.FormatUint(v.Minor, 10) + "." + strconv.FormatUint(v.Patch, 10)
	if v.Pre != "" {
		s += "-" + v.Pre
	}
	if v.Build != "" {
		s += "+" + v.Build
	}
	return s
}

// Compare returns -1, 0, or +1 as a has lower, equal, or higher precedence
// than b. Build metadata is ignored, so 1.0.0+a and 1.0.0+b are equal. A
// release has higher precedence than any of its pre-releases.
func Compare(a, b Version) int {
	if c := cmp.Compare(a.Major, b.Major); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Minor, b.Minor); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Patch, b.Patch); c != 0 {
		return c
	}
	return comparePre(a.Pre, b.Pre)
}

// comparePre compares two pre-releases. The empty pre-release of a release
// is higher than any other.
func comparePre(a, b string) int {
	switch {
	case a == b:
		return 0
	case a == "":
		return 1
	case b == "":
		return -1
	}
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := range min(len(as), len(bs)) {
		if c := compareIdentifier(as[i], bs[i]); c != 0 {
			return c
		}
	}
	return cmp.Compare(len(as), len(bs))
}

// compareIdentifier compares two pre-release identifiers. Numeric
// identifiers compare by value and sort before alphanumeric ones, which
// compare in ASCII order. Numeric identifiers have no leading zeros, so the
// longer one is the larger, and their length is not limited.
func compareIdentifier(a, b string) int {
	an, bn := isNumeric(a), isNumeric(b)
	switch {
	case an && bn:
		if c := cmp.Compare(len(a), len(b)); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	case an:
		return -1
	case bn:
		return 1
	}
	return strings.Compare(a, b)
}

// parseVersion parses a full version at the start of s and returns the text
// after it. The pre-release and build metadata end at the first character
// that cannot appear in them.
func parseVersion(s string) (Version, string, error) {
	var v Version
	var err error
	if v.Major, s, err = parseNumber(s, "major"); err != nil {
		return Version{}, "", err
	}
	if s, err = expectDot(s, "minor"); err != nil {
		return Version{}, "", err
	}
	if v.Minor, s, err = parseNumber(s, "minor"); err != nil {
		return Version{}, "", err
	}
	if s, err = expectDot(s, "patch"); err != nil {
		return Version{}, "", err
	}
	if v.Patch, s, err = parseNumber(s, "patch"); err != nil {
		return Version{}, "", err
	}
	if rest, ok := strings.CutPrefix(s, "-"); ok {
		if v.Pre, s, err = parseIdentifiers(rest, "pre-release", true); err != nil {
			return Version{}, "", err
		}
	}
	if rest, ok := strings.CutPrefix(s, "+"); ok {
		if v.Build, s, err = parseIdentifiers(rest, "build metadata", false); err != nil {
			return Version{}, "", err
		}
	}
	return v, s, nil
}

func expectDot(s, next string) (string, error) {
	rest, ok := strings.CutPrefix(s, ".")
	if !ok {
		return "", fmt.Errorf("expected . before the %s number", next)
	}
	return rest, nil
}

// parseNumber parses the decimal number at the start of s.
func parseNumber(s, part string) (uint64, string, error) {
	end := 0
	for end < len(s) && isDigit(s[end]) {
		end++
	}
	digits := s[:end]
	switch {
	case digits == "":
		return 0, "", fmt.Errorf("expected the %s number", part)
	case len(digits) > 1 && digits[0] == '0':
		return 0, "", fmt.Errorf("the %s number %s has a leading zero", part, digits)
	}
	n, err := strconv.ParseUint(digits, 10, 64)
	if err != nil {
		return 0, "", fmt.Errorf("the %s number %s is too large", part, digits)
	}
	return n, s[end:], nil
}

// parseIdentifiers parses dot-separated identifiers at the start of s. When
// numeric is true, as for a pre-release, an identifier of only digits must
// not have a leading zero.
func parseIdentifiers(s, part string, numeric bool) (string, string, error) {
	end := 0
	for end < len(s) && (isIdentifierChar(s[end]) || s[end] == '.') {
		end++
	}
	ids := s[:end]
	for id := range strings.SplitSeq(ids, ".") {
		switch {
		case id == "":
			return "", "", fmt.Errorf("empty %s identifier", part)
		case numeric && len(id) > 1 && id[0] == '0' && isNumeric(id):
			return "", "", fmt.Errorf("the %s identifier %s has a leading zero", part, id)
		}
	}
	return ids, s[end:], nil
}

func isDigit(c byte) bool { return '0' <= c && c <= '9' }

func isIdentifierChar(c byte) bool {
	return isDigit(c) || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || c == '-'
}

func isNumeric(id string) bool {
	for i := range len(id) {
		if !isDigit(id[i]) {
			return false
		}
	}
	return id != ""
}
