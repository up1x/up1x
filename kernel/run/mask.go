package run

import (
	"fmt"
	"slices"
	"sync"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/value"
	"github.com/up1x/up1x/spec"
)

// detailsNode describes the details of the errors that the protocol defines.
var detailsNode = sync.OnceValue(func() schema.Node {
	return embedded(spec.ErrorDataSchema()).Property("details")
})

// statusNode describes what the protocol defines of the status of an object.
var statusNode = sync.OnceValue(func() schema.Node {
	return embedded(spec.ObjectStatusSchema()).Property("status")
})

// embedded returns the Node of data, a schema that the kernel brings.
func embedded(data []byte) schema.Node {
	doc, err := value.Decode(data)
	if err != nil {
		panic(fmt.Sprintf("embedded schema: %v", err))
	}
	s, err := schema.Compile(doc)
	if err != nil {
		panic(fmt.Sprintf("embedded schema: %v", err))
	}
	return s.Root()
}

// maskOutputs returns outputs, which s describes unless it is nil, masked
// with the names of their members.
func maskOutputs(m *secret.Masker, s *schema.Schema, outputs map[string]any) map[string]any {
	if outputs == nil {
		return nil
	}
	var n schema.Node
	if s != nil {
		n = s.Root()
	}
	out, _ := maskNames(m, n, outputs).(map[string]any)
	return out
}

// maskStatus returns status, which a plugin wrote for an object whose
// status.outputs s describes unless it is nil, masked with the names of its
// members.
func maskStatus(m *secret.Masker, s *schema.Schema, status map[string]any) map[string]any {
	out, _ := maskNames(m, statusNode(), status).(map[string]any)
	if outputs, ok := status["outputs"].(map[string]any); ok {
		out["outputs"] = maskOutputs(m, s, outputs)
	}
	return out
}

// maskNames returns a copy of v, a value that n describes, masked as
// Masker.Value masks it and with the secrets in the names of members masked
// too, except in the names that n declares: those are public, and what reads
// the value looks for them. Names that become the same are told apart by a
// number, in the order of the names as they were. A reference to the Secret
// of a sensitive value stays as it is.
func maskNames(m *secret.Masker, n schema.Node, v any) any {
	if m == nil {
		return v
	}
	switch x := v.(type) {
	case map[string]any:
		if n.Flag(catalog.KeywordSensitive) && render.IsSecretRef(x) {
			return x
		}
		n = n.WithBranches()
		declared := append(n.Properties(), n.Required()...)
		out := make(map[string]any, len(x))
		var rename []string
		for k, e := range x {
			if m.String(k) != k && !slices.Contains(declared, k) {
				rename = append(rename, k)
				continue
			}
			out[k] = maskNames(m, n.Property(k), e)
		}
		slices.Sort(rename)
		last := map[string]int{}
		for _, k := range rename {
			masked := m.String(k)
			name := masked
			for _, taken := out[name]; taken; _, taken = out[name] {
				last[masked] = max(last[masked], 1) + 1
				name = fmt.Sprintf("%s-%d", masked, last[masked])
			}
			out[name] = maskNames(m, n.Property(k), x[k])
		}
		return out
	case []any:
		n = n.WithBranches()
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = maskNames(m, n.Item(i), e)
		}
		return out
	}
	return m.Value(v)
}
