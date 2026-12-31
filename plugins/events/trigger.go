package events

import (
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"cel.dev/cel-go/cel"
	celast "cel.dev/cel-go/common/ast"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/common/types/traits"

	"github.com/up1x/up1x/internal/celtext"
	"github.com/up1x/up1x/sdk"
	"github.com/up1x/up1x/sdk/template"
)

// kindTrigger is the kind whose objects run actions for events.
const kindTrigger = "Trigger"

// costLimit bounds each evaluation of an expression of a Trigger, as the
// kernel bounds its own.
const costLimit = 1_000_000

// attributes are the members an event may have besides its extensions.
var attributes = []string{"specversion", "id", "source", "type", "subject", "time", "datacontenttype", "dataschema", "data", "up1xrun"}

// compiled is the spec of a Trigger, with its expressions compiled.
type compiled struct {
	source   string // the source of the events it reads: a Source, or system
	when     cel.Program
	per      cel.Program
	max      int
	window   time.Duration
	debounce time.Duration
	runs     []runSpec
	// suspend passes over every event: none waits for a later start.
	suspend bool
}

// runSpec is one action that a Trigger runs for an event.
type runSpec struct {
	target, action string
	with           any // the inputs, each template string as a tmpl
}

// tmpl is a template string of with, split and compiled.
type tmpl struct {
	parts []tmplPart
}

type tmplPart struct {
	text string
	prg  cel.Program // nil for literal text
}

// newEnv returns the environment of the expressions of a Trigger: event,
// a map from its attributes to their values.
func newEnv() (*cel.Env, error) {
	// The options are those of the expressions of the kernel.
	return cel.NewEnv(
		cel.Variable("event", cel.MapType(cel.StringType, cel.DynType)),
		cel.OptionalTypes(),
		cel.EnableIdentifierEscapeSyntax(),
		cel.CrossTypeNumericComparisons(true),
		cel.DefaultUTCTimeZone(true),
		celtext.Functions(costLimit),
	)
}

// validateTrigger answers object/validate for a Trigger. The events that
// the Source it reads declares, or those of the kernel, give the fields of
// event.data that its expressions may read.
func validateTrigger(o sdk.Object, refs []sdk.ValidateRef) []sdk.Problem {
	var events []sdk.EventType
	known := false
	if o.Spec["system"] == true {
		events, known = sdk.SystemEvents(), true
	}
	for _, r := range refs {
		if r.Path == "/source" {
			events, known = r.Events, true
		}
	}
	if !known {
		events = nil
	}
	_, problems := compileTrigger(o.Spec, &fieldCheck{events: events, known: known})
	return problems
}

// fieldCheck checks the fields of event that an expression reads against
// the schemas of the data of events. Without known it checks nothing.
type fieldCheck struct {
	events []sdk.EventType
	known  bool
}

// compileTrigger compiles spec, checking its expressions with fc when it
// is set, and returns what is wrong with it.
func compileTrigger(spec map[string]any, fc *fieldCheck) (*compiled, []sdk.Problem) {
	var ps []sdk.Problem
	add := func(field, format string, args ...any) {
		ps = append(ps, sdk.Problem{Field: field, Message: fmt.Sprintf(format, args...)})
	}
	env, err := newEnv()
	if err != nil {
		add("/spec", "%v", err)
		return nil, ps
	}
	c := &compiled{max: 1, suspend: spec["suspend"] == true}
	src, hasSource := spec["source"].(string)
	system := spec["system"] == true
	switch {
	case hasSource && system:
		add("/spec/source", "a Trigger reads a Source or the events of the kernel: set source or system: true, not both")
	case system:
		c.source = "system"
	case hasSource:
		_, name, _ := strings.Cut(src, "/")
		c.source = name
	default:
		add("/spec/source", "a Trigger reads a Source or the events of the kernel: set source, such as source/nightly, or system: true")
	}
	if _, ok := spec["batch"]; ok {
		add("/spec/batch", "batch is not supported yet")
	}
	if s, ok := spec["when"].(string); ok {
		c.when = compileExpr(env, s, "/spec/when", fc, add)
	}
	if th, ok := spec["throttle"].(map[string]any); ok {
		per, _ := th["per"].(string)
		c.per = compileExpr(env, per, "/spec/throttle/per", fc, add)
		c.window = duration(th["window"], "/spec/throttle/window", add)
		if n, ok := th["max"].(json.Number); ok {
			if v, err := n.Int64(); err == nil && v > 0 && v <= math.MaxInt32 {
				c.max = int(v)
			}
		}
	}
	if _, ok := spec["debounce"]; ok {
		c.debounce = duration(spec["debounce"], "/spec/debounce", add)
	}
	runs, _ := spec["run"].([]any)
	for i, r := range runs {
		m, _ := r.(map[string]any)
		rs := runSpec{}
		rs.target, _ = m["target"].(string)
		rs.action, _ = m["action"].(string)
		at := "/spec/run/" + strconv.Itoa(i) + "/with"
		rs.with = compileWith(env, m["with"], at, fc, add)
		c.runs = append(c.runs, rs)
	}
	return c, ps
}

// duration reads v as a duration greater than zero.
func duration(v any, field string, add func(field, format string, args ...any)) time.Duration {
	s, _ := v.(string)
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		add(field, "%q is not a duration such as 30s or 10m", s)
		return 0
	}
	return d
}

