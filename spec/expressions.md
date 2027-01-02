# Expressions

Expressions are written in [CEL](https://cel.dev), as `cel.dev/cel-go`
implements it, with its standard library and optional types. A `when`
is a CEL expression that gives a bool. The string values of a spec, of the
template of a child of a Composition, of the `with` of a step, and of the outputs of a
Composition or of an action with steps hold CEL inside `${...}` templates.

## Variables and their types

Each place where an expression is written gives it a set of variables.
Every variable has a declared type, so an expression is type checked when
it is compiled: a variable that does not exist, a field that a type does
not have, or a value used against its type is an error before anything
runs.

The types of the spec and of the `status.outputs` of an object come from
the JSON Schemas of its kind:

| JSON Schema | CEL type |
| --- | --- |
| `type: string`, `integer`, `number` or `boolean` | `string`, `int`, `double` or `bool` |
| one of these and `null` | the same type, which may also be `null` |
| `type: array` with `items` | a list of the type of the items |
| `type: array` without `items`, or with `prefixItems` | a list of `dyn` |
| an object whose schema names its fields in `properties` and allows no others | an object type with one field per property |
| an object with `additionalProperties` as its only description of its fields | a map from `string` to the type of `additionalProperties` |
| any other object | a map from `string` to `dyn` |
| an `enum` or `const` of strings only, of integers only, or of bools only, without `type` | `string`, `int` or `bool` |
| anything else, and a schema whose shape depends on `anyOf`, `oneOf`, `not`, `if`, `then`, `else` or `dependentSchemas` | `dyn` |

Only the schemas that always apply to a value count: the schema at its
place and those that `$ref`, `$dynamicRef` and `allOf` add. A kind whose
Definition types no `status.outputs` gives a map from `string` to `dyn`.

`self` is an object with its effective spec, as `{apiVersion, kind,
metadata: {name, uid}, spec}`, and with its `status` in the `map` of a kind
that implements an Interface. It has no labels and no annotations, so what
`traitsWhen`, the templates of a Composition and `map` give follows from
the spec alone, never from labels that writes through the API may add. In
`traitsWhen` and the templates of a Composition, a field with the format
`up1x-file` or `up1x-dir` is still its path, which a template may pass on to
such a field of a child.
`object` and `oldObject` of a Policy or a Role have their labels and
annotations, but for [`up1x.dev/ownership`](kinds.md#ownership).

`refs` is indexed with a string literal only, `refs["service/db"]`, so the
objects an expression refers to are known before it runs. `refs.name` is
the same as `refs["name"]`, also for a name with dashes: `refs.toko-web`
is read as `refs["toko-web"]`, outside string literals.

In an action with steps ([`package.md`](package.md#steps)), of which those that
[the spec of an object holds](package.md#steps-from-the-spec) have no `self`:

- `steps` holds the steps before, by name, as `{phase, outputs}`. An expression reads one of the
  two, never a step whole. It is indexed with a
  string literal only, and `steps.name` is the same as `steps["name"]`, also for a name
  with dashes. The type of `outputs` comes from the outputs of the action that the step
  runs. An output marked `x-up1x-type-from` has the type that the step writes in the
  input it names, and without that input there is none.
- A field of `self.spec` with the format `up1x-file` is `{path, digest, size}`, and one with
  `up1x-dir` is `{path, digest, files, size}`, as
  [the effective spec](rendered.md#files-and-folders) holds them, so a change of the content
  changes what the steps read. `path` is as the spec writes it, relative to the workspace,
  and that is where `exec` of `host/local` runs a program without `workdir`. The program finds there
  what the workspace holds by then, the ignored files too, and not the snapshot of the apply.
  A Host with `ssh` does not have it.
- `self` also has `dir`, the path of [the folder that up1x keeps for the
  object](store.md#folders-of-objects).

The error for a field that an object does not have names the one that was likely meant,
or those that it has.

## Values

A value is read from JSON: an integer is an `int` where its type is `int`
or `dyn`, and any other number a `double`. A result goes back to JSON and
obeys the rules for numbers of [`schema.md`](schema.md): an integer beyond
±(2^53−1), and a number that a 64-bit float does not hold exactly, is an
error, and so is a value JSON cannot hold, such as a timestamp or NaN.

Selecting a key that a map does not have, or a field that an object does
not have, is an error. Optional types are on, so
`object.metadata.labels[?'env'].orValue('')` reads a key that may be
missing, and so do `has()` and `in`.

## Functions on text

Besides the standard library, every expression has the functions of the
[strings extension](https://github.com/cel-expr/cel-spec/blob/master/doc/extensions/strings.md)
of CEL. Positions count characters from 0, and one outside the text is an
error.

| Function | Gives |
| --- | --- |
| `s.split(sep)`, `s.split(sep, n)` | the list of the parts of `s` between each `sep`, at most `n` |
| `list.join()`, `list.join(sep)` | the texts of the list as one, with `sep` between them |
| `s.trim()` | `s` without the white space around it |
| `s.replace(old, new)`, `s.replace(old, new, n)` | `s` with each `old` as `new`, the first `n` only |
| `s.substring(from)`, `s.substring(from, to)` | the part of `s` from `from`, up to `to` |
| `s.charAt(i)` | the character at `i`, and `""` at the end of `s` |
| `s.indexOf(t)`, `s.indexOf(t, from)` | where `t` first starts, from `from` on, or `-1` |
| `s.lastIndexOf(t)`, `s.lastIndexOf(t, from)` | where `t` last starts, at or before `from`, or `-1` |
| `s.lowerAscii()`, `s.upperAscii()` | `s` with its ASCII letters in that case |
| `s.reverse()` | the characters of `s` in reverse |
| `s.format(list)` | `s` with `%s`, `%d`, `%f`, `%e`, `%b`, `%x`, `%X` and `%o` as the values of the list, and `%%` as `%` |
| `strings.quote(s)` | `s` in double quotes, with escapes |

So `steps.size.outputs.value.trim().split(' ')[0]` is the first word that a
program printed.

## Templates

A `${` in a string value starts an expression, and the `}` that closes it
is found as the CEL lexer finds it: brackets nest, and a `}` inside a
string literal or a comment closes nothing, so `${"}"}` is the string `}`.
`$${` is the literal text `${`. A template never writes a key or a
structure; it only gives the value of the string it is in. A field whose
schema has `x-up1x-template: false` holds no template for the kernel: its
strings stay as written, for the plugin that owns the kind to evaluate
([`package.md`](package.md)). The error for `${HOME}`, a name that no variable has here,
also says to write `$${HOME}` for a variable of a shell.

- A string that is one expression and nothing else, such as `${1}`, gives
  the value of the expression, of any type.
- An expression inside other text, such as `port-${1}`, must give a
  string, a number or a bool. A string is inserted as it is, a number in
  its canonical JSON form (RFC 8785), and a bool as `true` or `false`.
  `null`, a list or a map inside other text is an error.

Where the schema of a value takes only a string, a whole number or a bool
that a string of one expression gives becomes its text, as inside other
text: with a `port` of 8080, `argv: [serve, "${self.spec.port}"]` gives
`"8080"`. This holds for the spec of an object, for the template of a child
and the `with` of a step, for the outputs of a
Composition, and for those of a converge by steps with a `schema.status`. As
for the types of variables, only the schemas that always apply say what a
value takes. Nothing else changes:

- A number that is not of the type `int` is an error there, as its text is
  not certain: `1.0` is also `1`. `string(...)` around it gives a text.
- A number or a bool written without an expression is an error there, as in
  `argv: [serve, 8080]`: YAML reads `1.10` as `1.1` before up1x sees it.
- A place that also takes a number or a bool gets that.
- The `with` of a Trigger is evaluated by its
  plugin, which does not know what the target takes: write `string(...)`
  there.

## Values not known yet

Some values are not known when an expression is first evaluated, such as
an output of a child of a Composition before the child has written it. An
expression that needs such a value gives, in its place:

```json
{"up1x.dev/unknown": ["db.status.outputs"]}
```

Only the kernel writes the member `up1x.dev/unknown`. A spec, the template
of a child, the default of a schema and the value of an expression never
have a member with that name, so no value can pass for one not known yet.

The list names the values it depends on, sorted. An expression that does
not need them gives its value. A string with an expression that gives a
value not known yet is not known as a whole.

## Cost

Each evaluation of an expression is bounded to a cost of 1,000,000 in the
runtime cost model of `cel-go`, which counts about one unit per operation
and per element that a function or a macro visits. An expression that
goes over it is an error. A function on text costs a unit for each
character that it builds, and one that would go over the bound by itself is
not started. The bound leaves room for expressions over objects with
thousands of labels, conditions or list elements, and stops nested loops
over them.
