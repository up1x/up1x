package exec

import (
	"context"
	"encoding/json/jsontext"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/up1x/up1x/sdk"
)

// The keywords of the schema of the inputs that the plugin reads.
const (
	// keywordArgs marks the input that is the arguments of the program.
	keywordArgs = "x-up1x-args"
	// keywordSensitive marks an input whose value the kernel keeps in a Secret.
	keywordSensitive = "x-up1x-sensitive"
)

// inputNode is what a schema of inputs says of one value: the schemas that always apply to
// it, also through $ref and allOf, as the kernel reads the keywords of up1x.
type inputNode struct {
	root    any
	schemas []map[string]any
}

// inputsOf returns what the spec of a Command says of its inputs.
func inputsOf(spec map[string]any) inputNode {
	return inputNode{root: spec["inputs"]}.of(spec["inputs"])
}

// of returns the node of the value that each of schemas describes.
func (n inputNode) of(schemas ...any) inputNode {
	out := inputNode{root: n.root}
	refs := map[string]bool{}
	var add func(s any)
	add = func(s any) {
		m, ok := s.(map[string]any)
		if !ok {
			return
		}
		out.schemas = append(out.schemas, m)
		if ref, _ := m["$ref"].(string); strings.HasPrefix(ref, "#") && !refs[ref] {
			refs[ref] = true
			add(schemaAt(n.root, ref[1:]))
		}
		all, _ := m["allOf"].([]any)
		for _, s := range all {
			add(s)
		}
	}
	for _, s := range schemas {
		add(s)
	}
	return out
}

// schemaAt returns what is at the JSON Pointer ptr, as a URL writes it, within doc, or nil.
func schemaAt(doc any, ptr string) any {
	ptr, err := url.PathUnescape(ptr)
	if err != nil || ptr != "" && ptr[0] != '/' {
		return nil
	}
	for token := range jsontext.Pointer(ptr).Tokens() {
		switch v := doc.(type) {
		case map[string]any:
			doc = v[token]
		case []any:
			i, err := strconv.Atoi(token)
			if err != nil || i < 0 || i >= len(v) {
				return nil
			}
			doc = v[i]
		default:
			return nil
		}
	}
	return doc
}

// flag reports whether the keyword k is true for the value.
func (n inputNode) flag(k string) bool {
	return slices.ContainsFunc(n.schemas, func(s map[string]any) bool { return s[k] == true })
}

// member returns the node of the member name of the value.
func (n inputNode) member(name string) inputNode {
	var out []any
	for _, s := range n.schemas {
		matched := false
		props, _ := s["properties"].(map[string]any)
		if p, ok := props[name]; ok {
			out, matched = append(out, p), true
		}
		patterns, _ := s["patternProperties"].(map[string]any)
		for pattern, p := range patterns {
			if re, err := regexp.Compile(pattern); err == nil && re.MatchString(name) {
				out, matched = append(out, p), true
			}
		}
		if !matched {
			out = append(out, s["additionalProperties"])
		}
	}
	return n.of(out...)
}

// item returns the node of the element i of the value.
func (n inputNode) item(i int) inputNode {
	var out []any
	for _, s := range n.schemas {
		if prefix, _ := s["prefixItems"].([]any); i < len(prefix) {
			out = append(out, prefix[i])
			continue
		}
		out = append(out, s["items"])
	}
	return n.of(out...)
}

// argsInputs returns the names of the inputs that are the arguments of the program,
// sorted: those marked right in properties, as the kernel, which gives what comes after --
// to that input, looks nowhere else. A Command has at most one.
func argsInputs(spec map[string]any) []string {
	inputs, _ := spec["inputs"].(map[string]any)
	props, _ := inputs["properties"].(map[string]any)
	var names []string
	for name, p := range props {
		if m, _ := p.(map[string]any); m[keywordArgs] == true {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// addArgs adds the arguments that inputs holds to those of p, which reads a script when
// script is set. Without any, p stays as it is.
func addArgs(p *program, spec, inputs map[string]any, script bool) error {
	names := argsInputs(spec)
	if len(names) == 0 {
		return nil
	}
	args, err := stringList(inputs[names[0]], "input "+names[0])
	if err != nil {
		// The kernel put a reference in place of one that the schema marks as a secret.
		return invalid("InvalidInput", "input "+names[0]+" is not a list of strings, or holds a secret, which never goes to the arguments of a program")
	}
	if len(args) == 0 {
		return nil
	}
	if script && len(p.argv) == 1 && slices.Contains(shells, filepath.Base(p.argv[0])) {
		// It would take the first argument for the file of the script.
		p.argv = append(p.argv, "-s", "--")
	}
	p.argv = append(p.argv, args...)
	return nil
}

// shells are the interpreters that read a script from standard input, with arguments, as
// sh -s -- does.
var shells = []string{"sh", "bash", "dash", "ksh", "zsh"}

// secretInputs returns the inputs of r with the value of each secret in place of the
// reference to it: those that the schema marks, and those that the kernel keeps for the
// Run, whichever way the schema marks them.
func secretInputs(ctx context.Context, r *sdk.Request) (map[string]any, error) {
	n := inputsOf(r.Object.Spec)
	out := make(map[string]any, len(r.Inputs))
	for name, v := range r.Inputs {
		var err error
		if out[name], err = resolveInput(ctx, r, n.member(name), name, v); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// resolveInput is secretInputs for v, a value in the input name, that n describes. A
// reference that the Run was given stands for a Secret only when the Command names it: the
// kernel also gives those of its Host, which are not for its programs.
func resolveInput(ctx context.Context, r *sdk.Request, n inputNode, name string, v any) (any, error) {
	if ref, ok := sdk.SecretRefOf(v); ok {
		kept := strings.HasPrefix(ref.Secret, r.Run+"-input-")
		switch {
		case kept, n.flag(keywordSensitive) && namesSecret(r.Object.Spec, ref):
			return r.ResolveSecret(ctx, ref)
		case n.flag(keywordSensitive):
			return nil, &sdk.Error{
				Code: sdk.CodeDenied, Reason: "SecretNotReferenced",
				Message: "input " + name + " refers to the key " + ref.Key + " of Secret " + ref.Secret +
					", which is not in secrets of the Command; name it there, or give the value itself: that of another Run is not kept for this one",
			}
		}
	}
	var err error
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, item := range v {
			if out[k], err = resolveInput(ctx, r, n.member(k), name, item); err != nil {
				return nil, err
			}
		}
		return out, nil
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			if out[i], err = resolveInput(ctx, r, n.item(i), name, item); err != nil {
				return nil, err
			}
		}
		return out, nil
	}
	return v, nil
}

// namesSecret reports whether spec.secrets of a Command holds ref.
func namesSecret(spec map[string]any, ref sdk.SecretRef) bool {
	secrets, _ := spec["secrets"].(map[string]any)
	for _, v := range secrets {
		if named, ok := sdk.SecretRefOf(v); ok && named == ref {
			return true
		}
	}
	return false
}