// compileWith compiles the template strings within v, the with of a run.
func compileWith(env *cel.Env, v any, ptr string, fc *fieldCheck, add func(field, format string, args ...any)) any {
	switch x := v.(type) {
	case string:
		if !template.Is(x) {
			return x
		}
		parts, err := template.Split(x)
		if err != nil {
			add(ptr, "%v", err)
			return x
		}
		t := &tmpl{}
		for _, p := range parts {
			tp := tmplPart{text: p.Text}
			if p.Expr {
				if tp.prg = compileExpr(env, p.Text, ptr, fc, add); tp.prg == nil {
					return x
				}
			}
			t.parts = append(t.parts, tp)
		}
		return t
	case map[string]any:
		out := make(map[string]any, len(x))
		for _, k := range slices.Sorted(maps.Keys(x)) {
			out[k] = compileWith(env, x[k], string(jsontext.Pointer(ptr).AppendToken(k)), fc, add)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = compileWith(env, e, ptr+"/"+strconv.Itoa(i), fc, add)
		}
		return out
	}
	return v
}

// compileExpr compiles src in env and checks the fields of event it reads.
// It returns nil after adding a problem at field.
func compileExpr(env *cel.Env, src, field string, fc *fieldCheck, add func(field, format string, args ...any)) cel.Program {
	ast, iss := env.Compile(src)
	if iss.Err() != nil {
		add(field, "%s: %v", src, iss.Err())
		return nil
	}
	if fc != nil {
		if msg := fc.check(ast.NativeRep().Expr()); msg != "" {
			add(field, "%s: %s", src, msg)
			return nil
		}
	}
	prg, err := env.Program(ast, cel.CostLimit(costLimit))
	if err != nil {
		add(field, "%s: %v", src, err)
		return nil
	}
	return prg
}

// check returns what is wrong with the fields of event that e reads, or
// "". A field that has() tests may be missing.
func (fc *fieldCheck) check(e celast.Expr) string {
	var msg string
	celast.PreOrderVisit(e, celast.NewExprVisitor(func(e celast.Expr) {
		if msg != "" || e.Kind() != celast.SelectKind {
			return
		}
		path, ok := selectPath(e)
		if !ok {
			return
		}
		if e.AsSelect().IsTestOnly() {
			path = path[:len(path)-1]
		}
		msg = fc.checkPath(path)
	}))
	return msg
}

// selectPath returns the fields that e, a chain of selects on event,
// reads, such as [data path] for event.data.path.
func selectPath(e celast.Expr) ([]string, bool) {
	var path []string
	for e.Kind() == celast.SelectKind {
		path = append(path, e.AsSelect().FieldName())
		e = e.AsSelect().Operand()
	}
	if e.Kind() != celast.IdentKind || e.AsIdent() != "event" {
		return nil, false
	}
	slices.Reverse(path)
	return path, true
}

func (fc *fieldCheck) checkPath(path []string) string {
	if len(path) == 0 {
		return ""
	}
	if !slices.Contains(attributes, path[0]) {
		return fmt.Sprintf("an event has no attribute %s; it has %s", path[0], strings.Join(attributes, ", "))
	}
	if path[0] != "data" || len(path) < 2 || !fc.known {
		return ""
	}
	if len(fc.events) == 0 {
		return "the events of the source declare no data, so event.data has no field " + path[1]
	}
	for _, ev := range fc.events {
		if hasPath(ev.Schema, path[1:]) {
			return ""
		}
	}
	types := make([]string, len(fc.events))
	for i, ev := range fc.events {
		types[i] = ev.Type
	}
	return fmt.Sprintf("no event of the source has data.%s (%s)", strings.Join(path[1:], "."), strings.Join(types, ", "))
}

// hasPath reports whether the JSON Schema s may have a value at path. A
// schema that names no properties, or allows others, may have any.
func hasPath(s map[string]any, path []string) bool {
	for _, f := range path {
		props, ok := s["properties"].(map[string]any)
		if !ok {
			return true
		}
		next, ok := props[f].(map[string]any)
		if !ok {
			ap, set := s["additionalProperties"]
			return set && ap != false
		}
		s = next
	}
	return true
}

// matches reports whether ev is one of the events the Trigger runs for.
func (c *compiled) matches(ev map[string]any) (bool, error) {
	if c.when == nil {
		return true, nil
	}
	v, err := eval(c.when, ev)
	if err != nil {
		return false, err
	}
	b, ok := v.(bool)
	if !ok {
		return false, fmt.Errorf("when gives %T, not a bool", v)
	}
	return b, nil
}

// key returns the throttle key of ev.
func (c *compiled) key(ev map[string]any) (string, error) {
	v, err := eval(c.per, ev)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(v)
	return string(b), err
}

// inputs returns the with of r for ev, its templates evaluated.
func inputs(r runSpec, ev map[string]any) (map[string]any, error) {
	v, err := fill(r.with, ev)
	if err != nil {
		return nil, err
	}
	m, _ := v.(map[string]any)
	return m, nil
}

func fill(v any, ev map[string]any) (any, error) {
	switch x := v.(type) {
	case *tmpl:
		return x.eval(ev)
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			f, err := fill(e, ev)
			if err != nil {
				return nil, err
			}
			out[k] = f
		}
		return out, nil
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			f, err := fill(e, ev)
			if err != nil {
				return nil, err
			}
			out[i] = f
		}
		return out, nil
	}
	return v, nil
}

// eval gives the value of the template for ev: the value of its one
// expression, of any type, or the text with each expression in it.
func (t *tmpl) eval(ev map[string]any) (any, error) {
	if len(t.parts) == 1 && t.parts[0].prg != nil {
		return eval(t.parts[0].prg, ev)
	}
	var b strings.Builder
	for _, p := range t.parts {
		if p.prg == nil {
			b.WriteString(p.text)
			continue
		}
		v, err := eval(p.prg, ev)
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

// eval runs prg on ev and returns its value as JSON gives it.
func eval(prg cel.Program, ev map[string]any) (any, error) {
	out, _, err := prg.Eval(map[string]any{"event": celValue(ev)})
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
