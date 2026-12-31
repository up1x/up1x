package expr_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/value"
)

// decode reads JSON text into the value model.
func decode(t *testing.T, s string) any {
	t.Helper()
	v, err := value.Decode([]byte(s))
	if err != nil {
		t.Fatalf("decode %s: %v", s, err)
	}
	return v
}

// compileSchema compiles the schema written as JSON text.
func compileSchema(t *testing.T, s string) *schema.Schema {
	t.Helper()
	sch, err := schema.Compile(decode(t, s))
	if err != nil {
		t.Fatalf("compile %s: %v", s, err)
	}
	return sch
}

func mustCompile(t *testing.T, env *expr.Env, src string) *expr.Program {
	t.Helper()
	p, err := env.Compile(src)
	if err != nil {
		t.Fatalf("Compile(%s): %v", src, err)
	}
	return p
}

func mustEval(t *testing.T, p *expr.Program, vars map[string]any, unknown ...expr.Attribute) any {
	t.Helper()
	v, err := p.Eval(vars, unknown...)
	if err != nil {
		t.Fatalf("Eval: %v", err)
	}
	return v
}

// dbOutputs types the outputs of service/db: host is a string.
func dbRefs(t *testing.T) expr.RefTypes {
	outputs := compileSchema(t, `{"type": "object", "properties": {"host": {"type": "string"}, "port": {"type": "integer"}}}`)
	return func(key string) (*schema.Schema, error) {
		switch key {
		case "service/db", "toko-web":
			return outputs, nil
		}
		return nil, fmt.Errorf("no object is named %q", key)
	}
}

func dbRefValue() map[string]any {
	return map[string]any{
		"apiVersion": "runtime.example.com/v1",
		"kind":       "Service",
		"metadata":   map[string]any{"name": "db", "uid": "u1"},
		"status":     map[string]any{"outputs": map[string]any{"host": "db.local", "port": json.Number("5432")}},
	}
}

func TestRefsExposeOnlyTheOutputsOfTheObject(t *testing.T) {
	t.Parallel()
	env := expr.Spec(expr.Options{}, dbRefs(t))
	for _, src := range []string{
		`refs['service/db'].spec.image`,
		`refs['service/db'].metadata.labels`,
		`refs['service/db'].status.conditions`,
	} {
		if _, err := env.Compile(src); err == nil {
			t.Errorf("Compile(%s) succeeded; only the outputs of the object are exposed", src)
		}
	}
	p := mustCompile(t, env, `refs['service/db'].status.outputs.host`)
	if got := mustEval(t, p, map[string]any{"refs": map[string]any{"service/db": dbRefValue()}}); got != "db.local" {
		t.Errorf("host = %v, want db.local", got)
	}
	if diff := cmp.Diff([]string{"service/db"}, p.Refs()); diff != "" {
		t.Errorf("Refs (-want +got):\n%s", diff)
	}
}

func TestRefsOutputsAreTypedByTheStatusSchema(t *testing.T) {
	t.Parallel()
	env := expr.Spec(expr.Options{}, dbRefs(t))
	if _, err := env.Compile(`refs['service/db'].status.outputs.host + 1`); err == nil {
		t.Error("a string output plus an int compiled")
	}
	p := mustCompile(t, env, `refs['service/db'].status.outputs.port + 1`)
	if got := mustEval(t, p, map[string]any{"refs": map[string]any{"service/db": dbRefValue()}}); got != json.Number("5433") {
		t.Errorf("port + 1 = %v, want 5433", got)
	}
}

func TestRefsTakeOnlyLiteralKeys(t *testing.T) {
	t.Parallel()
	env := expr.Spec(expr.Options{}, dbRefs(t))
	for _, src := range []string{`refs[project.name]`, `refs`, `size(refs) > 0`, `refs[?'service/db']`} {
		if _, err := env.Compile(src); err == nil {
			t.Errorf("Compile(%s) succeeded", src)
		}
	}
	if _, err := env.Compile(`refs['service/nope'].status.outputs`); err == nil || !strings.Contains(err.Error(), "service/nope") {
		t.Errorf("a key that names no object: error %v, want one that names the key", err)
	}
}

