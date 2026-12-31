package expr_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/schema"
)

// stepsEnv knows the step cek-ukuran, which gives exitCode and an integer value.
func stepsEnv(t *testing.T) *expr.Env {
	t.Helper()
	step := expr.Step{
		Outputs: compileSchema(t, `{"type": "object", "properties": {"exitCode": {"type": "integer"}, "value": {}, "raw": {}, "path": {}}}`),
		Typed:   map[string]*schema.Schema{"value": compileSchema(t, `{"type": "integer"}`), "raw": nil},
		Lacks:   map[string]string{"path": "write its type"},
	}
	return expr.New(expr.Options{}, false, expr.Steps(map[string]expr.Step{"cek-ukuran": step, "any": {}}, "late"),
		expr.SelfWithDir(compileSchema(t, `{"type": "object", "properties": {"folder": {"type": "string"}}}`)))
}

func TestStepsAreReadByNamesWithDashes(t *testing.T) {
	t.Parallel()
	env := stepsEnv(t)
	vars := map[string]any{"steps": map[string]any{"cek-ukuran": map[string]any{"phase": "Succeeded", "outputs": map[string]any{"exitCode": json.Number("0"), "value": json.Number("41")}}}}
	for _, src := range []string{`steps.cek-ukuran.outputs.value + 1`, `steps["cek-ukuran"].outputs.value + 1`, `has(steps.cek-ukuran.outputs.raw) ? 0 : 42`, `steps.cek-ukuran.outputs.?raw.orValue(42)`} {
		if got := mustEval(t, mustCompile(t, env, src), vars); got != json.Number("42") {
			t.Errorf("%s = %v, want 42", src, got)
		}
	}
	// The outputs of a step that has not run are not known.
	p := mustCompile(t, env, `steps.cek-ukuran.phase + " " + string(steps.cek-ukuran.outputs.value)`)
	if _, unknown := expr.Unknown(mustEval(t, p, vars, expr.Attribute{"steps", "cek-ukuran", "outputs"})); !unknown {
		t.Error("an expression over the outputs of a step that has not run is known")
	}
}

func TestWhatAStepDoesNotGiveIsExplained(t *testing.T) {
	t.Parallel()
	env := stepsEnv(t)
	for src, want := range map[string]string{
		`steps.cek-ukurn.phase`:                "undefined field 'cek-ukurn'; did you mean \"cek-ukuran\"?",
		`steps.x.phase`:                        "undefined field 'x'; there is any, cek-ukuran",
		`steps.late.phase`:                     "undefined field 'late'; the step late runs later",
		`steps.cek-ukuran.outputs.path`:        "undefined field 'path'; write its type",
		`steps.cek-ukuran.status`:              "undefined field 'status'; there is outputs, phase",
		`steps.cek-ukuran.outputs.value + "x"`: "no matching overload",
		`self.dirr`:                            "undefined field 'dirr'; did you mean \"dir\"?",
		`self.spec.dir`:                        "undefined field 'dir'; there is folder",
		`steps`:                                `steps is used only with a key, such as steps["build"]`,
		`steps[self.dir].phase`:                `the key of steps is a string literal`,
	} {
		if _, err := env.Compile(src); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Compile(%s): %v, want %q", src, err, want)
		}
	}
	for _, src := range []string{`steps.any.outputs.whatever`, `steps.cek-ukuran.outputs.raw.deep[0]`, `self.dir + self.spec.folder`} {
		mustCompile(t, env, src)
	}
}

