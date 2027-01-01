package expr

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"cel.dev/cel-go/cel"
	celast "cel.dev/cel-go/common/ast"
	"cel.dev/cel-go/common/operators"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/interpreter"

	"github.com/up1x/up1x/internal/celtext"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/similar"

	// Time zones such as Asia/Makassar resolve the same on every system.
	_ "time/tzdata"
)

// CostLimit bounds the cost of evaluating one expression, in the units of
// the CEL cost model: roughly one per operation, and one per element that a
// function such as size or a macro such as all visits.
const CostLimit = 1_000_000

// ErrCostLimit reports an expression whose evaluation went over CostLimit.
var ErrCostLimit = errors.New("expression is too costly: it went over the cost limit")

// IsNoSuchKey reports whether err, from Eval, is that of an expression
// that reads a key of a map that the map does not have.
func IsNoSuchKey(err error) bool {
	// shortcut: cel-go does not export its error of a missing key, so its
	// message is matched; use the type once cel-go exports it.
	return err != nil && strings.HasPrefix(err.Error(), "no such key: ")
}

// Options configure an environment.
type Options struct {
	// Now returns the time that now() gives. It is time.Now when nil.
	Now func() time.Time
}

// Env is what the expressions of one context may use: their variables,
// each with its type, and whether they may call now().
type Env struct {
	opts Options
	vars []Var
	now  bool
}

// Var is a variable of an environment.
type Var struct {
	name string
	typ  func(p *provider) *types.Type
	// refs resolves the keys of refs, the one variable whose type depends
	// on the expression.
	refs RefTypes
	// keyed marks a variable whose keys are names, which may have dashes, and are
	// written as literals: refs and steps.
	keyed bool
}

// RefTypes returns the schema of the status.outputs of the object that the
// key of refs names, such as "service/db", or nil when its kind types
// none. An error says why the key names no object.
type RefTypes func(key string) (*schema.Schema, error)

// New returns an environment with the variables vars. With now, its
// expressions may call now().
func New(opts Options, now bool, vars ...Var) *Env {
	return &Env{opts: opts, vars: vars, now: now}
}

// Policy returns the environment of the when of a Policy: action,
// object, run, principal, project and now(). The spec and status.outputs
// of object follow spec and outputs, which may be nil.
func Policy(opts Options, spec, outputs *schema.Schema) *Env {
	return New(opts, true, Action(), Object("object", spec, outputs), Run(), Principal(), Project())
}

// Role returns the environment of the when of a Role: object, oldObject,
// principal, project and now().
func Role(opts Options, spec, outputs *schema.Schema) *Env {
	return New(opts, true, Object("object", spec, outputs), Object("oldObject", spec, outputs), Principal(), Project())
}

// Spec returns the environment of the ${...} in the spec of an object: refs
// and project.
func Spec(opts Options, refs RefTypes) *Env {
	return New(opts, false, Refs(refs), Project())
}

// TraitsWhen returns the environment of the when of a traitsWhen: self, the
// object with the effective spec that spec describes.
func TraitsWhen(opts Options, spec *schema.Schema) *Env {
	return New(opts, false, Self(spec))
}

// Map returns the environment of the map of a kind that implements an
// Interface: self, the object with its status.
func Map(opts Options, spec, outputs *schema.Schema) *Env {
	return New(opts, false, SelfWithStatus(spec, outputs))
}

// Action is the variable action of a Policy: the Action of the Run with its
// effective traits.
func Action() Var {
	return Var{name: "action", typ: (*provider).action}
}

// Run is the variable run of a Policy.
func Run() Var {
	return Var{name: "run", typ: (*provider).run}
}

// Principal is the variable principal: the principal on whose behalf the
// Run or the write is made.
func Principal() Var {
	return Var{name: "principal", typ: (*provider).principal}
}

// Project is the variable project: the name, time zone and profile of the
// Project.
func Project() Var {
	return Var{name: "project", typ: (*provider).project}
}

// Object is the variable name, an object with its effective spec and its
// status, whose spec and status.outputs spec and outputs describe.
func Object(name string, spec, outputs *schema.Schema) Var {
	return Var{name: name, typ: func(p *provider) *types.Type {
		return p.object("up1x."+name, spec, outputs, true, true)
	}}
}

