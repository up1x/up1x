package semver

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// maxComparators bounds the comparators in one requirement, so a hostile
// requirement cannot make matching arbitrarily slow.
const maxComparators = 32

// Req is a version requirement. The zero Req is "*", which matches every
// release and no pre-release.
type Req struct {
	comparators []comparator
}

type op uint8

const (
	opCaret op = iota
	opTilde
	opExact
	opGreater
	opGreaterEq
	opLess
	opLessEq
	opWildcard
)

var opText = [...]string{
	opCaret:     "^",
	opTilde:     "~",
	opExact:     "=",
	opGreater:   ">",
	opGreaterEq: ">=",
	opLess:      "<",
	opLessEq:    "<=",
	opWildcard:  "",
}

// comparator is one operator and a version that may lack its minor and patch
// numbers. Only a comparator with a patch number can have a pre-release.
type comparator struct {
	op                  op
	major, minor, patch uint64
	hasMinor, hasPatch  bool
	pre                 string
}

// ParseReq parses a requirement in Cargo syntax: comparators separated by
// commas, each an optional operator (^, ~, =, >, >=, <, <=) and a version
// that may omit its minor and patch numbers or end in a wildcard, as in 1.*
// or 1.2.*. Without an operator a comparator is a caret comparator, or a
// wildcard one when it ends in a wildcard. A lone * matches every release.
// Spaces around operators and commas are allowed. Build metadata is
// rejected, because it never affects matching.
func ParseReq(s string) (Req, error) {
	r, err := parseReq(s)
	if err != nil {
		return Req{}, fmt.Errorf("parse requirement %q: %w", s, err)
	}
	return r, nil
}

func parseReq(s string) (Req, error) {
	text := trimSpaces(s)
	if text == "*" {
		return Req{}, nil
	}
	var r Req
	for {
		if len(r.comparators) == maxComparators {
			return Req{}, fmt.Errorf("more than %d comparators", maxComparators)
		}
		c, rest, err := parseComparator(text)
		if err != nil {
			return Req{}, err
		}
		r.comparators = append(r.comparators, c)
		rest = trimSpaces(rest)
		if rest == "" {
			return r, nil
		}
		next, ok := strings.CutPrefix(rest, ",")
		if !ok {
			return Req{}, fmt.Errorf("expected , before %q", rest)
		}
		text = trimSpaces(next)
	}
}

func parseComparator(s string) (comparator, string, error) {
	var c comparator
	c.op, s = parseOp(s)
	explicit := c.op != opWildcard
	if !explicit {
		c.op = opCaret
	}
	s = trimSpaces(s)
	if strings.HasPrefix(s, "*") {
		return comparator{}, "", errors.New("* must be the whole requirement")
	}
	var err error
	if c.major, s, err = parseNumber(s, "major"); err != nil {
		return comparator{}, "", err
	}
	var wildcard bool
	if s, wildcard, err = c.parseMinor(s); err != nil {
		return comparator{}, "", err
	}
	var patchWildcard bool
	if s, patchWildcard, err = c.parsePatch(s, wildcard); err != nil {
		return comparator{}, "", err
	}
	if (wildcard || patchWildcard) && !explicit {
		c.op = opWildcard
	}
	if rest, ok := strings.CutPrefix(s, "-"); ok && c.hasPatch {
		if c.pre, s, err = parseIdentifiers(rest, "pre-release", true); err != nil {
			return comparator{}, "", err
		}
	}
	if strings.HasPrefix(s, "+") {
		return comparator{}, "", errors.New("build metadata is not allowed in a requirement")
	}
	return c, s, nil
}

// parseMinor parses ".minor" or ".*" after the major number.
func (c *comparator) parseMinor(s string) (string, bool, error) {
	rest, ok := strings.CutPrefix(s, ".")
	if !ok {
		return s, false, nil
	}
	if rest, ok := strings.CutPrefix(rest, "*"); ok {
		return rest, true, nil
	}
	var err error
	if c.minor, rest, err = parseNumber(rest, "minor"); err != nil {
		return "", false, err
	}
	c.hasMinor = true
	return rest, false, nil
}

// parsePatch parses ".patch" or ".*" after the minor number. A number
// cannot follow a wildcard minor.
func (c *comparator) parsePatch(s string, afterWildcard bool) (string, bool, error) {
	rest, ok := strings.CutPrefix(s, ".")
	if !ok {
		return s, false, nil
	}
	if rest, ok := strings.CutPrefix(rest, "*"); ok {
		return rest, true, nil
	}
	if afterWildcard {
		return "", false, errors.New("a number cannot follow a wildcard")
	}
	var err error
	if c.patch, rest, err = parseNumber(rest, "patch"); err != nil {
		return "", false, err
	}
	c.hasPatch = true
	return rest, false, nil
}

// parseOp parses the operator at the start of s. It returns opWildcard when
// there is none.
func parseOp(s string) (op, string) {
	for _, o := range []op{opGreaterEq, opLessEq, opGreater, opLess, opExact, opTilde, opCaret} {
		if rest, ok := strings.CutPrefix(s, opText[o]); ok {
			return o, rest
		}
	}
	return opWildcard, s
}

func trimSpaces(s string) string { return strings.Trim(s, " ") }

