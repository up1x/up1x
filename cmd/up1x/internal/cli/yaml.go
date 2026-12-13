package cli

import (
	"encoding/json"
	"slices"

	"go.yaml.in/yaml/v4"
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
			kn.Kind, kn.Value = yaml.ScalarNode, k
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
	case bool:
		n.Kind, n.Tag, n.Value = yaml.ScalarNode, "!!bool", "false"
		if v {
			n.Value = "true"
		}
	case nil:
		n.Kind, n.Tag, n.Value = yaml.ScalarNode, "!!null", "null"
	}
}
