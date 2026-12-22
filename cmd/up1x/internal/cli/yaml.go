package cli

import (
	"encoding/json"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/up1x/up1x/kernel/yamlval"
)

// toNode writes the JSON value v into n, keeping numbers as they were
// written and keys in order.
func toNode(n *yaml.Node, v any) {
	switch v := v.(type) {
	case map[string]any:
		n.Kind = yaml.MappingNode
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			var kn, vn yaml.Node
			toNode(&kn, k)
			if _, ok := parseLine(k + ": 0")[k]; !ok {
				kn.Style = yaml.DoubleQuotedStyle
			}
			toNode(&vn, v[k])
			n.Content = append(n.Content, &kn, &vn)
		}
	case []any:
		n.Kind = yaml.SequenceNode
		for _, e := range v {
			var en yaml.Node
			toNode(&en, e)
			n.Content = append(n.Content, &en)
		}
	case json.Number:
		n.Kind, n.Tag, n.Value = yaml.ScalarNode, "!!int", string(v)
		if _, err := v.Int64(); err != nil {
			n.Tag = "!!float"
		}
	case string:
		n.Kind, n.Tag, n.Value = yaml.ScalarNode, "!!str", v
		// The YAML library writes some strings plain, such as 1e400, that
		// up1x does not read as strings. One of many lines is never plain.
		if !strings.Contains(v, "\n") && parseLine("k: " + v)["k"] != any(v) {
			n.Style = yaml.DoubleQuotedStyle
		}
	case bool:
		n.Kind, n.Tag, n.Value = yaml.ScalarNode, "!!bool", "false"
		if v {
			n.Value = "true"
		}
	case nil:
		n.Kind, n.Tag, n.Value = yaml.ScalarNode, "!!null", "null"
	}
}

// parseLine returns the mapping that up1x reads from line, or nil when it
// reads none.
func parseLine(line string) map[string]any {
	docs, err := yamlval.Parse("", []byte(line))
	if err != nil || len(docs) != 1 {
		return nil
	}
	return docs[0].Value
}