// Self is the variable self: the object with its effective spec, which spec
// describes, with the path of each file and folder, as those are read later, and without its
// status. Its metadata has its name and UID only: what self gives follows from the spec, and never from labels or
// annotations, which writes through the API may add.
func Self(spec *schema.Schema) Var {
	return Var{name: "self", typ: func(p *provider) *types.Type {
		return p.object("up1x.self", spec, nil, false, false)
	}}
}

// SelfWithDir is the variable self of a step: Self, with each file and folder of the spec as
// the effective spec holds it, and dir, the path of the folder that up1x keeps for the object.
func SelfWithDir(spec *schema.Schema) Var {
	self := Self(spec)
	return Var{name: self.name, typ: func(p *provider) *types.Type {
		p.files = true
		t := self.typ(p)
		p.fields(t)["dir"] = types.StringType
		return t
	}}
}

// SelfWithStatus is the variable self with the status of the object, whose
// status.outputs outputs describes. Its metadata has its name and UID only,
// as with Self.
func SelfWithStatus(spec, outputs *schema.Schema) Var {
	return Var{name: "self", typ: func(p *provider) *types.Type {
		return p.object("up1x.self", spec, outputs, true, false)
	}}
}

// Child is the variable named after the id of a child of a Composition: the
// child as another object refers to it, whose status.outputs outputs
// describes. With conditions, its status has its conditions too.
func Child(id string, outputs *schema.Schema, conditions bool) Var {
	return Var{name: id, typ: func(p *provider) *types.Type {
		return p.ref("up1x.child."+id, outputs, conditions)
	}}
}

// Inputs is the variable inputs: the inputs of a Run, which s describes.
func Inputs(s *schema.Schema) Var {
	return Var{name: "inputs", typ: func(p *provider) *types.Type {
		return p.schemaType("up1x.inputs", s)
	}}
}

// Step is what Steps knows of a step.
type Step struct {
	// Outputs describes the outputs of the Run of the step. Without it, they may be
	// anything.
	Outputs *schema.Schema
	// Typed describes the outputs whose type the step chooses itself, nil for one that
	// may be anything, and Lacks says why the step gives no such output.
	Typed map[string]*schema.Schema
	Lacks map[string]string
}

// Steps is the variable steps of an action with steps: for the name of each of steps,
// those that ran before, its phase and its outputs. later are the names of those that
// did not.
func Steps(steps map[string]Step, later ...string) Var {
	return Var{name: "steps", keyed: true, typ: func(p *provider) *types.Type {
		const name = "up1x.steps"
		fields := map[string]*types.Type{}
		for _, id := range sortedKeys(steps) {
			fields[id] = p.step(name+"."+id, steps[id])
		}
		for _, id := range later {
			p.lacks[name+"."+id] = "the step " + id + " runs later, and a step reads only those before it"
		}
		return p.declare(name, fields)
	}}
}

// step returns the type of what steps gives of s, named after prefix.
func (p *provider) step(prefix string, s Step) *types.Type {
	outputs := p.schemaType(prefix+".outputs", s.Outputs)
	if fields := p.fields(outputs); fields != nil {
		for _, name := range sortedKeys(s.Typed) {
			fields[name] = types.DynType
			if t := s.Typed[name]; t != nil {
				fields[name] = p.typeOf(prefix+".typed."+name, t.Root())
			}
		}
		for name, why := range s.Lacks {
			delete(fields, name)
			p.lacks[outputs.TypeName()+"."+name] = why
		}
	}
	return p.declare(prefix, map[string]*types.Type{"phase": types.StringType, "outputs": outputs})
}

// Refs is the variable refs: the objects that the expression refers to,
// each by its key, as resolve gives their types.
func Refs(resolve RefTypes) Var {
	return Var{name: "refs", refs: resolve, keyed: true}
}

// parseEnv parses expressions. It declares nothing, so it only parses.
var parseEnv = sync.OnceValues(func() (*cel.Env, error) {
	return cel.NewEnv(cel.OptionalTypes(), cel.EnableIdentifierEscapeSyntax())
})

