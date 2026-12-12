// Package value decodes JSON into the kernel's value model without losing
// the text of numbers.
//
// The value model is what the kernel uses for every free-form part of an
// object, such as spec, status and JSON Schema: map[string]any for objects,
// []any for arrays, json.Number for numbers, string, bool, and nil for null.
// A number keeps the exact text it was written with, so 9007199254740993 is
// never rounded to a 64-bit float on the way in. Whether a number is
// acceptable is decided later, where it is validated.
//
// A Go integer field accepts any JSON number whose value is an integer, as
// the JSON Schema integer type does: 1.0 and 1e3 decode, 1.5 does not.
//
// Decoding is strict: duplicate object member names, invalid UTF-8, unpaired
// surrogates, nesting deeper than 10000, and data after the value are
// rejected.
package value
