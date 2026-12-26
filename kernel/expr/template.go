package expr

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/jcs"
)

// IsTemplate reports whether the string value s has to be read as a
// template: it has a ${...} expression or a $${ that stands for ${.
func IsTemplate(s string) bool {
	return strings.Contains(s, "${")
}

// shellName matches what in ${...} may be meant as a variable of a shell.
var shellName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Template is a string value with ${...} expressions in it, compiled.
type Template struct {
	parts []part
}

// part is literal text, or an expression when prg is set.
type part struct {
	text string
	prg  *Program
}

// CompileTemplate reads the string value s as a template and compiles its
// expressions in env:
//
//   - ${expr} is an expression; its end is found as the CEL lexer finds it,
//     so a } inside a string literal does not end it.
//   - $${ is the literal text ${.
//
// A value that is one expression and nothing else gives the value of the
// expression, of any type. An expression inside other text must give a
// string, a number or a bool, which the text then holds.
func CompileTemplate(env *Env, s string) (*Template, error) {
	parts, err := splitTemplate(s)
	if err != nil {
		return nil, err
	}
	t := &Template{parts: parts}
	whole := len(parts) == 1
	var msgs []string
	for i := range t.parts {
		pt := &t.parts[i]
		if pt.prg == nil {
			continue
		}
		prg, err := env.Compile(pt.text)
		if err != nil {
			text := fmt.Sprintf("${%s}: %v", pt.text, err)
			if shellName.MatchString(pt.text) {
				text += fmt.Sprintf("; for the variable %s of a shell, write $${%s}", pt.text, pt.text)
			}
			msgs = append(msgs, text)
			continue
		}
		if !whole && !prg.scalar() {
			msgs = append(msgs, fmt.Sprintf("${%s} gives %s, but inside other text an expression must give a string, a number or a bool", pt.text, prg.out.String()))
			continue
		}
		pt.prg = prg
	}
	if len(msgs) > 0 {
		return nil, &CompileError{Messages: msgs}
	}
	return t, nil
}

// splitTemplate splits s into literal text and expressions. An expression
// part has a placeholder program until it is compiled.
func splitTemplate(s string) ([]part, error) {
	var parts []part
	var lit strings.Builder
	for i := 0; i < len(s); {
		switch {
		case strings.HasPrefix(s[i:], "$${"):
			lit.WriteString("${")
			i += 3
		case strings.HasPrefix(s[i:], "${"):
			end, ok := exprEnd(s, i+2)
			if !ok {
				return nil, fmt.Errorf("the ${ at offset %d is never closed with }", i)
			}
			src := s[i+2 : end]
			if strings.TrimSpace(src) == "" {
				return nil, fmt.Errorf("the ${} at offset %d is empty", i)
			}
			if lit.Len() > 0 {
				parts = append(parts, part{text: lit.String()})
				lit.Reset()
			}
			parts = append(parts, part{text: src, prg: &Program{}})
			i = end + 1
		default:
			lit.WriteByte(s[i])
			i++
		}
	}
	if lit.Len() > 0 || len(parts) == 0 {
		parts = append(parts, part{text: lit.String()})
	}
	return parts, nil
}

// Refs returns the keys of refs that the expressions of the template use,
// sorted.
func (t *Template) Refs() []string {
	var out []string
	for _, pt := range t.parts {
		if pt.prg != nil {
			out = append(out, pt.prg.refs...)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Uses returns the variables that the expressions of the template use,
// sorted.
func (t *Template) Uses() []string {
	var out []string
	for _, pt := range t.parts {
		if pt.prg != nil {
			out = append(out, pt.prg.uses...)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Eval evaluates the template with vars, as Program.Eval does. When an
// expression inside other text gives a value that is not known yet, the
// whole string is not known yet.
func (t *Template) Eval(vars map[string]any, unknown ...Attribute) (any, error) {
	if len(t.parts) == 1 {
		pt := t.parts[0]
		if pt.prg == nil {
			return pt.text, nil
		}
		return pt.prg.Eval(vars, unknown...)
	}
	var b strings.Builder
	var unknownAttrs []string
	for _, pt := range t.parts {
		if pt.prg == nil {
			b.WriteString(pt.text)
			continue
		}
		v, err := pt.prg.Eval(vars, unknown...)
		if err != nil {
			return nil, fmt.Errorf("${%s}: %w", pt.text, err)
		}
		if attrs, ok := Unknown(v); ok {
			unknownAttrs = append(unknownAttrs, attrs...)
			continue
		}
		text, err := textOf(v)
		if err != nil {
			return nil, fmt.Errorf("${%s}: %w", pt.text, err)
		}
		b.WriteString(text)
	}
	if unknownAttrs != nil {
		return unknownValue(unknownAttrs), nil
	}
	return b.String(), nil
}

// textOf returns the text of a string, a number or a bool inside other
// text. A number has its canonical JSON form.
func textOf(v any) (string, error) {
	switch x := v.(type) {
	case string:
		return x, nil
	case bool:
		if x {
			return "true", nil
		}
		return "false", nil
	case nil:
		return "", errors.New("gives null, which text cannot hold")
	case map[string]any, []any:
		return "", fmt.Errorf("gives a %s, which text cannot hold", kindName(v))
	}
	b, err := jcs.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func kindName(v any) string {
	if _, ok := v.([]any); ok {
		return "list"
	}
	return "map"
}