// baseEnv is what the environments of all expressions have, made once, as the
// functions on text take longer than the rest of an environment.
var baseEnv = sync.OnceValues(func() (*cel.Env, error) {
	return cel.NewEnv(
		cel.OptionalTypes(),
		cel.EnableIdentifierEscapeSyntax(),
		cel.CrossTypeNumericComparisons(true),
		cel.DefaultUTCTimeZone(true),
		celtext.Functions(CostLimit),
	)
})

// CompileError lists what is wrong with an expression.
type CompileError struct {
	Messages []string
}

// Error implements the error interface.
func (e *CompileError) Error() string {
	return strings.Join(e.Messages, "; ")
}

// Compile parses and checks the expression src: it must use only the
// variables of the environment, as their types allow.
func (e *Env) Compile(src string) (*Program, error) {
	for _, v := range e.vars {
		if v.keyed {
			src = rewriteKeys(src, v.name)
		}
	}
	pe, err := parseEnv()
	if err != nil {
		return nil, err
	}
	ast, iss := pe.Parse(src)
	if iss.Err() != nil {
		return nil, issuesError(iss)
	}
	p, err := newProvider()
	if err != nil {
		return nil, err
	}
	prg := &Program{p: p, vars: map[string]*types.Type{}}
	opts := []cel.EnvOption{cel.CustomTypeProvider(p), cel.EagerlyValidateDeclarations(true)}
	for _, v := range e.vars {
		var t *types.Type
		var keys []string
		if v.keyed {
			if keys, err = selectKeys(ast.NativeRep(), v.name); err != nil {
				return nil, err
			}
		}
		if v.refs != nil {
			if t, err = prg.refsType(keys, v.refs); err != nil {
				return nil, err
			}
		} else {
			t = v.typ(p)
		}
		prg.vars[v.name] = t
		opts = append(opts, cel.Variable(v.name, t))
	}
	if e.now {
		opts = append(opts, nowFunction(e.opts.Now))
	}
	base, err := baseEnv()
	if err != nil {
		return nil, err
	}
	env, err := base.Extend(opts...)
	if err != nil {
		return nil, fmt.Errorf("environment: %w", err)
	}
	checked, iss := env.Check(ast)
	if iss.Err() != nil {
		var msgs []string
		for _, e := range iss.Errors() {
			msgs = append(msgs, e.Message+prg.fieldHint(ast.NativeRep(), e.ExprID))
		}
		return nil, &CompileError{Messages: msgs}
	}
	prg.ast = checked.NativeRep()
	prg.out = checked.OutputType()
	prg.uses = usedVars(prg.ast.Expr(), prg.vars)
	prg.prg, err = env.Program(checked, cel.EvalOptions(cel.OptPartialEval), cel.CostLimit(CostLimit))
	if err != nil {
		return nil, fmt.Errorf("program: %w", err)
	}
	return prg, nil
}

func issuesError(iss *cel.Issues) error {
	var msgs []string
	for _, e := range iss.Errors() {
		msgs = append(msgs, e.Message)
	}
	return &CompileError{Messages: msgs}
}

func nowFunction(now func() time.Time) cel.EnvOption {
	if now == nil {
		now = time.Now
	}
	return cel.Function("now", cel.Overload("now", nil, cel.TimestampType,
		cel.FunctionBinding(func(...ref.Val) ref.Val {
			return types.Timestamp{Time: now()}
		})))
}