func TestTheSchemaOfValuesFollowsTheTypesOfTheirTemplates(t *testing.T) {
	t.Parallel()
	inputs := compileSchema(t, `{"type": "object", "properties": {
		"files": {"type": "array", "items": {"type": "object", "properties": {"path": {"type": "string"}, "size": {"type": "number"}}}},
		"note": {"type": ["string", "null"]}, "env": {"type": "object", "additionalProperties": {"type": "string"}}, "any": {},
		"tree": {"$ref": "#/$defs/tree"}
	}, "$defs": {"tree": {"type": "object", "properties": {"name": {"type": "string"}, "in": {"$ref": "#/$defs/tree"}}}}}`)
	vs, err := expr.CompileValues(expr.New(expr.Options{}, false, expr.Inputs(inputs)), map[string]any{
		"files": "${inputs.files}", "note": "${inputs.note}", "env": "${inputs.env}", "any": "${inputs.any}", "tree": "${inputs.tree}",
		"many": "${size(inputs.files)}", "none": "${null}", "text": "n-${size(inputs.files)}", "in": map[string]any{"yes": "${true}", "list": []any{"${1}"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	str := map[string]any{"type": "string"}
	// What refers back to itself is any value from there on.
	tree := map[string]any{"type": "object", "properties": map[string]any{"name": str, "in": map[string]any{}}}
	tree = map[string]any{"type": "object", "properties": map[string]any{"name": str, "in": tree}}
	want := map[string]any{"type": "object", "properties": map[string]any{
		"files": map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": map[string]any{"path": str, "size": map[string]any{"type": "number"}}}},
		"note":  map[string]any{"type": []any{"string", "null"}}, "env": map[string]any{"type": "object", "additionalProperties": str},
		"any": map[string]any{}, "tree": tree, "many": map[string]any{"type": "integer"}, "none": map[string]any{"type": "null"}, "text": str,
		"in": map[string]any{"type": "object", "properties": map[string]any{"yes": map[string]any{"type": "boolean"}, "list": map[string]any{}}},
	}}
	if diff := cmp.Diff(want, vs.Schema(nil)); diff != "" {
		t.Errorf("Schema (-want +got):\n%s", diff)
	}
	if _, err := schema.Compile(vs.Schema(nil)); err != nil {
		t.Errorf("the schema does not compile: %v", err)
	}
}

func TestTheSchemaOfValuesSaysWhatBecomesText(t *testing.T) {
	t.Parallel()
	inputs := compileSchema(t, `{"type": "object", "properties": {"some": {"type": ["integer", "null"]}, "many": {"type": "integer"}, "half": {"type": "number"}}}`)
	into := compileSchema(t, `{"type": "object", "properties": {"some": {"type": ["string", "null"]}, "many": {"type": "string"}, "half": {"type": "string"}, "both": {"type": ["string", "integer"]}}}`)
	vs, err := expr.CompileValues(expr.New(expr.Options{}, false, expr.Inputs(inputs)), map[string]any{
		"some": "${inputs.some}", "many": "${inputs.many}", "half": "${inputs.half}", "both": "${inputs.many}", "more": "${inputs.many}",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"type": "object", "properties": map[string]any{
		"some": map[string]any{"type": []any{"string", "null"}}, "many": map[string]any{"type": "string"}, "half": map[string]any{"type": "number"},
		"both": map[string]any{"type": "integer"}, "more": map[string]any{"type": "integer"},
	}}
	if diff := cmp.Diff(want, vs.Schema(into)); diff != "" {
		t.Errorf("Schema (-want +got):\n%s", diff)
	}
}

func TestTheSchemaOfValuesMarksWhatHoldsASecret(t *testing.T) {
	t.Parallel()
	outputs := compileSchema(t, `{"type": "object", "properties": {
		"token": {"type": "string", "x-up1x-sensitive": true}, "user": {"type": "string"},
		"account": {"type": "object", "properties": {"name": {"type": "string"}, "password": {"type": "string", "x-up1x-sensitive": true}}}
	}}`)
	env := expr.New(expr.Options{}, false, expr.Steps(map[string]expr.Step{"a": {Outputs: outputs}}),
		expr.Inputs(compileSchema(t, `{"type": "object", "properties": {"on": {"type": "boolean"}, "pin": {"type": "string", "x-up1x-sensitive": true}}}`)),
		expr.Self(compileSchema(t, `{"type": "object", "properties": {"key": {"type": "object", "x-up1x-ref": {"kind": "up1x.dev/Secret"}}, "host": {"type": "string", "x-up1x-ref": {"kind": "exec.up1x.dev/Host"}}}}`)))
	for src, want := range map[string]bool{
		`steps.a.outputs.token`:                               true,
		`steps.a.outputs.?token.orValue('')`:                  true,
		`steps.a.?outputs.token.or(optional.of('x')).value()`: true,
		`inputs.on ? 'none' : steps.a.outputs.token`:          true,
		`steps.a.outputs.account.password`:                    true,
		`inputs.pin`:                                          true,
		`self.spec.key`:                                       true,
		`self.spec.host`:                                      false,
		`steps.a.outputs.user`:                                false,
		`steps.a.outputs.account.name`:                        false,
		`has(steps.a.outputs.token)`:                          false,
		`inputs.pin == '' ? 'no' : 'yes'`:                     false,
		`steps.a.outputs.token == 'x'`:                        false,
	} {
		vs, err := expr.CompileValues(env, "${"+src+"}")
		if err != nil {
			t.Errorf("%s: %v", src, err)
			continue
		}
		if _, got := vs.Schema(nil)["x-up1x-sensitive"]; got != want {
			t.Errorf("the schema of %s is %v, marked %t, want %t", src, vs.Schema(nil), got, want)
		}
	}
	vs, err := expr.CompileValues(env, "${steps.a.outputs.account}")
	if err != nil {
		t.Fatal(err)
	}
	if s := compileSchemaOf(t, vs.Schema(nil)); !s.Root().Property("password").Flag("x-up1x-sensitive") || s.Root().Property("name").Flag("x-up1x-sensitive") {
		t.Errorf("the schema of an object is %v, want its password marked alone", vs.Schema(nil))
	}
}

func compileSchemaOf(t *testing.T, doc map[string]any) *schema.Schema {
	t.Helper()
	s, err := schema.Compile(doc)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
