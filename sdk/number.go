package sdk

import (
	"math"
	"strconv"
	"strings"
)

// ExactNumber reports whether the kernel takes the JSON number text as a number:
// a 64-bit float holds its value exactly, and its magnitude is at most 2^53-1.
// Send any other as a string.
func ExactNumber(text string) bool {
	f, err := strconv.ParseFloat(text, 64)
	// The digits decide: a float that is off by a power of ten is another one.
	return err == nil && math.Abs(f) <= 1<<53-1 && digits(text) == digits(strconv.FormatFloat(f, 'e', -1, 64))
}

// digits returns the significant digits of the number text.
func digits(text string) string {
	text, _, _ = strings.Cut(strings.ToLower(text), "e")
	return strings.Trim(strings.NewReplacer("-", "", ".", "").Replace(text), "0")
}