// selectKeys returns the keys of the variable name that the expression uses, sorted. It
// makes every <name>[<key>] a select of a field, since an index of an object type does
// not check. The variable may only be indexed with a string literal, so that what an
// expression reads is known before it runs.
func selectKeys(ast *celast.AST, name string) ([]string, error) {
	example := map[string]string{"refs": `refs["service/db"]`, "steps": `steps["build"]`}[name]
	var msgs []string
	keys := map[string]bool{}
	// read are the expressions of which a field is read.
	read := map[int64]bool{}
	use := func(e celast.Expr, key string) {
		keys[key] = true
		if name == "steps" && !read[e.ID()] {
			msgs = append(msgs, fmt.Sprintf("steps.%s is not read whole, only its outputs and its phase, such as steps.%s.phase", key, key))
		}
	}
	fac := celast.NewExprFactory()
	visit(ast.Expr(), nil, func(e celast.Expr, bound map[string]bool) bool {
		if bound[name] {
			return true
		}
		switch e.Kind() {
		case celast.IdentKind:
			if e.AsIdent() == name {
				msgs = append(msgs, fmt.Sprintf("%s is used only with a key, such as %s", name, example))
			}
		case celast.SelectKind:
			s := e.AsSelect()
			if isIdent(s.Operand(), name) {
				use(e, s.FieldName())
				return false
			}
			read[s.Operand().ID()] = true
		case celast.CallKind:
			c := e.AsCall()
			if c.FunctionName() == operators.OptSelect {
				read[c.Args()[0].ID()] = true
			}
			if (c.FunctionName() != operators.Index && c.FunctionName() != operators.OptIndex) || len(c.Args()) != 2 || !isIdent(c.Args()[0], name) {
				return true
			}
			key, ok := stringLiteral(c.Args()[1])
			if !ok || c.FunctionName() == operators.OptIndex {
				msgs = append(msgs, fmt.Sprintf("the key of %s is a string literal, such as %s", name, example))
				return false
			}
			use(e, key)
			e.SetKindCase(fac.NewSelect(e.ID(), c.Args()[0], key))
			return false
		default:
		}
		return true
	})
	if len(msgs) > 0 {
		return nil, &CompileError{Messages: slices.Compact(msgs)}
	}
	return sortedKeys(keys), nil
}

// refsType returns the type of refs for an expression that uses keys: an object type
// with one field for each.
func (p *Program) refsType(keys []string, resolve RefTypes) (*types.Type, error) {
	var msgs []string
	fields := map[string]*types.Type{}
	for _, k := range keys {
		outputs, err := resolve(k)
		if err != nil {
			msgs = append(msgs, fmt.Sprintf("refs[%q]: %v", k, err))
			continue
		}
		fields[k] = p.p.ref("up1x.refs."+k, outputs, false)
		p.refs = append(p.refs, k)
	}
	if len(msgs) > 0 {
		return nil, &CompileError{Messages: msgs}
	}
	return p.p.declare("up1x.refs", fields), nil
}

// fieldHint returns what the error about the expression id ends with when that reads a
// field that an object does not have: why it does not, or the fields that it has.
func (p *Program) fieldHint(ast *celast.AST, id int64) string {
	hint := ""
	visit(ast.Expr(), nil, func(e celast.Expr, bound map[string]bool) bool {
		if e.ID() != id || e.Kind() != celast.SelectKind {
			return true
		}
		at := pathOf(e.AsSelect().Operand())
		if at == nil || bound[at[0]] {
			return false
		}
		t := p.vars[at[0]]
		for _, name := range at[1:] {
			t = p.p.fields(t)[name]
		}
		fields, field := sortedKeys(p.p.fields(t)), e.AsSelect().FieldName()
		switch {
		case p.p.fields(t) == nil || slices.Contains(fields, field):
		case p.p.lacks[t.TypeName()+"."+field] != "":
			hint = "; " + p.p.lacks[t.TypeName()+"."+field]
		case len(fields) == 0:
			hint = "; there is none here"
		default:
			if hint = similar.Suggest(field, fields); hint == "" {
				hint = "; there is " + strings.Join(fields, ", ")
			}
		}
		return false
	})
	return hint
}

// visit calls f for e and, while f returns true, for each expression in
// it. bound holds the names that the comprehensions around the expression
// bind, which hide the variables of the environment with the same names.
func visit(e celast.Expr, bound map[string]bool, f func(e celast.Expr, bound map[string]bool) bool) {
	if !f(e, bound) {
		return
	}
	switch e.Kind() {
	case celast.SelectKind:
		visit(e.AsSelect().Operand(), bound, f)
	case celast.CallKind:
		c := e.AsCall()
		if c.IsMemberFunction() {
			visit(c.Target(), bound, f)
		}
		for _, a := range c.Args() {
			visit(a, bound, f)
		}
	case celast.ComprehensionKind:
		c := e.AsComprehension()
		visit(c.IterRange(), bound, f)
		visit(c.AccuInit(), bound, f)
		inner := binding(bound, c.IterVar(), c.IterVar2(), c.AccuVar())
		visit(c.LoopCondition(), inner, f)
		visit(c.LoopStep(), inner, f)
		visit(c.Result(), binding(bound, c.AccuVar()), f)
	case celast.ListKind:
		for _, x := range e.AsList().Elements() {
			visit(x, bound, f)
		}
	case celast.MapKind:
		for _, entry := range e.AsMap().Entries() {
			m := entry.AsMapEntry()
			visit(m.Key(), bound, f)
			visit(m.Value(), bound, f)
		}
	case celast.StructKind:
		for _, field := range e.AsStruct().Fields() {
			visit(field.AsStructField().Value(), bound, f)
		}
	default:
		// An identifier or a literal has no expressions in it.
	}
}