func TestRefsNamesWithDashesAreRewritten(t *testing.T) {
	t.Parallel()
	env := expr.Spec(expr.Options{}, dbRefs(t))
	p := mustCompile(t, env, `refs.toko-web.status.outputs.host + "-x" == 'refs.toko-web'`)
	if diff := cmp.Diff([]string{"toko-web"}, p.Refs()); diff != "" {
		t.Errorf("Refs (-want +got):\n%s", diff)
	}
	got := mustEval(t, p, map[string]any{"refs": map[string]any{"toko-web": dbRefValue()}})
	if got != false {
		t.Errorf("got %v, want false", got)
	}
}

func TestMissingMapKeysAreErrors(t *testing.T) {
	t.Parallel()
	env := expr.Policy(expr.Options{}, nil, nil)
	object := map[string]any{
		"apiVersion": "x.example.com/v1", "kind": "X",
		"metadata": map[string]any{"name": "a", "uid": "u", "labels": map[string]any{}, "annotations": map[string]any{}},
		"spec":     map[string]any{}, "status": map[string]any{},
	}
	vars := map[string]any{"object": object}
	p := mustCompile(t, env, `object.metadata.labels['env'] == 'prod'`)
	if _, err := p.Eval(vars); err == nil {
		t.Error("reading a label the object does not have succeeded")
	}
	p = mustCompile(t, env, `object.metadata.labels[?'env'].orValue('')`)
	if got := mustEval(t, p, vars); got != "" {
		t.Errorf("optional read = %v, want an empty string", got)
	}
}

func TestNowUsesTheClockAndTheTimeZone(t *testing.T) {
	t.Parallel()
	clock := func() time.Time { return time.Date(2026, 12, 12, 23, 30, 0, 0, time.UTC) }
	env := expr.Policy(expr.Options{Now: clock}, nil, nil)
	p := mustCompile(t, env, `now().getHours(project.timezone)`)
	got := mustEval(t, p, map[string]any{"project": map[string]any{"name": "p", "timezone": "Asia/Makassar", "profile": "local"}})
	if got != json.Number("7") {
		t.Errorf("hour in Asia/Makassar = %v, want 7", got)
	}
	if _, err := expr.Spec(expr.Options{}, dbRefs(t)).Compile(`now()`); err == nil {
		t.Error("now() compiled in the spec of an object")
	}
}

func TestCostLimit(t *testing.T) {
	t.Parallel()
	env := expr.New(expr.Options{}, false)
	src := `[` + strings.Repeat(`1,`, 199) + `1].all(a, [` + strings.Repeat(`1,`, 199) + `1].all(b, [` + strings.Repeat(`1,`, 199) + `1].all(c, a + b + c > 0)))`
	p := mustCompile(t, env, src)
	if _, err := p.Eval(nil); !errors.Is(err, expr.ErrCostLimit) {
		t.Errorf("Eval: %v, want ErrCostLimit", err)
	}
	p = mustCompile(t, env, `[1, 2, 3].all(a, a > 0)`)
	if got := mustEval(t, p, nil); got != true {
		t.Errorf("got %v, want true", got)
	}
}

func TestFunctionsOnText(t *testing.T) {
	t.Parallel()
	env := expr.New(expr.Options{}, false)
	for src, want := range map[string]any{
		`'12 kB'.split(' ')[0]`:             "12",
		`['a', 'b'].join('/')`:              "a/b",
		`' v1.2\n'.trim()`:                  "v1.2",
		`'v1.2'.replace('.', '-')`:          "v1-2",
		`'v1.2'.substring(1)`:               "1.2",
		`'a=b'.indexOf('=')`:                json.Number("1"),
		`'Shop'.lowerAscii()`:               "shop",
		`'Shop'.upperAscii()`:               "SHOP",
		`'%s has %d'.format(['shop', 2])`:   "shop has 2",
		`int('12 kB'.split(' ')[0]) > 10`:   true,
		`strings.quote('a "b"')`:            `"a \"b\""`,
		`'abc'.reverse() + 'abc'.charAt(0)`: "cbaa",
	} {
		if got := mustEval(t, mustCompile(t, env, src), nil); got != want {
			t.Errorf("%s = %v, want %v", src, got, want)
		}
	}
}

