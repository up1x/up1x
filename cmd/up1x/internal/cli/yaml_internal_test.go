package cli

import (
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"go.yaml.in/yaml/v4"

	"github.com/up1x/up1x/kernel/yamlval"
)

func TestTheYAMLWrittenReadsBackAsItWas(t *testing.T) {
	t.Parallel()
	for _, s := range []string{
		"", "a", "on", "y", "1", "1.5", "0x1F", "0o17", "017", "+1", ".5", "1.", ".inf", "1_000", "1e400", "7e12345", "-.5e9",
		"0xdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef", "0x1FFFFFFFFFFFFFFFF", "0o7777777777777777777777777777", strings.Repeat("long words ", 40) + "end",
		"~", "null", "true",
		"2026-12-12", "=", "<<", "a: b", "# x", " a", "a ", "a\nb", "a\nb\n", "a\r\nb", "\ta\n b", " a\nb", "a \nb\n\n", "!x", "&a", "*a",
		"---", "- a", "%a", "@a", "`", "${self.spec.x}", "\x1b[31m", "\x1b[31m\nfoo", "\u009b31m", "\u0085", "\ufeff",
	} {
		for _, v := range []map[string]any{{"k": s}, {s: "v"}} {
			var n yaml.Node
			toNode(&n, v)
			b, err := yaml.Marshal(&n)
			if err != nil {
				t.Errorf("%q: %v", s, err)
				continue
			}
			docs, err := yamlval.Parse("up1x.yaml", b)
			if err != nil || len(docs) != 1 {
				t.Errorf("%q is written %q, which does not read back: %v", s, b, err)
				continue
			}
			if diff := cmp.Diff(v, docs[0].Value); diff != "" {
				t.Errorf("%q is written %q (-want +got):\n%s", s, b, diff)
			}
			for _, r := range string(b) {
				if r != '\n' && r != '\t' && (r < 0x20 || r >= 0x7f && r < 0xa0) {
					t.Errorf("%q is written %q, with a control character", s, b)
				}
			}
		}
	}
}
