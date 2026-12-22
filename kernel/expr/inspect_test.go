package expr_test

import (
	"slices"
	"testing"

	"github.com/up1x/up1x/kernel/expr"
)

func TestUnguardedKeysOfAPolicy(t *testing.T) {
	spec := compileSchema(t, `{"type": "object", "properties": {"env": {"type": "object", "additionalProperties": {"type": "string"}}, "image": {"type": "string"}}}`)
	env := expr.Policy(expr.Options{}, spec, nil)
	tests := []struct {
		src  string
		want []string
	}{
		{"object.metadata.name == 'x' && object.spec.image == 'y'", nil},
		{"object.metadata.labels.env == 'prod'", []string{"object.metadata.labels.env"}},
		{"object.metadata.labels['env'] == 'prod'", []string{"object.metadata.labels.env"}},
		{"has(object.metadata.labels.env) && object.metadata.labels.env == 'prod'", nil},
		{"has(object.metadata.labels.team) && object.metadata.labels.env == 'prod'", []string{"object.metadata.labels.env"}},
		{"'env' in object.metadata.labels && object.metadata.labels['env'] == 'prod'", nil},
		{"object.metadata.labels[?'env'].orValue('') == 'prod'", nil},
		{"object.metadata.labels.?env.orValue('') == 'prod'", nil},
		{"object.spec.env.exists(k, object.spec.env[k] == 'x')", nil},
		{"object.spec.env.exists(k, object.metadata.labels[k] == 'x')", []string{"object.metadata.labels.[k]"}},
		{"run.inputs.force == true", []string{"run.inputs.force"}},
		{"principal.groups[0] == 'ops'", nil},
	}
	for _, tt := range tests {
		if got := mustCompile(t, env, tt.src).UnguardedKeys(); !slices.Equal(got, tt.want) {
			t.Errorf("UnguardedKeys(%s) = %q, want %q", tt.src, got, tt.want)
		}
	}
}

func TestTimeFunctionsWithoutZone(t *testing.T) {
	env := expr.Policy(expr.Options{}, nil, nil)
	for src, want := range map[string][]string{
		"now().getHours() < 6":                                   {"getHours"},
		"now().getHours(project.timezone) < 6":                   nil,
		"now().getDayOfWeek() == 0 && now().getHours('UTC') > 1": {"getDayOfWeek"},
		"(now() - now()).getHours() == 0":                        nil,
	} {
		if got := mustCompile(t, env, src).WithoutZone(); !slices.Equal(got, want) {
			t.Errorf("WithoutZone(%s) = %q, want %q", src, got, want)
		}
	}
}

func TestReads(t *testing.T) {
	env := expr.Policy(expr.Options{}, nil, nil)
	for src, want := range map[string]bool{
		"object.metadata.labels.env == 'prod'":         true,
		"size(object.metadata.labels) > 0":             true,
		"object.metadata.labels[?'a'].hasValue()":      true,
		"object.metadata.labels.exists(k, k == 'a')":   true,
		"object.metadata.annotations[?'a'].hasValue()": false,
		"['a'].exists(object, object == 'a')":          false,
	} {
		if got := mustCompile(t, env, src).Reads("object", "metadata", "labels"); got != want {
			t.Errorf("Reads(%s) = %v, want %v", src, got, want)
		}
	}
}

func TestTemplateUsesAVariable(t *testing.T) {
	for s, want := range map[string]bool{
		"a ${event.data.name}":               true,
		"${'x' + event.type}":                true,
		"${self.spec.event}":                 false,
		"${'event'}":                         false,
		"${['a'].exists(event, event=='a')}": false,
		"$${event.a}":                        false,
		"event":                              false,
	} {
		if got := expr.TemplateUses(s, "event"); got != want {
			t.Errorf("TemplateUses(%q) = %v, want %v", s, got, want)
		}
	}
}

func TestExpressionsOfAString(t *testing.T) {
	for s, want := range map[string][]string{
		"plain":                       nil,
		"$${event.a}":                 nil,
		"a ${event.a} b ${'}' + x} c": {"event.a", "'}' + x"},
		"${never closed":              nil,
	} {
		if got := expr.Expressions(s); !slices.Equal(got, want) {
			t.Errorf("Expressions(%q) = %q, want %q", s, got, want)
		}
	}
}
