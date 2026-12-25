package ids

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"uuid"
)

const (
	// ShortLen is the number of trailing hex digits in a short form when no
	// other id in the set shares them.
	ShortLen = 8

	// MinSuffixLen is the fewest trailing hex digits that Resolve accepts as
	// a reference to an id.
	MinSuffixLen = 6
)

// ErrNotFound reports that a reference matches no id in the set.
var ErrNotFound = errors.New("no id matches")

// ErrInvalidRef reports a reference that is empty, longer than an id, or
// holds characters other than hex digits and dashes.
var ErrInvalidRef = errors.New("invalid id reference")

// AmbiguousError reports a reference that matches more than one id.
type AmbiguousError struct {
	// Ref is the reference as given.
	Ref string
	// Candidates are the matching ids in ascending order.
	Candidates []string
}

// Error implements the error interface.
func (e *AmbiguousError) Error() string {
	return fmt.Sprintf("id reference %q matches %d ids", e.Ref, len(e.Candidates))
}

// New returns a new version 7 UUID in canonical text form.
func New() string {
	return uuid.NewV7().String()
}

// Valid reports whether s is a version 7 UUID with the RFC 9562 variant,
// written in canonical text form: 36 characters of lowercase hex digits and
// dashes. Ids read from outside the kernel, such as a workspace id that
// becomes part of a store path, are checked with Valid before use.
func Valid(s string) bool {
	u, err := uuid.Parse(s)
	if err != nil || u.String() != s {
		return false
	}
	const version7, variantRFC = 0x70, 0x80
	return u[6]&0xf0 == version7 && u[8]&0xc0 == variantRFC
}

// Time returns when id was made, to the millisecond, or false when id is not
// valid.
func Time(id string) (time.Time, bool) {
	if !Valid(id) {
		return time.Time{}, false
	}
	u := uuid.MustParse(id)
	return time.UnixMilli(int64(binary.BigEndian.Uint64(u[:8]) >> 16)), true
}

// Resolve returns the id in set that ref refers to. A reference is a full
// id, a tail of at least MinSuffixLen hex digits, or a head of any length
// that a single id starts with. Dashes in ref are ignored and hex letters may
// be in either case, so a full id may also be given without dashes.
//
// Resolve returns an error wrapping ErrInvalidRef for a malformed reference,
// an error wrapping ErrNotFound when nothing matches, and an *AmbiguousError
// when more than one id matches. A reference that is the tail of one id and
// the head of another is ambiguous.
func Resolve(ref string, set []string) (string, error) {
	digits, ok := refDigits(ref)
	if !ok {
		return "", fmt.Errorf("%w %q", ErrInvalidRef, ref)
	}
	var found []string
	for _, id := range set {
		if matches(digits, hexDigits(id)) {
			found = append(found, id)
		}
	}
	slices.Sort(found)
	found = slices.Compact(found)
	switch len(found) {
	case 0:
		return "", fmt.Errorf("%w %q", ErrNotFound, ref)
	case 1:
		return found[0], nil
	default:
		return "", &AmbiguousError{Ref: ref, Candidates: found}
	}
}

// Short returns the short form of id: its last ShortLen hex digits, or more
// when needed so that Resolve maps the result back to id within set. The set
// may or may not contain id itself. The id must be Valid.
func Short(id string, set []string) string {
	digits := hexDigits(id)
	for n := ShortLen; n < len(digits); n++ {
		tail := digits[len(digits)-n:]
		if !matchesOther(tail, id, set) {
			return tail
		}
	}
	return digits
}

// matchesOther reports whether ref matches an id in set other than id.
func matchesOther(ref, id string, set []string) bool {
	for _, other := range set {
		if other != id && matches(ref, hexDigits(other)) {
			return true
		}
	}
	return false
}

// matches reports whether ref, a string of lowercase hex digits, refers to
// the id whose hex digits are digits.
func matches(ref, digits string) bool {
	return strings.HasPrefix(digits, ref) ||
		len(ref) >= MinSuffixLen && strings.HasSuffix(digits, ref)
}

// hexDigits returns id without its dashes.
func hexDigits(id string) string {
	return strings.ReplaceAll(id, "-", "")
}

// refDigits returns ref without dashes and in lowercase, and whether the
// result is between one and 32 hex digits long.
func refDigits(ref string) (string, bool) {
	digits := strings.ReplaceAll(ref, "-", "")
	if digits == "" || len(digits) > 32 {
		return "", false
	}
	for i := range len(digits) {
		if !isHex(digits[i]) {
			return "", false
		}
	}
	return strings.ToLower(digits), true
}

func isHex(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}
