// Package schema compiles JSON Schemas and validates values against them.
//
// Schemas use draft 2020-12 with a few extra rules, because they come from
// Packages and decide which objects the kernel accepts:
//
//   - A schema is one self-contained document. $ref resolves only within it,
//     and nothing is ever loaded from the network or from files.
//   - Only the keywords of draft 2020-12 and x-up1x-* extensions may appear,
//     so a misspelt keyword is an error instead of a check that silently
//     does nothing.
//   - format is an assertion, and only formats that are checked may appear.
//   - Unknown object members are rejected: before compiling, unevaluated
//     properties are forbidden at the root and at every schema that describes
//     an object of its own, the leaf of any $ref or allOf chain.
//   - Every number, in the schema and in the value, must keep its exact value
//     in a 64-bit float, the representation that hashing and plugins use.
//
// The digest of a schema is taken from the schema as written, before
// anything is added to it.
package schema
