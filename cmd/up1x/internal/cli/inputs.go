package cli

import (
	"cmp"
	"context"
	"errors"
	"os"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/render"
	kernelrun "github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/similar"
	"github.com/up1x/up1x/kernel/value"
)

// inputs returns the inputs that --inputs and --with give to the Run that p asks for. A
// value of --with is read as YAML, so --with n=3 gives a number, unless the action takes
// only text there: then it is what was typed.
func (s *session) inputs(ctx context.Context, f *flags, p api.RunParams) (map[string]any, error) {
	in := map[string]any{}
	if f.inputs != "" {
		data, err := os.ReadFile(f.inputs)
		if err != nil {
			return nil, usage("read %s: %v", f.inputs, err)
		}
		if err := yaml.Unmarshal(data, &in); err != nil {
			return nil, usage("read %s: %v", f.inputs, err)
		}
	}
	// other holds the text of each value that YAML reads as something else than text.
	other := map[string]string{}
	for _, kv := range f.with {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return nil, usage("--with takes key=value, not %q", kv)
		}
		var parsed any
		if err := yaml.Unmarshal([]byte(v), &parsed); err != nil || parsed == nil {
			parsed = v
		}
		in[k] = parsed
		delete(other, k)
		// A reference to a Secret stands for the text of a sensitive input.
		if _, text := parsed.(string); !text && !render.IsSecretRef(parsed) {
			other[k] = v
		}
	}
	if len(other) > 0 {
		root := s.toRun(ctx, p.Target, p.Action).root()
		for k, v := range other {
			if root.Property(k).OnlyStrings() {
				in[k] = v
			}
		}
	}
	if len(in) == 0 {
		return nil, nil
	}
	// The inputs travel as JSON values.
	b, err := jcs.Marshal(in)
	if err != nil {
		return nil, usage("inputs: %v", err)
	}
	var out map[string]any
	return out, value.Unmarshal(b, &out)
}

// runnable is what up1x run tells of an action of an object.
type runnable struct {
	// actions are those of its kind that up1x run takes.
	actions []string
	// takes reports whether the action takes inputs, or may, and inputs is their schema,
	// or nil when the caller may not read it.
	takes  bool
	inputs *schema.Schema
	// spec describes the spec of the object, when that is known.
	spec schema.Node
}

// root returns what describes the inputs, which is nothing when that is not known.
func (r runnable) root() schema.Node {
	if r.inputs == nil {
		return schema.Node{}
	}
	return r.inputs.Root()
}

// toRun returns what there is to tell of action, or else of the default action, of the
// object ref. What cannot be read is left out, as the Run may go on without it.
func (s *session) toRun(ctx context.Context, ref api.Ref, action string) (r runnable) {
	var e api.Explanation
	if s.call(ctx, api.MethodExplain, api.ExplainParams{APIVersion: ref.APIVersion, Kind: ref.Kind}, &e) != nil {
		return r
	}
	if e.Schema != nil && e.Schema.Spec != nil {
		if spec, err := schema.Compile(e.Schema.Spec); err == nil {
			r.spec = spec.Root()
		}
	}
	action = cmp.Or(action, e.DefaultAction)
	for _, a := range e.Actions {
		// Those have commands of their own.
		if a.Name != e.Lifecycle.Delete && a.Name != e.Lifecycle.Adopt {
			r.actions = append(r.actions, a.Name)
		}
		if a.Name != action {
			continue
		}
		doc := a.Inputs
		r.takes = doc != nil
		if a.InputsFrom != "" {
			var g api.Rendered
			r.takes = s.call(ctx, api.MethodGet, api.GetParams{Ref: ref, Subresource: api.SubRendered}, &g) != nil
			all, _ := g.Generated["actions"].(map[string]any)
			of, _ := all[action].(map[string]any)
			if doc, _ = of["inputs"].(map[string]any); doc != nil {
				r.takes = true
			}
		}
		if doc != nil {
			r.inputs, _ = schema.Compile(doc)
		}
	}
	return r
}

