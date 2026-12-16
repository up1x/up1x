package template_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/up1x/up1x/sdk/template"
)

func TestSplitFindsTheEndOfAnExpressionAsCELDoes(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		in   string
		want []template.Part
	}{
		{"plain", []template.Part{{Text: "plain"}}},
		{"", []template.Part{{Text: ""}}},
		{"${event.id}", []template.Part{{Text: "event.id", Expr: true}}},
		{"a ${x} b", []template.Part{{Text: "a "}, {Text: "x", Expr: true}, {Text: " b"}}},
		{`${"}"}`, []template.Part{{Text: `"}"`, Expr: true}}},
		{"${{'a': 1}['a']}", []template.Part{{Text: "{'a': 1}['a']", Expr: true}}},
		{"$${kept}", []template.Part{{Text: "${kept}"}}},
		{`${r"\"}`, []template.Part{{Text: `r"\"`, Expr: true}}},
	} {
		got, err := template.Split(c.in)
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("Split(%q) = %v, %v; want %v", c.in, got, err, c.want)
		}
	}
}

func TestSplitRefusesAnExpressionThatIsNotWhole(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"${x":       "never closed",
		"a ${}":     "is empty",
		"${  }":     "is empty",
		`${"}`:      "never closed",
		"${'a\nb'}": "never closed",
		"${)}":      "never closed",
	} {
		if _, err := template.Split(in); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Split(%q) = %v, want an error saying %q", in, err, want)
		}
	}
}

func FuzzSplitKeepsTheText(f *testing.F) {
	for _, s := range []string{"a ${x} b", `${"}"}`, "$${", "${'a' // }\n}"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		parts, err := template.Split(s)
		if err != nil {
			return
		}
		var b strings.Builder
		for _, p := range parts {
			if p.Expr {
				b.WriteString("${" + p.Text + "}")
				continue
			}
			b.WriteString(strings.ReplaceAll(p.Text, "${", "$${"))
		}
		again, err := template.Split(b.String())
		if err != nil || !reflect.DeepEqual(again, parts) {
			t.Errorf("Split(%q) = %v, but Split of its text %q = %v, %v", s, parts, b.String(), again, err)
		}
	})
}
