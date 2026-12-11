// Package ids creates the identifiers the kernel assigns and converts them
// between their full and short text forms.
//
// Every id the kernel creates (object UIDs, Run names, apply ids, and
// workspace and store ids) is a version 7 UUID written as 36 lowercase hex
// digits and dashes. That text is also a valid DNS-1123 name. A version 7
// UUID starts with its creation time in milliseconds, so ids sort by age and
// database indexes on them stay local.
//
// An id is not a secret and never grants access on its own. Tokens and
// nonces come from a cryptographically secure random source instead.
//
// Short forms use the trailing hex digits, which are random. The leading
// digits encode the creation time: ids created within about 65 seconds of
// each other share their first eight hex digits.
package ids
