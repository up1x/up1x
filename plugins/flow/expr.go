package flow

import (
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"cel.dev/cel-go/cel"
	celast "cel.dev/cel-go/common/ast"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/common/types/traits"

	"github.com/up1x/up1x/internal/celtext"
	"github.com/up1x/up1x/sdk/template"
)

// shortcut: the evaluation of templates here is a copy of that of the
// events plugin; move it into the SDK once a third plugin needs it.

// costLimit bounds each evaluation of an expression of a Workflow, as the
// kernel bounds its own.
const costLimit = 1_000_000

// The fields of steps.<name> that an expression may read.
const (
	fieldOutputs = "outputs"
	fieldPhase   = "phase"
)

// newEnv returns the environment of the expressions of a Workflow: inputs,
// the inputs of the Run, and steps, by name, the outputs and the phase of
// each step that ended.
func newEnv() (*cel.Env, error) {
	// The options are those of the expressions of the kernel.
	return cel.NewEnv(
		cel.Variable("inputs", cel.MapType(cel.StringType, cel.DynType)),
		cel.Variable("steps", cel.MapType(cel.StringType, cel.DynType)),
		cel.OptionalTypes(),
		cel.EnableIdentifierEscapeSyntax(),
		cel.CrossTypeNumericComparisons(true),
		cel.DefaultUTCTimeZone(true),
		celtext.Functions(costLimit),
	)
}

// compiler compiles the expressions of a Workflow and collects what is
// wrong with them, and the steps each reads.
type compiler struct {
	env      *cel.Env
	problems []problem
}

type problem struct{ field, msg string }

func (c *compiler) add(field, format string, args ...any) {
	c.problems = append(c.problems, problem{field, fmt.Sprintf(format, args...)})
}

// tmpl is a template string, split and compiled.
type tmpl struct {
	parts []tmplPart
}

type tmplPart struct {
	text string
	prg  cel.Program // nil for literal text
}

// value compiles the template strings within v, at the JSON Pointer ptr,
// adding the steps they read to refs.
func (c *compiler) value(v any, ptr string, refs map[string]bool) any {
	switch x := v.(type) {
	case string:
		if !template.Is(x) {
			return x
		}
		parts, err := template.Split(x)
		if err != nil {
			c.add(ptr, "%v", err)
			return x
		}
		t := &tmpl{}
		for _, p := range parts {
			tp := tmplPart{text: p.Text}
			if p.Expr {
				if tp.prg = c.expr(p.Text, ptr, refs); tp.prg == nil {
					return x
				}
			}
			t.parts = append(t.parts, tp)
		}
		return t
	case map[string]any:
		out := make(map[string]any, len(x))
		for _, k := range slices.Sorted(maps.Keys(x)) {
			out[k] = c.value(x[k], string(jsontext.Pointer(ptr).AppendToken(k)), refs)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = c.value(e, ptr+"/"+strconv.Itoa(i), refs)
		}
		return out
	}
	return v
}

// expr compiles src and adds the steps it reads to refs. It returns nil
// after adding a problem at field.
func (c *compiler) expr(src, field string, refs map[string]bool) cel.Program {
	ast, iss := c.env.Compile(src)
	if iss.Err() != nil {
		c.add(field, "%s: %v", src, iss.Err())
		return nil
	}
	read, msg := stepsRead(ast.NativeRep().Expr())
	if msg != "" {
		c.add(field, "%s: %s", src, msg)
		return nil
	}
	for _, s := range read {
		refs[s] = true
	}
	prg, err := c.env.Program(ast, cel.CostLimit(costLimit))
	if err != nil {
		c.add(field, "%s: %v", src, err)
		return nil
	}
	return prg
}

// stepsRead returns the names of the steps that e reads, and what is wrong
// with how it reads steps: only as steps.<name>.outputs or
// steps.<name>.phase, with the name written literally, so that what a step
// depends on is known before it runs.
func stepsRead(e celast.Expr) ([]string, string) {
	var names []string
	var msg string
	covered := map[int64]bool{}
	celast.PreOrderVisit(e, celast.NewExprVisitor(func(e celast.Expr) {
		if msg != "" {
			return
		}
		if op, field, ok := member(e); ok {
			if name, ok := stepAccess(op); ok {
				if field != fieldOutputs && field != fieldPhase {
					msg = fmt.Sprintf("steps.%s has no field %s; read steps.%s.outputs or steps.%s.phase", name, field, name, name)
					return
				}
				names = append(names, name)
				covered[op.ID()] = true
			}
		}
		if name, ok := stepAccess(e); ok {
			if !covered[e.ID()] {
				msg = fmt.Sprintf("read steps.%s.outputs or steps.%s.phase, not steps.%s itself", name, name, name)
				return
			}
			op, _, _ := member(e)
			covered[op.ID()] = true
		}
		if e.Kind() == celast.IdentKind && e.AsIdent() == "steps" && !covered[e.ID()] {
			msg = "steps is read as steps.<name>.outputs or steps.<name>.phase, with the name of a step written literally"
		}
	}))
	return names, msg
}

