// Package expr compiles and evaluates the CEL expressions of the kernel and
// the ${...} templates in the string values of a spec.
//
// Each context has its environment: the variables its expressions may use,
// each with a declared type. The types of the specs and outputs of objects
// come from the JSON Schemas of their kinds, so an expression that reads a
// field the schema does not have, or uses a value against its type, is an
// error when it is compiled. A value without a schema is dyn.
//
// The values of variables are in the value model of package value, and so
// are results: an integer is an int and any other number a double, and a
// result obeys the rules for numbers of the value model. Selecting a key
// that a map does not have is an error; optional types are on, so
// m[?'key'].orValue(”) reads a key that may be missing.
//
// refs is indexed with a string literal only, refs["service/db"], so that
// the objects an expression refers to are known before it runs; refs.name
// works too, also for a name with dashes. A value that is not known yet,
// such as an output that a child of a Composition has not written, is
// evaluated partially: an expression that needs it gives a value that says
// so (see Unknown), and one that does not gives its value.
//
// Every evaluation is bounded by CostLimit.
package expr