// String returns the requirement in normalized form: comparators separated
// by ", ", each with its operator written out.
func (r Req) String() string {
	if len(r.comparators) == 0 {
		return "*"
	}
	parts := make([]string, len(r.comparators))
	for i, c := range r.comparators {
		parts[i] = c.String()
	}
	return strings.Join(parts, ", ")
}

func (c comparator) String() string {
	s := opText[c.op] + strconv.FormatUint(c.major, 10)
	switch {
	case c.hasMinor:
		s += "." + strconv.FormatUint(c.minor, 10)
		switch {
		case c.hasPatch:
			s += "." + strconv.FormatUint(c.patch, 10)
			if c.pre != "" {
				s += "-" + c.pre
			}
		case c.op == opWildcard:
			s += ".*"
		}
	case c.op == opWildcard:
		s += ".*"
	}
	return s
}

// Matches reports whether v satisfies every comparator of r. A pre-release
// v also needs a comparator with a pre-release and the same
// major.minor.patch.
func (r Req) Matches(v Version) bool {
	return r.matchesIgnoringPre(v) && (v.Pre == "" || r.allowsPre(v))
}

func (r Req) matchesIgnoringPre(v Version) bool {
	for _, c := range r.comparators {
		if !c.matches(v) {
			return false
		}
	}
	return true
}

func (r Req) allowsPre(v Version) bool {
	for _, c := range r.comparators {
		if c.pre != "" && c.major == v.Major && c.hasMinor && c.minor == v.Minor && c.hasPatch && c.patch == v.Patch {
			return true
		}
	}
	return false
}

// Check returns nil if r matches v and a *MismatchError otherwise.
func (r Req) Check(v Version) error {
	if r.Matches(v) {
		return nil
	}
	release := Version{Major: v.Major, Minor: v.Minor, Patch: v.Patch}
	return &MismatchError{Version: v, Req: r, Prerelease: v.Pre != "" && r.Matches(release)}
}

// MismatchError reports a version that does not satisfy a requirement.
type MismatchError struct {
	Version Version
	Req     Req

	// Prerelease reports that the version is a pre-release whose release
	// would match. Such a version needs a requirement that names a
	// pre-release of the same major.minor.patch.
	Prerelease bool
}

// Error implements the error interface.
func (e *MismatchError) Error() string {
	msg := fmt.Sprintf("version %s does not match %s", e.Version, e.Req)
	if !e.Prerelease {
		return msg
	}
	suggest := Version{Major: e.Version.Major, Minor: e.Version.Minor, Patch: e.Version.Patch, Pre: e.Version.Pre}
	return msg + "; a pre-release matches only a requirement that names a pre-release of the same major.minor.patch, such as ^" + suggest.String()
}

func (c comparator) matches(v Version) bool {
	switch c.op {
	case opExact, opWildcard:
		return c.matchesExact(v)
	case opGreater:
		return c.compare(v) > 0
	case opGreaterEq:
		return c.matchesExact(v) || c.compare(v) > 0
	case opLess:
		return c.compare(v) < 0
	case opLessEq:
		return c.matchesExact(v) || c.compare(v) < 0
	case opTilde:
		return c.matchesTilde(v)
	default:
		return c.matchesCaret(v)
	}
}

// matchesExact reports whether v equals c in every part c names.
func (c comparator) matchesExact(v Version) bool {
	return v.Major == c.major &&
		(!c.hasMinor || v.Minor == c.minor) &&
		(!c.hasPatch || v.Patch == c.patch) &&
		v.Pre == c.pre
}

// compare returns +1 when v is strictly above every version c covers, -1
// when strictly below, and 0 when v lies within what c leaves free. A
// missing minor or patch number covers all of its values.
func (c comparator) compare(v Version) int {
	if v.Major != c.major {
		return sign(v.Major > c.major)
	}
	if !c.hasMinor {
		return 0
	}
	if v.Minor != c.minor {
		return sign(v.Minor > c.minor)
	}
	if !c.hasPatch {
		return 0
	}
	if v.Patch != c.patch {
		return sign(v.Patch > c.patch)
	}
	return comparePre(v.Pre, c.pre)
}

func sign(above bool) int {
	if above {
		return 1
	}
	return -1
}

func (c comparator) matchesTilde(v Version) bool {
	if v.Major != c.major || c.hasMinor && v.Minor != c.minor {
		return false
	}
	if c.hasPatch && v.Patch != c.patch {
		return v.Patch > c.patch
	}
	return comparePre(v.Pre, c.pre) >= 0
}

func (c comparator) matchesCaret(v Version) bool {
	if v.Major != c.major {
		return false
	}
	if !c.hasMinor {
		return true
	}
	if !c.hasPatch {
		if c.major > 0 {
			return v.Minor >= c.minor
		}
		return v.Minor == c.minor
	}
	switch {
	case c.major > 0:
		if v.Minor != c.minor {
			return v.Minor > c.minor
		}
		if v.Patch != c.patch {
			return v.Patch > c.patch
		}
	case c.minor > 0:
		if v.Minor != c.minor {
			return false
		}
		if v.Patch != c.patch {
			return v.Patch > c.patch
		}
	default:
		if v.Minor != c.minor || v.Patch != c.patch {
			return false
		}
	}
	return comparePre(v.Pre, c.pre) >= 0
}