// member returns the operand and the field of e when e reads a field: a
// select, or an index with a string literal.
func member(e celast.Expr) (celast.Expr, string, bool) {
	switch e.Kind() {
	case celast.SelectKind:
		return e.AsSelect().Operand(), e.AsSelect().FieldName(), true
	case celast.CallKind:
		call := e.AsCall()
		if call.FunctionName() != "_[_]" || len(call.Args()) != 2 || call.Args()[1].Kind() != celast.LiteralKind {
			return nil, "", false
		}
		s, ok := call.Args()[1].AsLiteral().(types.String)
		return call.Args()[0], string(s), ok
	default:
	}
	return nil, "", false
}

// stepAccess returns the name of the step when e is steps.<name>.
func stepAccess(e celast.Expr) (string, bool) {
	op, name, ok := member(e)
	if !ok || op.Kind() != celast.IdentKind || op.AsIdent() != "steps" {
		return "", false
	}
	return name, true
}

// fill evaluates the templates within v with vars.
func fill(v any, vars map[string]any) (any, error) {
	switch x := v.(type) {
	case *tmpl:
		return x.eval(vars)
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			f, err := fill(e, vars)
			if err != nil {
				return nil, err
			}
			out[k] = f
		}
		return out, nil
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			f, err := fill(e, vars)
			if err != nil {
				return nil, err
			}
			out[i] = f
		}
		return out, nil
	}
	return v, nil
}

// eval gives the value of the template for vars: the value of its one
// expression, of any type, or the text with each expression in it.
func (t *tmpl) eval(vars map[string]any) (any, error) {
	if len(t.parts) == 1 && t.parts[0].prg != nil {
		return eval(t.parts[0].prg, vars)
	}
	var b strings.Builder
	for _, p := range t.parts {
		if p.prg == nil {
			b.WriteString(p.text)
			continue
		}
		v, err := eval(p.prg, vars)
		if err != nil {
			return nil, err
		}
		switch x := v.(type) {
		case string:
			b.WriteString(x)
		case json.Number:
			b.WriteString(string(x))
		case bool, float64:
			j, _ := json.Marshal(x)
			b.Write(j)
		default:
			return nil, fmt.Errorf("${%s} gives a %T, which text cannot hold", p.text, v)
		}
	}
	return b.String(), nil
}

// eval runs prg with vars and returns its value as JSON gives it.
func eval(prg cel.Program, vars map[string]any) (any, error) {
	out, _, err := prg.Eval(vars)
	if err != nil {
		return nil, err
	}
	return jsonValue(out)
}

// celValue turns the numbers of v, as the SDK decodes them, into the
// int64 and float64 that CEL takes.
func celValue(v any) any {
	switch x := v.(type) {
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i
		}
		f, _ := x.Float64()
		return f
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = celValue(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = celValue(e)
		}
		return out
	}
	return v
}

// jsonValue turns the CEL value v into a value of JSON. An integer stays
// exact, as a json.Number.
func jsonValue(v ref.Val) (any, error) {
	switch x := v.(type) {
	case *types.Err:
		return nil, x
	case types.Int:
		return json.Number(strconv.FormatInt(int64(x), 10)), nil
	case types.Uint:
		return json.Number(strconv.FormatUint(uint64(x), 10)), nil
	case types.Double:
		f := float64(x)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, fmt.Errorf("%v is a number JSON cannot hold", f)
		}
		return f, nil
	case types.String:
		return string(x), nil
	case types.Bool:
		return bool(x), nil
	case types.Null:
		return nil, nil
	case traits.Mapper:
		out := map[string]any{}
		for it := x.Iterator(); it.HasNext() == types.True; {
			k := it.Next()
			ks, ok := k.(types.String)
			if !ok {
				return nil, fmt.Errorf("a map with the key %v, which JSON cannot hold", k)
			}
			e, err := jsonValue(x.Get(k))
			if err != nil {
				return nil, err
			}
			out[string(ks)] = e
		}
		return out, nil
	case traits.Lister:
		var out []any
		for it := x.Iterator(); it.HasNext() == types.True; {
			e, err := jsonValue(it.Next())
			if err != nil {
				return nil, err
			}
			out = append(out, e)
		}
		if out == nil {
			out = []any{}
		}
		return out, nil
	}
	return nil, fmt.Errorf("a %s, which JSON cannot hold", v.Type())
}
