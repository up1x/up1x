// Package jcs writes JSON values in canonical form and computes digests of
// them.
//
// The canonical form is the JSON Canonicalization Scheme of RFC 8785: no
// whitespace, the shortest string escapes, object members sorted by the
// UTF-16 code units of their names, and every number written the way
// ECMAScript writes a 64-bit float. Values that mean the same thing have the
// same canonical bytes, so a digest of those bytes identifies the value.
// Plugins receive the same bytes, so they see exactly the value that was
// hashed.
//
// Reading every number as a 64-bit float would silently change some of them:
// 9007199254740993 would become 9007199254740992, 0.10000000000000001 would
// become 0.1, and 1e400 would become the largest float. Two different values
// would then share a digest. This package rejects such numbers instead. A
// number is accepted only when its canonical form has exactly the same
// decimal value and its magnitude is at most 2^53-1 (9007199254740991), the
// range in which every integer is exact. Anything larger or more precise has
// to be written as a string.
package jcs
