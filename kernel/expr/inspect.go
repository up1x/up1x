package expr

import (
	"slices"
	"strings"

	celast "cel.dev/cel-go/common/ast"
	"cel.dev/cel-go/common/operators"
	"cel.dev/cel-go/common/types"
)

// zoned are the functions of a timestamp that read it in UTC unless they
// are given a time zone, and whose answer depends on the zone.
var zoned = []string{"getFullYear", "getMonth", "getDate", "getDayOfMonth", "getDayOfWeek", "getDayOfYear", "getHours", "getMinutes"}

// WithoutZone returns the functions that the expression calls on a
// timestamp without a time zone, such as getHours, sorted.
func (p *Program) WithoutZone() []string {
	var out []string
	visit(p.ast.Expr(), nil, func(e celast.Expr, _ map[string]bool) bool {
		if e.Kind() != celast.CallKind {
			return true
		}
		c := e.AsCall()
		if c.IsMemberFunction() && len(c.Args()) == 0 && slices.Contains(zoned, c.FunctionName()) &&
			p.ast.GetType(c.Target().ID()).Kind() != types.DurationKind {
			out = append(out, c.FunctionName())
		}
		return true
	})
	slices.Sort(out)
	return slices.Compact(out)
}

// UnguardedKeys returns the keys of maps that the expression reads although
// the map may not have them, which is an error when it runs, each written as
// its path, such as object.metadata.labels.env, sorted. A key that the
// expression also tests with has() or in, reads as an optional, or takes
// from a macro over the map itself is guarded.
//
// shortcut: a test anywhere in the expression guards the key everywhere in
// it; follow && and || when a test in the wrong place goes unseen too often.
func (p *Program) UnguardedKeys() []string {
	guarded, read := map[string]bool{}, map[string]bool{}
	guard := func(m celast.Expr, key string) {
		if at := pathOf(m); at != nil {
			guarded[strings.Join(append(at, key), ".")] = true
		}
	}
	visit(p.ast.Expr(), nil, func(e celast.Expr, _ map[string]bool) bool {
		switch e.Kind() {
		case celast.SelectKind:
			s := e.AsSelect()
			switch {
			case s.IsTestOnly():
				guard(s.Operand(), s.FieldName())
			case p.mayLackKey(s.Operand()):
				read[text(e)] = true
			}
		case celast.CallKind:
			c := e.AsCall()
			if len(c.Args()) != 2 {
				return true
			}
			switch a := c.Args(); c.FunctionName() {
			case operators.In:
				if key, ok := keyOf(a[0]); ok {
					guard(a[1], key)
				}
			case operators.Index:
				if p.mayLackKey(a[0]) && p.ast.GetType(a[1].ID()).Kind() != types.IntKind {
					read[text(e)] = true
				}
			}
		case celast.ComprehensionKind:
			c := e.AsComprehension()
			guard(c.IterRange(), "["+c.IterVar()+"]")
		default:
		}
		return true
	})
	var out []string
	for _, k := range sortedKeys(read) {
		if !guarded[k] {
			out = append(out, k)
		}
	}
	return out
}

// mayLackKey reports whether e gives a map, or a value of any type, rather
// than an object whose members are declared.
func (p *Program) mayLackKey(e celast.Expr) bool {
	k := p.ast.GetType(e.ID()).Kind()
	return k == types.MapKind || k == types.DynKind
}

// Reads reports whether the expression reads the member of a variable that
// path names, such as object, metadata, labels, or anything under it.
func (p *Program) Reads(path ...string) bool {
	found := false
	visit(p.ast.Expr(), nil, func(e celast.Expr, bound map[string]bool) bool {
		at := pathOf(e)
		if len(at) >= len(path) && !bound[at[0]] && slices.Equal(at[:len(path)], path) {
			found = true
		}
		return true
	})
	return found
}

// pathOf returns the name e starts at and the keys it reads from there, or
// nil when e is anything else. A key that a variable holds is written
// [<variable>].
func pathOf(e celast.Expr) []string {
	switch e.Kind() {
	case celast.IdentKind:
		return []string{e.AsIdent()}
	case celast.SelectKind:
		if at := pathOf(e.AsSelect().Operand()); at != nil {
			return append(at, e.AsSelect().FieldName())
		}
	case celast.CallKind:
		c := e.AsCall()
		if (c.FunctionName() != operators.Index && c.FunctionName() != operators.OptIndex && c.FunctionName() != operators.OptSelect) || len(c.Args()) != 2 {
			return nil
		}
		at := pathOf(c.Args()[0])
		if key, ok := keyOf(c.Args()[1]); ok && at != nil {
			return append(at, key)
		}
	default:
	}
	return nil
}

func keyOf(e celast.Expr) (string, bool) {
	if e.Kind() == celast.IdentKind {
		return "[" + e.AsIdent() + "]", true
	}
	return stringLiteral(e)
}

// text returns how a message names what e reads.
func text(e celast.Expr) string {
	if at := pathOf(e); at != nil {
		return strings.Join(at, ".")
	}
	if e.Kind() == celast.SelectKind {
		return "(...)." + e.AsSelect().FieldName()
	}
	return "(...)[...]"
}

// Expressions returns the source of each ${...} in the string value s, or
// none when s does not read as a template.
func Expressions(s string) []string {
	parts, err := splitTemplate(s)
	if err != nil {
		return nil
	}
	var out []string
	for _, pt := range parts {
		if pt.prg != nil {
			out = append(out, pt.text)
		}
	}
	return out
}

// TemplateUses reports whether an expression of the string value s uses the
// variable name.
func TemplateUses(s, name string) bool {
	return slices.ContainsFunc(Expressions(s), func(src string) bool {
		env, err := parseEnv()
		if err != nil {
			return false
		}
		ast, iss := env.Parse(src)
		return iss.Err() == nil && len(usedVars(ast.NativeRep().Expr(), map[string]*types.Type{name: nil})) > 0
	})
}