// howToRun returns err, with which the kernel refused the Run that p asks for, with the
// command that gives the inputs, when it is about those or about the action.
func (s *session) howToRun(ctx context.Context, err error, f *flags, p api.RunParams) error {
	je, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok {
		return err
	}
	told := *je
	switch je.Reason() {
	case kernelrun.ReasonInvalidInputs:
		root := s.toRun(ctx, p.Target, p.Action).root()
		var with []string
		args := ""
		for _, name := range root.Required() {
			_, given := p.Inputs[name]
			switch {
			case given:
			case root.Property(name).Flag(catalog.KeywordArgs) && f.dashed:
			case root.Property(name).Flag(catalog.KeywordArgs):
				args = argumentsHere
			default:
				with = append(with, shellWord(name)+"=<value>")
			}
		}
		if len(with) == 0 && args == "" {
			return err
		}
		told.Message += msg(msgRunMissing, commandLine(f, root, p.Action, with, args))
	case kernelrun.ReasonUnknownAction:
		// What stands where the action does was likely meant as an input of the default one.
		r := s.toRun(ctx, p.Target, "")
		if len(r.actions) > 0 {
			told.Message += msg(msgRunActions, strings.Join(r.actions, ", "))
		}
		if !r.takes {
			break
		}
		root := r.root()
		names := root.Required()
		if len(names) != 1 {
			names = root.Properties()
		}
		key, text, pair := strings.Cut(p.Action, "=")
		meant := declared(root, key)
		line := ""
		switch {
		case len(names) == 1 && root.Property(names[0]).Flag(catalog.KeywordArgs):
			line = commandLine(f, root, "", nil, shellWord(p.Action))
		case pair && meant != "":
			line = commandLine(f, root, "", []string{shellWord(meant + "=" + text)}, "")
		case pair && key != "" && len(names) == 1:
			line = commandLine(f, root, "", []string{shellWord(names[0]) + "=<value>"}, "")
		case len(names) == 1:
			line = commandLine(f, root, "", []string{shellWord(names[0] + "=" + p.Action)}, "")
		default:
			line = commandLine(f, root, "", []string{"<name>=<value>"}, "")
		}
		told.Message += msg(msgRunGiveInput, line)
	default:
		return err
	}
	return &told
}

// argumentsHere stands for what a person writes after --.
const argumentsHere = "<argument>..."

// declared returns the name of the input that name gives a value to, as root describes the
// inputs: name itself when they may have it, or else the one that was likely meant, or "".
func declared(root schema.Node, name string) string {
	if root = root.WithBranches(); !root.Closed() || slices.Contains(root.Properties(), name) {
		return name
	}
	return similar.Name(name, root.Properties())
}

// commandLine returns the up1x run of f with action, the inputs with and, after --, args.
// The values of the other inputs may be secrets, so they are left for the person to write. One
// that root, which describes the inputs, does not have is left out, or named as it was meant.
func commandLine(f *flags, root schema.Node, action string, with []string, args string) string {
	words := []string{program}
	for _, g := range [][2]string{{"-C", f.dir}, {"-f", f.file}, {"-p", f.project}, {"--context", f.context}} {
		if g[1] != "" {
			words = append(words, g[0], shellWord(g[1]))
		}
	}
	if f.global {
		words = append(words, "-g")
	}
	words = append(words, "run", shellWord(f.args[0]))
	if action != "" {
		words = append(words, shellWord(action))
	}
	given := map[string]bool{"": true}
	for _, w := range with {
		words = append(words, "--with", w)
		name, _, _ := strings.Cut(w, "=")
		given[strings.TrimPrefix(name, "'")] = true
	}
	for _, kv := range f.with {
		name, _, _ := strings.Cut(kv, "=")
		if name = declared(root, name); !given[name] {
			words, given[name] = append(words, "--with", shellWord(name)+"=<value>"), true
		}
	}
	if f.inputs != "" {
		words = append(words, "--inputs", shellWord(f.inputs))
	}
	if f.dryRun {
		words = append(words, "--dry-run")
	}
	if args == "" && f.dashed {
		args = argumentsHere
	}
	if args != "" {
		words = append(words, "--", args)
	}
	return strings.Join(words, " ")
}