// binding returns bound with names added.
func binding(bound map[string]bool, names ...string) map[string]bool {
	out := make(map[string]bool, len(bound)+len(names))
	for k := range bound {
		out[k] = true
	}
	for _, n := range names {
		if n != "" {
			out[n] = true
		}
	}
	return out
}

func isIdent(e celast.Expr, name string) bool {
	return e.Kind() == celast.IdentKind && e.AsIdent() == name
}

func stringLiteral(e celast.Expr) (string, bool) {
	if e.Kind() != celast.LiteralKind {
		return "", false
	}
	s, ok := e.AsLiteral().(types.String)
	return string(s), ok
}

// usedVars returns the variables of vars that e uses, sorted.
func usedVars(e celast.Expr, vars map[string]*types.Type) []string {
	seen := map[string]bool{}
	visit(e, nil, func(x celast.Expr, bound map[string]bool) bool {
		if x.Kind() == celast.IdentKind && !bound[x.AsIdent()] {
			if _, ok := vars[x.AsIdent()]; ok {
				seen[x.AsIdent()] = true
			}
		}
		return true
	})
	return sortedKeys(seen)
}

// Program is an expression that has been compiled. It is safe for
// concurrent use.
type Program struct {
	prg  cel.Program
	ast  *celast.AST
	p    *provider
	vars map[string]*types.Type
	out  *types.Type
	uses []string
	refs []string
}

// Refs returns the keys of refs that the expression uses, sorted.
func (p *Program) Refs() []string {
	return slices.Clone(p.refs)
}

// Uses returns the variables that the expression uses, sorted.
func (p *Program) Uses() []string {
	return slices.Clone(p.uses)
}

// ReturnsBool reports whether the expression gives a bool, or a dyn value,
// whose type its caller checks when it runs.
func (p *Program) ReturnsBool() bool {
	return p.out.Kind() == types.BoolKind || p.out.Kind() == types.DynKind
}

// OutputType returns the CEL type of the value the expression gives, such
// as string, int or dyn.
func (p *Program) OutputType() string {
	return p.out.String()
}

// JSONType returns the JSON type of the values that the expression gives:
// boolean, string, integer, number, array, object or null. It is false for
// an expression that may give values of more than one JSON type, such as a
// dyn expression or one whose value may be null besides.
func (p *Program) JSONType() (string, bool) {
	if p.out.Kind() != types.NullTypeKind && p.out.IsAssignableType(types.NullType) {
		return "", false
	}
	switch p.out.Kind() {
	case types.BoolKind:
		return "boolean", true
	case types.StringKind:
		return "string", true
	case types.IntKind, types.UintKind:
		return "integer", true
	case types.DoubleKind:
		return "number", true
	case types.ListKind:
		return "array", true
	case types.MapKind, types.StructKind:
		return "object", true
	case types.NullTypeKind:
		return "null", true
	default:
		return "", false
	}
}

// schema returns a JSON Schema of the values that the expression gives, as far as its
// type tells. That of any value is empty.
func (p *Program) schema() map[string]any {
	s := p.p.schemaOf(p.out, nil)
	if p.givesSecret(p.ast.Expr()) {
		s[keywordSensitive] = true
	}
	return s
}

