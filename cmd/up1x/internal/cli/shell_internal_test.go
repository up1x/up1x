package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/up1x/up1x/kernel/expr"
)

// wantCopied checks that each shell reads the command that an approval shows of args back as args,
// and that no line of it does anything to a terminal.
func wantCopied(t *testing.T, shells []string, args ...string) {
	t.Helper()
	list := make([]any, len(args))
	for i, a := range args {
		list[i] = a
	}
	var out strings.Builder
	(&session{env: &Env{Stdout: &out}}).tellBlock("    step     ", commandLines(list))
	shown := out.String()
	for l := range strings.Lines(shown) {
		l = strings.TrimSuffix(l, "\n")
		if strings.ContainsFunc(l, needsEscape) {
			t.Errorf("%q is shown with the line %q", args, l)
		}
		if l != "" && l != `"` && l != `" \` && !strings.HasPrefix(l, "    ") {
			t.Errorf("%q is shown with %q at the margin", args, l)
		}
	}
	dump := filepath.Join(t.TempDir(), "dump")
	if err := os.WriteFile(dump, []byte(`for a do printf '%s\000' "$a"; done`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, shell := range shells {
		script := "sh " + dump + " " + strings.TrimPrefix(shown, "    step     ")
		got, err := exec.CommandContext(t.Context(), shell, "-c", script).Output()
		if want := strings.Join(args, "\x00") + "\x00"; err != nil || string(got) != want {
			t.Errorf("%s reads\n%s\nas %q (%v), want %q", shell, shown, got, err, want)
		}
	}
}

func shellsHere(names ...string) []string {
	return slices.DeleteFunc(names, func(name string) bool {
		_, err := exec.LookPath(name)
		return err != nil
	})
}

func TestACommandOfAnApprovalIsTheSameArgumentsInAShell(t *testing.T) {
	t.Parallel()
	shells := shellsHere("sh", "dash", "bash", "zsh")
	for _, args := range [][]string{
		{"tar", "-czf", "/tmp/app-1.2.tgz", "app"},
		{"sh", "-c", `cd app && wc -c < "$0"`, "$HOME", "`id`", "*", "~", "#", "!x", `\`, `\n`, "%s", "a=b", "-n", ""},
		{"it's", "'", "''", `"`, `'"'"'`, "a  b", " ", "ü ✓ 日本"},
		{"sh", "-c", "set -e\n\n  make 'x'\n"},
		{"sh", "-c", "a\nb\n\n", "after", "Run", "it?"},
		{"\n", "\n\n", "\nx", "x\n", "\n'\n"},
		{"\x1b[2J", "\u202egnp.exe", "a\rb", "\ttab", "100%\x07", "\\033\x1b\\", "\x1b1", "\u200b", "\u00a0", "\ufffd", "\U000e0041"},
		{"one\n\x1b[1A✓ done\r\n\\n\n"},
		{"\xff\xfe", "ok\n\x80\n"},
	} {
		wantCopied(t, shells, args...)
	}
	// As the program itself, a word may mean something else to a shell.
	for args, want := range map[string]string{"A=b": "'A=b' x", "if": "'if' x", "make": "make x"} {
		if got := commandLines([]any{args, "x"}); len(got) != 1 || got[0].text != want {
			t.Errorf("the program %q is shown as %v, want %s", args, got, want)
		}
	}
	// What is not known yet is no argument, and no argument passes for it.
	later := "<known only once the Run is under way, from steps.a>"
	if got := commandLines([]any{map[string]any{expr.UnknownKey: []any{"steps.a"}}, later}); len(got) != 1 || got[0].text != later+" '"+later+"'" {
		t.Errorf("a value that is not known is shown as %v", got)
	}
	for name, v := range map[string]any{"no list": "ls", "nothing": nil, "an empty list": []any{}, "a number": []any{"ls", 1}} {
		if got := commandLines(v); got != nil {
			t.Errorf("%s is shown as the command %v", name, got)
		}
	}
}

func FuzzACommandOfAnApprovalIsTheSameArgumentsInAShell(f *testing.F) {
	f.Add("a\n\x1b\\0", "%b\n\n")
	f.Fuzz(func(t *testing.T, a, b string) {
		if strings.Contains(a+b, "\x00") {
			t.Skip("no argument holds it")
		}
		wantCopied(t, []string{"sh"}, a, b)
	})
}

func TestAJSONTextEscapesWhatALineCannotShow(t *testing.T) {
	t.Parallel()
	const text = "a\u202eb\x1b\U000e0041\ufffd ü"
	if got, want := jsonText(text), `"a\u202eb\u001b\udb40\udc41\ufffd ü"`; got != want || !utf8.ValidString(got) {
		t.Errorf("jsonText = %s, want %s", got, want)
	}
}
