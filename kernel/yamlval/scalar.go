package yamlval

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"

	yaml "go.yaml.in/yaml/v4"
)

var (
	// jsonNumber matches the number grammar of JSON.
	jsonNumber = regexp.MustCompile(`^-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE][-+]?[0-9]+)?$`)
	// yamlNumber matches the integers and floats of the YAML 1.2 core
	// schema, which include every JSON number.
	yamlNumber = regexp.MustCompile(`^(?:0o[0-7]+|0x[0-9a-fA-F]+|[-+]?(?:\.[0-9]+|[0-9]+(?:\.[0-9]*)?)(?:[eE][-+]?[0-9]+)?|[-+]?\.(?:inf|Inf|INF)|\.(?:nan|NaN|NAN))$`)
)

// yaml11Booleans are the plain words other than true and false that YAML
// 1.1 reads as booleans. As keys they would silently become true or false in
// tools that still follow YAML 1.1, so such a key has to be quoted.
var yaml11Booleans = []string{
	"y", "Y", "yes", "Yes", "YES",
	"n", "N", "no", "No", "NO",
	"on", "On", "ON",
	"off", "Off", "OFF",
}

// readPlain returns the value of a plain scalar under the YAML 1.2 core
// schema: null, a boolean, a JSON number, or the text as a string. A YAML
// number that JSON cannot write, such as 0x1F or .inf, is an error.
func readPlain(s string) (any, error) {
	switch s {
	case "", "~", "null", "Null", "NULL":
		return nil, nil
	case "true", "True", "TRUE":
		return true, nil
	case "false", "False", "FALSE":
		return false, nil
	}
	if jsonNumber.MatchString(s) {
		return json.Number(s), nil
	}
	if yamlNumber.MatchString(s) {
		return nil, fmt.Errorf("%s is a YAML number that JSON cannot write; write a plain decimal number, or quote it to write a string", s)
	}
	return s, nil
}

// checkPlainKey returns an error unless the plain scalar s reads as a
// string and no YAML 1.1 tool could read it as anything else.
func checkPlainKey(s string) error {
	if s == "<<" {
		return errors.New("merge keys (<<) are not supported; write the values in full")
	}
	if slices.Contains(yaml11Booleans, s) {
		return fmt.Errorf("YAML 1.1 reads the key %s as a boolean; quote the key, as in %q", s, s)
	}
	if v, err := readPlain(s); err != nil || !isString(v) {
		return fmt.Errorf("the key %q is not a string; quote the key", s)
	}
	return nil
}

func isString(v any) bool {
	_, ok := v.(string)
	return ok
}

// Word is a plain word in a file.
type Word struct {
	Pos  Position
	Text string
}

// PlainBooleans returns the values of data, the content of the file name,
// that are written as a plain word which YAML 1.1 reads as a boolean, such as
// yes, in the order of the file. Parse reads each of them as a string. A file
// that Parse refuses may give fewer.
func PlainBooleans(name string, data []byte) []Word {
	loader, err := yaml.NewLoader(bytes.NewReader(data))
	if err != nil {
		return nil
	}
	var out []Word
	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		if n.Kind == yaml.ScalarNode && plain(n) && slices.Contains(yaml11Booleans, n.Value) {
			out = append(out, Word{Pos: Position{File: name, Line: n.Line, Column: n.Column}, Text: n.Value})
		}
		for i, c := range n.Content {
			if n.Kind != yaml.MappingNode || i%2 == 1 {
				walk(c)
			}
		}
	}
	for {
		var n yaml.Node
		if err := loader.Load(&n); err != nil {
			return out
		}
		walk(&n)
	}
}