func TestFunctionsOnTextStayWithinTheCostLimit(t *testing.T) {
	t.Parallel()
	env := expr.New(expr.Options{}, false, expr.Inputs(compileSchema(t, `{"type": "object", "properties": {"text": {"type": "string"}}}`)))
	vars := map[string]any{"inputs": map[string]any{"text": strings.Repeat("a", 200_000)}}
	for _, src := range []string{
		`inputs.text.replace('a', inputs.text)`,
		`'%s'.format([inputs.text.split('').map(c, inputs.text)])`,
		`inputs.text.split('').join(inputs.text)`,
	} {
		if _, err := mustCompile(t, env, src).Eval(vars); !errors.Is(err, expr.ErrCostLimit) {
			t.Errorf("%s: %v, want ErrCostLimit", src, err)
		}
	}
	if got := mustEval(t, mustCompile(t, env, `inputs.text.replace('a', 'bc').size()`), vars); got != json.Number("400000") {
		t.Errorf("size = %v, want 400000", got)
	}
}

func TestAnExpressionGivesTextWhereOnlyTextIsTaken(t *testing.T) {
	t.Parallel()
	into := compileSchema(t, `{"type": "object", "properties": {
		"text": {"type": "string"}, "nullable": {"type": ["string", "null"]}, "one": {"enum": ["1", "2"]},
		"list": {"type": "array", "prefixItems": [{"type": "integer"}], "items": {"type": "string"}},
		"env": {"type": "object", "additionalProperties": {"type": "string"}},
		"either": {"type": ["string", "integer"]}, "branches": {"anyOf": [{"type": "string"}, {"type": "boolean"}, {"type": "integer"}]},
		"num": {"type": "integer"}, "flag": {"type": "boolean"}, "any": {}}}`)
	env := expr.New(expr.Options{}, false, expr.Inputs(compileSchema(t, `{"type": "object", "properties": {"port": {"type": "integer"}, "on": {"type": "boolean"}, "size": {"type": "number"}, "free": {}}}`)))
	inputs := map[string]any{"inputs": map[string]any{"port": json.Number("8080"), "on": true, "size": json.Number("2"), "free": json.Number("7")}}
	for name, tt := range map[string]struct{ v, want string }{
		"text":                      {`{"text": "${inputs.port}", "env": {"ON": "${inputs.on}"}, "one": "${1}"}`, `{"text": "8080", "env": {"ON": "true"}, "one": "1"}`},
		"text or null":              {`{"nullable": "${inputs.port}"}`, `{"nullable": "8080"}`},
		"items by their place":      {`{"list": ["${inputs.port}", "${inputs.port}", "x"]}`, `{"list": [8080, "8080", "x"]}`},
		"mixed with text":           {`{"text": "${inputs.port}:80", "env": {"A": "is ${inputs.on}"}}`, `{"text": "8080:80", "env": {"A": "is true"}}`},
		"a value of no one type":    {`{"text": "${inputs.free}"}`, `{"text": "7"}`},
		"more than text":            {`{"either": "${inputs.port}", "branches": "${inputs.on}", "any": "${inputs.port}"}`, `{"either": 8080, "branches": true, "any": 8080}`},
		"no text":                   {`{"num": "${inputs.port}", "flag": "${inputs.on}"}`, `{"num": 8080, "flag": true}`},
		"what an expression builds": {`{"list": "${[1, inputs.port]}"}`, `{"list": [1, 8080]}`},
		"literals":                  {`{"text": 8080, "env": {"ON": true}}`, `{"text": 8080, "env": {"ON": true}}`},
	} {
		vs, err := expr.CompileValues(env, decode(t, tt.v))
		if err != nil {
			t.Fatal(err)
		}
		got, err := vs.Eval(into, inputs)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if diff := cmp.Diff(decode(t, tt.want), got); diff != "" {
			t.Errorf("%s (-want +got):\n%s", name, diff)
		}
	}
	for _, src := range []string{"${1.5}", "${2.0}", "${inputs.size}", "${double(inputs.free) / 2.0}"} {
		vs, err := expr.CompileValues(env, map[string]any{"env": map[string]any{"A": src}})
		if err != nil {
			t.Fatal(err)
		}
		_, err = vs.Eval(into, inputs)
		if ve, ok := errors.AsType[*expr.ValueError](err); !ok || ve.Problems[0].Pointer != "/env/A" || !strings.Contains(err.Error(), "write string(...) around it") {
			t.Errorf("%s: %v, want an error at /env/A", src, err)
		}
	}
	vs, err := expr.CompileValues(env, map[string]any{"text": "${inputs.port}"})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := vs.Eval(into, nil, expr.Attribute{"inputs"}); err != nil || !expr.ContainsUnknown(got) {
		t.Errorf("a value not known yet = %v, %v, want it still not known", got, err)
	}
}

