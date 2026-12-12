# JSON Schema

The spec of every object is validated with a JSON Schema: the schema of
its kind. The schemas of the kernel kinds are in [`kinds/`](kinds/); a
Package brings the schemas of its own kinds. Every schema follows the
rules below, so a schema means the same thing to every component and
cannot reach outside itself.

## Rules for a schema

1. **Draft.** Schemas are JSON Schema 2020-12. `$schema` is either left
   out or exactly `https://json-schema.org/draft/2020-12/schema`.
2. **Keywords.** Only the keywords of draft 2020-12 and keywords that
   start with `x-up1x-` are allowed. Any other keyword is an error, so a
   typo such as `propertes` cannot quietly turn off a check. Keywords of
   older drafts, such as `definitions` or `dependencies`, are errors that
   name the keyword that replaces them. Validation ignores the content of
   `x-up1x-*` keywords.
3. **References.** `$ref` and `$dynamicRef` resolve only within the schema
   document: to a JSON Pointer, to an `$anchor` or `$dynamicAnchor`, or to
   a schema resource with an `$id` embedded in the document. Nothing is
   ever fetched, from the network or from a file, and a reference that
   resolves to nothing in the document is an error when the schema is
   compiled. An `$id` must not have a fragment and must not repeat
   another `$id` of the document.
4. **Formats.** `format` is an assertion:
   - The formats of draft 2020-12 are checked: `date-time`, `date`,
     `time`, `duration`, `email`, `hostname`, `ipv4`, `ipv6`, `uri`,
     `uri-reference`, `iri`, `iri-reference`, `uri-template`, `uuid`,
     `json-pointer`, `relative-json-pointer` and `regex`.
   - `idn-email` and `idn-hostname` are not supported yet: a schema that
     uses them is an error rather than a check that lets every string
     through.
   - `up1x-file` and `up1x-dir` describe a path of a file or a folder in
     the workspace. The value must be a non-empty string without NUL that
     is relative and, after cleaning, does not lead out of the folder it
     is relative to (`../x` and `a/../../x` do not match). Where the path
     leads through symbolic links is checked when it is used.
   - Any other format name is an error.
5. **Numbers.** Every number in a schema must be exact in a 64-bit float,
   as in every other value (see "Numbers" below), because the digest of a
   schema is taken over its canonical JSON.

## Unknown fields

A field that the schema does not describe is rejected. The validator
treats the schema as if `"unevaluatedProperties": false` were written:

- at the root of the schema, and
- at every schema directly under `properties`, `patternProperties`,
  `additionalProperties`, `items` or `prefixItems`,

when that schema, or a schema that applies to the same value through
`$ref`, `$dynamicRef`, `allOf`, `anyOf`, `oneOf`, `if`, `then`, `else` or
`dependentSchemas` (followed to any depth), declares `properties` or
`patternProperties`, and the schema itself sets neither
`additionalProperties` nor `unevaluatedProperties`.

It is never added at the root of an `allOf`, `anyOf` or `oneOf` branch, of
`not`, `if`, `then`, `else` or `dependentSchemas`, or of a `$defs` entry.
There it would only see the fields evaluated inside that branch, so a base
schema extended through `$ref` would reject valid values. `not` does not
count as declaring fields, so a schema such as
`{"anyOf": [{"type": "string"}, {"type": "object"}]}` or `{"type":
"object"}` without `properties` still accepts any member.

One consequence: when two schemas that apply to the same value both
describe the same member object, each rejects the fields only the other
one knows. Describe such a member in one place.

To accept unknown fields on purpose, write `"additionalProperties": true`.

## Numbers

A value fails validation, whatever its schema says, when it holds a number
that a 64-bit float does not hold exactly: an integer beyond ±(2^53−1),
or a decimal whose value changes when read as a binary64, such as
`0.10000000000000001`. `0.10` is exact. Such a number must be written as a
string.

## Digest

The digest of a schema is `sha256:` followed by the lowercase hex SHA-256
of the canonical JSON (RFC 8785) of the schema as written, before
anything is added to it. Two schemas that differ only in the order of
their members have the same digest.