// givesSecret reports whether what e gives may be the reference to a Secret that a field
// holds, and not only a value made with it.
func (p *Program) givesSecret(e celast.Expr) bool {
	field := func(of celast.Expr, name string) bool {
		t := p.ast.GetType(of.ID())
		if t.Kind() == types.OpaqueKind && t.TypeName() == "optional_type" {
			t = t.Parameters()[0]
		}
		return p.p.secrets[t.TypeName()+"."+name]
	}
	switch e.Kind() {
	case celast.SelectKind:
		s := e.AsSelect()
		return !s.IsTestOnly() && field(s.Operand(), s.FieldName())
	case celast.CallKind:
		c := e.AsCall()
		args := c.Args()
		if c.IsMemberFunction() {
			args = append([]celast.Expr{c.Target()}, args...)
		}
		switch c.FunctionName() {
		case operators.OptSelect:
			name, ok := stringLiteral(args[1])
			return ok && field(args[0], name)
		case operators.Conditional:
			args = args[1:]
		case "or", "orValue", "value", "dyn", "optional.of", "optional.ofNonZeroValue":
		default:
			return false
		}
		return slices.ContainsFunc(args, p.givesSecret)
	default:
		return false
	}
}

// scalar reports whether the expression may give a string, a number or a
// bool, which text can hold.
func (p *Program) scalar() bool {
	switch p.out.Kind() {
	case types.StringKind, types.IntKind, types.UintKind, types.DoubleKind, types.BoolKind, types.DynKind, types.AnyKind:
		return true
	default:
		return false
	}
}

// Attribute names a value that is not known yet: a variable and the members
// under it, such as {"db", "status", "outputs"}.
type Attribute []string

// Eval evaluates the expression with vars, the values of its variables in
// the value model. The values under each of the attributes unknown are not
// known yet, and so is each value inside vars that stands for a value not
// known yet (see Unknown): an expression that needs one of them gives the value that
// stands for a value not known yet (see Unknown), and one that does not
// gives its value. An expression that goes over the cost limit gives an
// error that wraps ErrCostLimit.
func (p *Program) Eval(vars map[string]any, unknown ...Attribute) (any, error) {
	act, err := p.activation(vars, unknown)
	if err != nil {
		return nil, err
	}
	out, _, err := p.prg.Eval(act)
	if err != nil {
		if cancelled, ok := errors.AsType[interpreter.EvalCancelledError](err); ok && cancelled.Cause == interpreter.CostLimitExceeded {
			return nil, ErrCostLimit
		}
		return nil, err
	}
	if u, ok := out.(*types.Unknown); ok {
		return unknownValue(trails(u)), nil
	}
	return fromCEL(out)
}

func (p *Program) activation(vars map[string]any, unknown []Attribute) (cel.Activation, error) {
	native := make(map[string]any, len(vars))
	for name, v := range vars {
		t, ok := p.vars[name]
		if !ok {
			continue
		}
		n, err := p.p.native(v, t)
		if err != nil {
			return nil, fmt.Errorf("variable %s: %w", name, err)
		}
		native[name] = n
	}
	patterns := make([]*cel.AttributePatternType, 0, len(unknown))
	for _, a := range unknown {
		if len(a) == 0 {
			continue
		}
		pat := cel.AttributePattern(a[0])
		for _, q := range a[1:] {
			pat = pat.QualString(q)
		}
		patterns = append(patterns, pat)
	}
	for _, name := range sortedKeys(vars) {
		if _, ok := p.vars[name]; ok {
			markers(vars[name], name, nil, &patterns)
		}
	}
	return cel.PartialVars(native, patterns...)
}

// markers adds to patterns the attribute of each value inside v, the value
// of the variable name at the qualifiers path, that stands for a value not
// known yet, so that the value it stands for is not known either. A
// qualifier is a member name or an array index.
func markers(v any, name string, path []any, patterns *[]*cel.AttributePatternType) {
	if _, ok := Unknown(v); ok {
		pat := cel.AttributePattern(name)
		for _, q := range path {
			switch x := q.(type) {
			case string:
				pat = pat.QualString(x)
			case int64:
				pat = pat.QualInt(x)
			}
		}
		*patterns = append(*patterns, pat)
		return
	}
	switch val := v.(type) {
	case map[string]any:
		for _, k := range sortedKeys(val) {
			markers(val[k], name, append(slices.Clip(path), k), patterns)
		}
	case []any:
		for i, item := range val {
			markers(item, name, append(slices.Clip(path), int64(i)), patterns)
		}
	}
}

// trails returns the attributes that the unknown value u depends on.
func trails(u *types.Unknown) []string {
	var out []string
	for _, id := range u.IDs() {
		ts, _ := u.GetAttributeTrails(id)
		for _, t := range ts {
			out = append(out, t.String())
		}
	}
	return out
}
