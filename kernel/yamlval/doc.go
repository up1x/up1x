// Package yamlval reads YAML files into the kernel's value model.
//
// The YAML library only builds the node tree. Every scalar is then read by
// this package with its own rules, so the result never depends on the
// resolver of the library, and the text of a number stays exactly as written.
//
// Only the part of YAML that maps one to one onto JSON is accepted. Anchors,
// aliases, merge keys, tags and directives are rejected; every key is a
// string; and a plain scalar is null, a boolean, a JSON number or a string.
// Each document also records where its values are, so later checks can
// report a problem as file:line:column.
package yamlval
