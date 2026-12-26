# YAML files

Workspace files and Package files are YAML. up1x reads them into the same
values as JSON: objects, arrays, strings, numbers, booleans and null. Only the
part of YAML that maps one to one onto JSON is accepted, so a file means the
same thing to every reader and every value has exactly one place in the file.

## Encoding

- A file is UTF-8. A UTF-8 byte order mark at the start is allowed. UTF-16 and
  UTF-32 are rejected.
- Every decoded string is valid UTF-8, so an escape such as `"\ud800"` (an
  unpaired surrogate) is rejected.
- The directives `%YAML` and `%TAG` are rejected.

## Documents

- A file may hold several documents separated by `---`.
- A document that holds nothing, or only comments, is skipped.
- The root of every other document is a mapping.
- Mappings and sequences nest at most 10000 deep, the limit of the JSON
  encoder.

## Anchors, aliases, merge keys and tags

- Anchors (`&name`), aliases (`*name`) and merge keys (`<<`) are rejected:
  write the value in full. Reuse in up1x goes through Packages, Compositions
  and Overlays; aliases also allow small files that expand into huge values,
  and without them every value has one position for error messages. This
  rule may be relaxed later without breaking files that follow it.
- Explicit tags are rejected, for example `!!str`, `!!binary`, `!foo` and the
  non-specific tag `!`. To write a string, quote it.

## Keys

- A key is a scalar that reads as a string. Mappings and sequences cannot be
  keys.
- A plain (unquoted) key that YAML 1.1 reads as a boolean is rejected with a
  request to quote it: `y`, `Y`, `yes`, `Yes`, `YES`, `n`, `N`, `no`, `No`,
  `NO`, `on`, `On`, `ON`, `off`, `Off`, `OFF`. Tools that follow YAML 1.1
  would read such a key as `true` or `false`.
- Any other plain key that is not a string under the scalar rules below is
  rejected the same way, for example `true`, `null`, `~`, an empty key, `1`
  and `1.5`.
- A key may appear only once in a mapping. Keys are compared after decoding,
  so `a` and `"a"` are the same key. The error names both positions.

## Scalars

A plain scalar is read with the YAML 1.2 core schema:

| Written | Value |
| --- | --- |
| `null`, `Null`, `NULL`, `~`, or nothing | null |
| `true`, `True`, `TRUE`, `false`, `False`, `FALSE` | boolean |
| text that is a JSON number, such as `-0`, `1e3`, `0.10` | number, with its text kept as written |
| a YAML 1.2 number that is not a JSON number, such as `0x1F`, `0o17`, `017`, `+1`, `.5`, `1.`, `.inf`, `.nan` | rejected: write a plain decimal number, or quote it for a string |
| anything else, such as `yes`, `on`, `1_000`, `2026-12-12` | string, exactly as written |

Quoted scalars and block scalars (`|`, `>`) are always strings.

A number must survive a round trip through a 64-bit float unchanged, and an
integer must be within ±(2^53−1). Otherwise it is rejected with a request to
write it as a string: `0.10000000000000001` is rejected because it reads back
as `0.1`, while `0.10` is accepted because it has the same value as `0.1`.

## Positions

Errors name the file, the line and the column of the problem, as
`file:line:column: message`, also those of the schema of a kind. For a field, a
shorthand key, a kind, an action or a value of an `enum` that is not there, the message
ends with `did you mean "image"?` when one name is close: at most one letter of three is
wrong, and three in all, and no other name is as close. Lines and columns count from 1, and a column
counts characters, not bytes. A problem in a value that later checks find is
reported at the key of a mapping member, at the item of a sequence, or, for
a field that is missing, at the mapping that lacks it.