func TestPartialEvaluation(t *testing.T) {
	t.Parallel()
	outputs := compileSchema(t, `{"type": "object", "properties": {"url": {"type": "string"}}}`)
	inputs := compileSchema(t, `{"type": "object", "properties": {"n": {"type": "integer"}}}`)
	env := expr.New(expr.Options{}, false, expr.Inputs(inputs), expr.Steps(map[string]expr.Step{"first": {Outputs: outputs}}))
	vars := map[string]any{"inputs": map[string]any{"n": json.Number("1")}}
	unknown := expr.Attribute{"steps", "first", "outputs"}
	for src, known := range map[string]bool{
		`steps.first.outputs.url`:                        false,
		`inputs.n == 2 || steps.first.outputs.url == ''`: false,
		`inputs.n == 1 || steps.first.outputs.url == ''`: true,
		`inputs.n + 1`: true,
	} {
		got := mustEval(t, mustCompile(t, env, src), vars, unknown)
		attrs, isUnknown := expr.Unknown(got)
		if isUnknown == known {
			t.Errorf("%s = %v; want known %v", src, got, known)
		}
		if isUnknown && !cmp.Equal(attrs, []string{"steps.first.outputs"}) {
			t.Errorf("%s depends on %v, want steps.first.outputs", src, attrs)
		}
	}
}

func TestTemplates(t *testing.T) {
	t.Parallel()
	env := expr.Spec(expr.Options{}, dbRefs(t))
	vars := map[string]any{
		"refs":    map[string]any{"service/db": dbRefValue()},
		"project": map[string]any{"name": "shop", "timezone": "UTC", "profile": "local"},
	}
	for _, c := range []struct {
		in   string
		want any
	}{
		{`${1}`, json.Number("1")},
		{`port-${1}`, "port-1"},
		{`${1.5 * 2.0}`, json.Number("3")},
		{`$${x}`, "${x}"},
		{`a $${x} ${"}"}`, "a ${x} }"},
		{`${"}" + '{'}`, "}{"},
		{`${'''}'''}`, "}"},
		{`${r"\"}`, `\`},
		{`${ {"a": [1, true]} }`, map[string]any{"a": []any{json.Number("1"), true}}},
		{`${refs['service/db'].status.outputs.host}:${refs['service/db'].status.outputs.port}`, "db.local:5432"},
		{`${project.name}-${true}`, "shop-true"},
		{`no expressions`, "no expressions"},
	} {
		tpl, err := expr.CompileTemplate(env, c.in)
		if err != nil {
			t.Errorf("CompileTemplate(%s): %v", c.in, err)
			continue
		}
		got, err := tpl.Eval(vars)
		if err != nil {
			t.Errorf("Eval(%s): %v", c.in, err)
			continue
		}
		if diff := cmp.Diff(c.want, got); diff != "" {
			t.Errorf("%s (-want +got):\n%s", c.in, diff)
		}
	}
}

func TestTemplateErrors(t *testing.T) {
	t.Parallel()
	env := expr.Spec(expr.Options{}, dbRefs(t))
	for _, in := range []string{
		`${tidakada}`,
		`${1`,
		`${"}`,
		`x ${}`,
		`a ${[1]} b`,
		`a ${ {"k": 1} } b`,
		`${refs['service/db'].spec.image}`,
	} {
		if _, err := expr.CompileTemplate(env, in); err == nil {
			t.Errorf("CompileTemplate(%s) succeeded", in)
		}
	}
	tpl, err := expr.CompileTemplate(env, `a ${dyn(null)} b`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tpl.Eval(nil); err == nil {
		t.Error("null inside text evaluated")
	}
}

func TestResultsFollowTheNumberRules(t *testing.T) {
	t.Parallel()
	env := expr.New(expr.Options{}, false)
	for _, src := range []string{`9007199254740992`, `-9007199254740992`, `1e300`, `0.0 / 0.0`, `timestamp('2026-01-01T00:00:00Z')`} {
		if v, err := mustCompile(t, env, src).Eval(nil); err == nil {
			t.Errorf("%s = %v, want an error", src, v)
		}
	}
	if got := mustEval(t, mustCompile(t, env, `9007199254740991`), nil); got != json.Number("9007199254740991") {
		t.Errorf("got %v", got)
	}
}

func TestSpecsAreTypedByTheirSchema(t *testing.T) {
	t.Parallel()
	spec := compileSchema(t, `{"type": "object", "properties": {
		"privileged": {"type": "boolean"},
		"port": {"type": "integer"},
		"ratio": {"type": "number"},
		"tags": {"type": "array", "items": {"type": "string"}},
		"env": {"type": "object", "additionalProperties": {"type": "string"}},
		"free": {"type": "object"}
	}}`)
	env := expr.TraitsWhen(expr.Options{}, spec)
	self := map[string]any{
		"apiVersion": "x.example.com/v1", "kind": "Command",
		"metadata": map[string]any{"name": "a", "uid": "u", "labels": map[string]any{}, "annotations": map[string]any{}},
		"spec": map[string]any{
			"privileged": true, "port": json.Number("80"), "ratio": json.Number("2"),
			"tags": []any{"a"}, "env": map[string]any{"K": "v"}, "free": map[string]any{"x": json.Number("1")},
		},
	}
	for src, want := range map[string]any{
		`self.spec.privileged`:      true,
		`self.spec.port + 1`:        json.Number("81"),
		`self.spec.ratio * 1.5`:     json.Number("3"),
		`self.spec.tags[0]`:         "a",
		`self.spec.env['K']`:        "v",
		`self.spec.free.x`:          json.Number("1"),
		`has(self.spec.port)`:       true,
		`self.metadata.name == 'a'`: true,
	} {
		got := mustEval(t, mustCompile(t, env, src), map[string]any{"self": self})
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("%s (-want +got):\n%s", src, diff)
		}
	}
	for _, src := range []string{`self.spec.nope`, `self.spec.port + 'x'`, `self.status`, `self.spec.privileged + 1`} {
		if _, err := env.Compile(src); err == nil {
			t.Errorf("Compile(%s) succeeded", src)
		}
	}
	if !mustCompile(t, env, `self.spec.privileged`).ReturnsBool() {
		t.Error("ReturnsBool is false for a bool field")
	}
	if mustCompile(t, env, `self.spec.port`).ReturnsBool() {
		t.Error("ReturnsBool is true for an int field")
	}
	if !mustCompile(t, env, `self.spec.free.x`).ReturnsBool() {
		t.Error("ReturnsBool is false for a dyn field, whose type is checked when it runs")
	}
}

func TestMapSeesTheStatusOfSelf(t *testing.T) {
	t.Parallel()
	env := expr.Map(expr.Options{}, nil, nil)
	p := mustCompile(t, env, `self.status.conditions.exists(c, c.type == 'Ready' && c.status == 'True')`)
	self := map[string]any{
		"apiVersion": "x.example.com/v1", "kind": "Bot",
		"metadata": map[string]any{"name": "a", "uid": "u", "labels": map[string]any{}, "annotations": map[string]any{}},
		"spec":     map[string]any{},
		"status":   map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True"}}},
	}
	if got := mustEval(t, p, map[string]any{"self": self}); got != true {
		t.Errorf("ready = %v, want true", got)
	}
	if _, err := expr.TraitsWhen(expr.Options{}, nil).Compile(`self.status.conditions`); err == nil {
		t.Error("the status of self compiled in traitsWhen")
	}
}

func TestUsesListsTheVariables(t *testing.T) {
	t.Parallel()
	env := expr.New(expr.Options{}, false, expr.Self(nil), expr.Child("db", nil, false), expr.Child("web", nil, false))
	p := mustCompile(t, env, `db.status.outputs.host + self.metadata.name + [1].map(web, string(web))[0] + [2].map(refs, string(refs))[0]`)
	if diff := cmp.Diff([]string{"db", "self"}, p.Uses()); diff != "" {
		t.Errorf("Uses (-want +got):\n%s", diff)
	}
}

func FuzzTemplates(f *testing.F) {
	for _, s := range []string{`${1}`, `a${"}"}b`, `$${x}`, `${'''x'''}`, `${r'\'}`, `${// c
1}`} {
		f.Add(s)
	}
	env := expr.Spec(expr.Options{}, func(string) (*schema.Schema, error) { return nil, nil })
	f.Fuzz(func(_ *testing.T, s string) {
		tpl, err := expr.CompileTemplate(env, s)
		if err != nil {
			return
		}
		_, _ = tpl.Eval(nil)
	})
}

func TestCostLimitLeavesRoomForLargeObjects(t *testing.T) {
	t.Parallel()
	labels := map[string]any{}
	var conditions []any
	for i := range 2000 {
		labels[fmt.Sprintf("key-%d", i)] = fmt.Sprintf("value-%d", i)
		conditions = append(conditions, map[string]any{"type": fmt.Sprintf("T%d", i), "status": "True"})
	}
	object := map[string]any{
		"apiVersion": "x.example.com/v1", "kind": "X",
		"metadata": map[string]any{"name": "a", "uid": "u", "labels": labels, "annotations": map[string]any{}},
		"spec":     map[string]any{"items": make([]any, 5000)},
		"status":   map[string]any{"conditions": conditions},
	}
	env := expr.Policy(expr.Options{}, nil, nil)
	src := `object.metadata.labels.all(k, object.metadata.labels[k].startsWith('value-')) &&
		object.status.conditions.exists(c, c.type == 'T1999' && c.status == 'True') &&
		object.spec.items.all(i, i == null)`
	if got := mustEval(t, mustCompile(t, env, src), map[string]any{"object": object}); got != true {
		t.Errorf("got %v, want true", got)
	}
}

func TestValuesNotKnownYetInsideVariables(t *testing.T) {
	t.Parallel()
	spec := compileSchema(t, `{"type": "object", "properties": {
		"host": {"type": "string"},
		"port": {"type": "integer"},
		"hosts": {"type": "array", "items": {"type": "string"}}
	}}`)
	env := expr.TraitsWhen(expr.Options{}, spec)
	marker := map[string]any{expr.UnknownKey: []any{"db.status.outputs"}}
	self := map[string]any{
		"apiVersion": "x.example.com/v1", "kind": "X",
		"metadata": map[string]any{"name": "a", "uid": "u", "labels": map[string]any{}, "annotations": map[string]any{}},
		"spec":     map[string]any{"host": marker, "port": json.Number("80"), "hosts": []any{"a", marker}},
	}
	vars := map[string]any{"self": self}
	for src, known := range map[string]bool{
		`self.spec.host == 'db'`:                       false,
		`self.spec.port == 80`:                         true,
		`self.spec.hosts[0] == 'a'`:                    true,
		`self.spec.hosts[1] == 'b'`:                    false,
		`self.spec.port == 80 || self.spec.host == ''`: true,
		`size(self.spec.host) > 0`:                     false,
	} {
		got := mustEval(t, mustCompile(t, env, src), vars)
		if _, isUnknown := expr.Unknown(got); isUnknown == known {
			t.Errorf("%s = %v; want known %v", src, got, known)
		}
	}
}

func TestReservedMemberCannotForgeAValueNotKnownYet(t *testing.T) {
	t.Parallel()
	env := expr.Spec(expr.Options{}, func(string) (*schema.Schema, error) { return nil, nil })
	tpl, err := expr.CompileTemplate(env, `${ {'up1x.dev/unknown': ['hunter2']} }`)
	if err != nil {
		t.Fatal(err)
	}
	if v, err := tpl.Eval(map[string]any{"project": map[string]any{"name": "a", "timezone": "UTC", "profile": "local"}}); err == nil {
		t.Errorf("a map literal with the member up1x.dev/unknown gave %v, want an error", v)
	}
	_, err = expr.CompileValues(env, map[string]any{"token": map[string]any{expr.UnknownKey: []any{"hunter2"}}, "list": []any{map[string]any{expr.UnknownKey: "x"}}})
	ve, ok := errors.AsType[*expr.ValueError](err)
	if !ok {
		t.Fatalf("CompileValues = %v, want a *ValueError", err)
	}
	var ptrs []string
	for _, p := range ve.Problems {
		ptrs = append(ptrs, p.Pointer)
	}
	if diff := cmp.Diff([]string{"/list/0", "/token"}, ptrs); diff != "" {
		t.Errorf("problems (-want +got):\n%s", diff)
	}
}

func TestSelfHasNoLabels(t *testing.T) {
	t.Parallel()
	for _, env := range []*expr.Env{expr.TraitsWhen(expr.Options{}, nil), expr.Map(expr.Options{}, nil, nil)} {
		if _, err := env.Compile(`self.metadata.labels['env'] == 'prod'`); err == nil {
			t.Error("self.metadata.labels compiles; self has no labels")
		}
		mustCompile(t, env, `self.metadata.name == 'a' && self.metadata.uid != ''`)
	}
}

func TestNumbersBeyondTheValueModelAreRejected(t *testing.T) {
	t.Parallel()
	env := expr.TraitsWhen(expr.Options{}, compileSchema(t, `{"type": "object", "properties": {"n": {"type": "integer"}, "f": {"type": "number"}}}`))
	for _, n := range []string{"9007199254740993", "0.10000000000000001"} {
		field := "n"
		if strings.Contains(n, ".") {
			field = "f"
		}
		p := mustCompile(t, env, "self.spec."+field+" > 0")
		self := map[string]any{
			"apiVersion": "a.example.com/v1", "kind": "A", "metadata": map[string]any{"name": "a", "uid": "u"},
			"spec": map[string]any{field: json.Number(n)},
		}
		if v, err := p.Eval(map[string]any{"self": self}); err == nil {
			t.Errorf("%s gave %v, want an error", n, v)
		}
	}
}

func TestReadingAnObjectThatHoldsAValueNotKnownYet(t *testing.T) {
	t.Parallel()
	env := expr.TraitsWhen(expr.Options{}, compileSchema(t, `{"type": "object", "properties": {"opts": {"type": "object", "additionalProperties": true}, "port": {"type": "integer"}}}`))
	self := map[string]any{
		"apiVersion": "a.example.com/v1", "kind": "A", "metadata": map[string]any{"name": "a", "uid": "u"},
		"spec": map[string]any{"opts": map[string]any{"host": map[string]any{expr.UnknownKey: []any{"db.status.outputs"}}}, "port": json.Number("1")},
	}
	for _, src := range []string{`self.spec.opts`, `self.spec`, `self.spec.opts.size() == 1`} {
		v, err := mustCompile(t, env, src).Eval(map[string]any{"self": self})
		if err != nil {
			t.Errorf("%s: %v", src, err)
			continue
		}
		if _, unknown := expr.Unknown(v); !unknown {
			t.Errorf("%s = %v, want a value not known yet", src, v)
		}
	}
}
