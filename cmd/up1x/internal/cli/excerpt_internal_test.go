package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/cmd/up1x/internal/bundled"
	"github.com/up1x/up1x/kernel/check"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/yamlval"
)

// excerptsOf returns what shows the lines of files, those of a workspace, and a folder of them.
func excerptsOf(t *testing.T, files map[string]string) *excerpts {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	env := &Env{Bundles: bundled.Packages(), Version: "1.0.0", started: time.Now().Add(time.Minute)}
	return &excerpts{env: env, dir: dir, entry: "up1x.yaml"}
}

// shownAt returns what x prints for the first place of mark in the file name, whose text is text.
func shownAt(t *testing.T, x *excerpts, name, text, mark string) string {
	t.Helper()
	before, _, ok := strings.Cut(text, mark)
	if !ok {
		t.Fatalf("%q is not in %q", mark, text)
	}
	line := before[strings.LastIndexByte(before, '\n')+1:]
	var out strings.Builder
	shown := x.print(t.Context(), &out, yamlval.Position{File: name, Line: strings.Count(before, "\n") + 1, Column: len([]rune(line)) + 1})
	if shown != (out.Len() > 0) {
		t.Errorf("print of %q = %v, and wrote %q", mark, shown, out.String())
	}
	return out.String()
}

const shopHead = "up1x: 1\nproject: { name: shop }\n"

func TestALineOfAFileHasAMarkBelowWhatIsWrong(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("abcdefghi ", 30)
	for name, tc := range map[string]struct{ line, mark, want string }{
		"a value":           {"  x: { argv: [git, log, -5] }", "-5", "     4 |   x: { argv: [git, log, -5] }\n       |                         ^^\n"},
		"a key":             {"  x: { argv: 5 }", "argv", "     4 |   x: { argv: 5 }\n       |        ^^^^\n"},
		"a quoted value":    {`  x: { argv: [a, "b, c"] }`, `"b`, "     4 |   x: { argv: [a, \"b, c\"] }\n       |                  ^^^^^^\n"},
		"a tab before it":   {"  x: { argv: [a,\t\t-5] }", "-5", "     4 |   x: { argv: [a,  -5] }\n       |                   ^^\n"},
		"wide characters":   {"  x: { argv: [日本, é, e\u0301, -5] }", "-5", "     4 |   x: { argv: [日本, é, e\u0301, -5] }\n       |                           ^^\n"},
		"wide and marked":   {"  x: { argv: [日本] }", "日本", "     4 |   x: { argv: [日本] }\n       |               ^^^^\n"},
		"an escape":         {"  x: { argv: [\u202eb, -5] }", "-5", "     4 |   x: { argv: [\ufffdb, -5] }\n       |                   ^^\n"},
		"the end of a line": {"  x: { argv: [a, -5] }  # " + long, "-5", "     4 |   x: { argv: [a, -5] }  # " + long[:74] + "...\n       |                  ^^\n"},
		"far in a line": {
			"  x: { argv: [\"" + long + "\", -5] }", "-5",
			"     4 | ..." + (long + long)[6:10] + (long + long)[:0] + "WINDOW",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			text := shopHead + "commands:\n" + tc.line + "\n"
			got := shownAt(t, excerptsOf(t, map[string]string{"up1x.yaml": text}), "up1x.yaml", text, tc.mark)
			if name == "far in a line" {
				lines := strings.Split(strings.Trim(got, "\n"), "\n")
				if len(lines) != 2 || len(lines[0]) > 9+mostExcerpt+6 || !strings.HasPrefix(lines[0], "     4 | ...") || strings.Index(lines[0], "-5") != strings.Index(lines[1], "^^") {
					t.Errorf("printed\n%s\nwant a part of the line with the mark below -5", got)
				}
				return
			}
			if got != "\n"+tc.want {
				t.Errorf("printed\n%s\nwant\n%s", got, tc.want)
			}
		})
	}
}

// ownKind is a Package with a kind that has a sensitive field, and others beside it.
const ownKind = `package: { name: gate, version: 1.0.0 }
---
kind: Definition
metadata: { name: gates.gate.example.com }
spec:
  names: { kind: Gate, plural: gates }
  shorthand: gates
  owner: { data: true }
  schema:
    type: object
    properties:
      token: { type: object, x-up1x-ref: { kind: up1x.dev/Secret }, x-up1x-sensitive: true }
      login: { type: object, properties: { pin: { type: object, x-up1x-ref: { kind: up1x.dev/Secret }, x-up1x-sensitive: true }, user: { type: string } } }
      port: { type: integer }
      path: { type: string }
`

func TestALineThatMayHoldASecretIsNotShown(t *testing.T) {
	t.Parallel()
	const s = "hunter2"
	head := strings.Replace(shopHead, "}\n", "}\npackages: [./gate]\n", 1)
	for name, tc := range map[string]struct {
		text, mark string
		shown      bool
	}{
		"no sensitive field":               {head + "gates:\n  a: { port: x }\n", "x }", true},
		"the lines around it":              {head + "gates:\n  a:\n    port: x\n    token: " + s + "\n    path: y\n", "path", true},
		"the line before it":               {head + "gates:\n  a:\n    port: x\n    token: " + s + "\n", "port", true},
		"a literal refused as sensitive":   {head + "gates:\n  a:\n    token: " + s + "\n", "token", false},
		"another field of the line":        {head + "gates:\n  a: { token: " + s + ", port: x }\n", "port", false},
		"a field before it on the line":    {head + "gates:\n  a: { port: x, token: " + s + " }\n", "port", false},
		"a sensitive field further down":   {head + "gates:\n  a: { login: { pin: " + s + " }, port: x }\n", "port", false},
		"a value in place of one with it":  {head + "gates:\n  a: { login: " + s + " }\n", "login", false},
		"a text of many lines":             {head + "gates:\n  a:\n    token: |\n      " + s + "\n      b:\n    port: x\n", s, false},
		"a key in a text of many lines":    {head + "gates:\n  a:\n    token: |\n      b:\n      " + s + "\n    port: x\n", "b:", false},
		"what follows such a text":         {head + "gates:\n  a:\n    token: |\n      " + s + "\n    port: x\n", "port", true},
		"a quoted text that ends the line": {head + "gates:\n  a: { token: \"a\n    " + s + "\", port: x }\n", "port", false},
		"a mistyped field":                 {head + "gates:\n  a: { tokn: " + s + " }\n", "tokn", false},
		"a mistyped key above its value":   {head + "gate:\n  a: { token: " + s + " }\n", "gate:", true},
		"what is under a mistyped key":     {head + "gate:\n  a: { token: " + s + " }\n", "a: {", false},
		"a manifest":                       {head + "---\napiVersion: gate.example.com/v1\nkind: Gate\nmetadata: { name: a }\nspec: { token: " + s + ", port: x }\n", "port", false},
		"a field of a manifest":            {head + "---\napiVersion: gate.example.com/v1\nkind: Gate\nmetadata: { name: a }\nspec: { port: x }\n", "port", true},
		"a mistyped spec":                  {head + "---\napiVersion: gate.example.com/v1\nkind: Gate\nmetadata: { name: a }\nspce: { token: " + s + " }\n", "spce", false},
		"a kind that is not known":         {head + "---\napiVersion: nope.example.com/v1\nkind: Gate\nmetadata: { name: a }\nspec: { port: x }\n", "port", false},
		"files that do not load":           {head + "nope: 1\nproject: { nme: x }\ngates:\n  a: { port: x }\n", "port", false},
		"Packages that do not load":        {strings.Replace(head, "./gate", "./gone", 1) + "gates:\n  a: { port: x }\n", "port", false},
		"a kind of up1x then":              {strings.Replace(head, "./gate", "./gone", 1) + "commands:\n  a: { argv: [echo, -5] }\n", "-5", true},
		"a file with a mistake in it":      {head + "commands:\n  a: { argv: [echo, -5]\n", "-5", false},
		"a key that is there twice":        {head + "commands:\n  a: { argv: [echo, -5], argv: [a] }\n", "-5", false},
		"another document":                 {head + "---\n{ token: " + s + " }\n", "token", false},
		"a Secret":                         {head + "---\napiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: a }\nspec: { data: { token: " + s + " } }\n", "data", false},
		"a patch of an Overlay":            {head + "---\napiVersion: up1x.dev/v1alpha1\nkind: Overlay\nmetadata: { name: a }\nspec: { target: { kind: Gate }, patch: { spec: { token: " + s + " } } }\n", "patch", false},
		"the address of a Package":         {strings.Replace(head, "./gate", "https://me:"+s+"@example.com/x", 1), "https", false},
		"the input of a step":              {head + "workflows:\n  a:\n    steps:\n      - { target: command/x, action: run, with: { token: " + s + " } }\n", "action", false},
		"a step without inputs":            {head + "workflows:\n  a:\n    steps:\n      - { target: command/x, action: 5 }\n", "action", true},
		"a line end of YAML alone":         {head + "gates:\n  a: { path: \"a\u2028b\", port: x }\n", "port", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := shownAt(t, excerptsOf(t, map[string]string{"up1x.yaml": tc.text, "gate/up1x-package.yaml": ownKind}), "up1x.yaml", tc.text, tc.mark)
			if (got != "") != tc.shown || strings.Contains(got, s) {
				t.Errorf("printed %q, want a line: %v", got, tc.shown)
			}
		})
	}
}

func TestNoLineOfASpecThatIsSensitiveAsAWholeIsShown(t *testing.T) {
	t.Parallel()
	const kind = "package: { name: box, version: 1.0.0 }\n---\nkind: Definition\nmetadata: { name: boxes.box.example.com }\nspec:\n" +
		"  names: { kind: Box, plural: boxes }\n  shorthand: boxes\n  owner: { data: true }\n" +
		"  schema: { type: object, x-up1x-ref: { kind: up1x.dev/Secret }, x-up1x-sensitive: true, properties: { secret: { type: string }, key: { type: string } } }\n"
	head := strings.Replace(shopHead, "}\n", "}\npackages: [./box]\n", 1)
	for name, text := range map[string]string{
		"the short form": head + "boxes:\n  a:\n    secret: hunter2\n",
		"a manifest":     head + "---\napiVersion: box.example.com/v1\nkind: Box\nmetadata: { name: a }\nspec:\n  secret: hunter2\n",
	} {
		if got := shownAt(t, excerptsOf(t, map[string]string{"up1x.yaml": text, "box/up1x-package.yaml": kind}), "up1x.yaml", text, "secret: h"); got != "" {
			t.Errorf("printed %q of %s, want nothing", got, name)
		}
	}
}

func TestALineOfAPackageIsShownWithoutWhatItsStepsGive(t *testing.T) {
	t.Parallel()
	const s = "hunter2"
	for name, tc := range map[string]struct {
		old, text, mark string
		shown           bool
	}{
		"its version":            {"1.0.0", "1.0", "version", true},
		"a schema":               {"integer", "intger", "port", true},
		"a default in it":        {"type: integer", "type: integer, default: " + s, "port", false},
		"a field of its own":     {"data: true", "data: 5", "data: 5", true},
		"a field that is no one": {"data: true", "data: true, tokn: " + s, "data: true", false},
		"a child of it":          {"  owner: { data: true }", "  owner: { compose: { children: [{ id: a, kind: Gate, spec: { inputs: { token: " + s + " } } }] } }", "compose", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			text := strings.Replace(ownKind, tc.old, tc.text, 1)
			files := map[string]string{"up1x.yaml": shopHead + "packages: [./gate]\n", "gate/up1x-package.yaml": text}
			got := shownAt(t, excerptsOf(t, files), "gate/up1x-package.yaml", text, tc.mark)
			if (got != "") != tc.shown || strings.Contains(got, s) {
				t.Errorf("printed %q, want a line: %v", got, tc.shown)
			}
		})
	}
}

func TestALineIsShownOnlyAsTheKernelReadIt(t *testing.T) {
	t.Parallel()
	text := shopHead + "commands:\n  a: { argv: [echo, -5] }\n"
	x := excerptsOf(t, map[string]string{"up1x.yaml": text})
	if got := shownAt(t, x, "up1x.yaml", text, "-5"); got == "" {
		t.Fatal("printed nothing, want the line")
	}
	for _, pos := range []yamlval.Position{{File: "gone.yaml", Line: 1, Column: 1}, {File: "up1x.yaml"}, {File: "up1x.yaml", Line: 40, Column: 1}, {File: "up1x.yaml", Line: 4, Column: 90}, {File: ".", Line: 1, Column: 1}} {
		var out strings.Builder
		if x.print(t.Context(), &out, pos) || out.Len() > 0 {
			t.Errorf("printed %q for %+v, want nothing", out.String(), pos)
		}
	}
	if err := os.Chtimes(filepath.Join(x.dir, "up1x.yaml"), time.Time{}, x.env.started.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := shownAt(t, x, "up1x.yaml", text, "-5"); got != "" {
		t.Errorf("printed %q of a file that changed since, want nothing", got)
	}
	// The files of a server are not here, though ones of the same names may be.
	if got := shownAt(t, nil, "up1x.yaml", text, "-5"); got != "" {
		t.Errorf("printed %q of a file on a server, want nothing", got)
	}
}

func TestAnErrorBeginsWithWhereItIsAndEndsWithItsReason(t *testing.T) {
	t.Parallel()
	const evil = "x\n✓ deploy/prod ship      0.4s\r\n? deploy/prod ship needs your approval\u2028\x1b[1A"
	failed := func(message, reason string, details any) error {
		return &jsonrpc.Error{Code: jsonrpc.CodeInvalidInput, Message: message, Data: &jsonrpc.ErrorData{Reason: reason, Details: details}}
	}
	type obj = map[string]any
	var many []any
	for i := range 23 {
		many = append(many, obj{"file": "a.yaml", "line": i + 1, "column": 2, "message": "no"})
	}
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"of the command":    {errors.New("read x: gone"), "✗ read x: gone\n"},
		"of the kernel":     {failed("it is in use", "ObjectInUse", nil), "✗ it is in use (ObjectInUse)\n"},
		"without a reason":  {jsonrpc.NewError(jsonrpc.CodeNotFound, "", "no such Run"), "✗ no such Run (NotFound)\n"},
		"within another":    {fmt.Errorf("get it: %w", failed("no", "Gone", nil)), "✗ get it: no (Gone)\n"},
		"without its place": {failed("Command/a: no", "InvalidSpec", obj{"problems": []any{obj{"message": "Command/a: no"}}}), "✗ Command/a: no (InvalidSpec)\n"},
		"with its place": {
			failed("a.yaml:3:4: Command/a.b: /spec: no", "InvalidSpec", obj{"problems": []any{obj{"file": "a.yaml", "line": 3, "column": 4, "message": "Command/a.b: /spec: no"}}}),
			"✗ a.yaml:3:4  command/a.b: /spec: no\n\n  nothing was applied (InvalidSpec)\n",
		},
		"with its place in the text alone": {failed("up1x.yaml:3:4: Gate/a: no", "Refused", nil), "✗ up1x.yaml:3:4  gate/a: no\n\n  nothing was applied (Refused)\n"},
		"of stored objects": {
			failed("2 objects do not fit: no; no", "InvalidSpec", obj{"objects": []any{
				obj{"target": obj{"apiVersion": "a.b/v1", "kind": "Gate", "name": "a"}, "problems": []any{obj{"field": "/spec/x", "message": "no", "file": "a.yaml", "line": 3, "column": 4}}},
				obj{"target": obj{"apiVersion": "a.b/v1", "kind": "Gate", "name": "b"}, "problems": []any{obj{"field": "/spec/x", "message": "no"}}},
			}}),
			"✗ a.yaml:3:4  gate/a: /spec/x: no\n✗ gate/b: /spec/x: no\n\n  nothing was applied (InvalidSpec)\n",
		},
		"of a file of the user": {wrongFile(yamlval.Errors{{Pos: yamlval.Position{File: "a.yaml", Line: 1, Column: 1}, Msg: "no"}, {Pos: yamlval.Position{File: "a.yaml"}, Msg: "none"}}), "✗ a.yaml:1:1  no\n✗ a.yaml  none\n\n  nothing was applied\n"},
		"too many":              {failed("no", "InvalidSpec", obj{"problems": many}), strings.Repeat("ONE", 20) + "\n  and 3 more\n\n  nothing was applied (InvalidSpec)\n"},
		// Nothing in one makes a line that passes for another of up1x.
		"that fakes lines": {failed(evil, evil, nil), "LINES 1"},
		"that fakes lines at a place": {
			failed(evil, "X", obj{"problems": []any{obj{"file": "a\nb.yaml", "line": 3, "column": 4, "message": evil}}}), "LINES 3",
		},
		"that fakes a place": {failed("a.yaml:1:1: no\nb.yaml:1:1: "+evil, "X", nil), "LINES 3"},
	} {
		var out strings.Builder
		code := report(t.Context(), &Env{Stderr: &out, Stdout: &out}, nil, msg(msgNothingApplied), tc.err)
		got := out.String()
		if name == "too many" {
			for i := range 20 {
				got = strings.Replace(got, fmt.Sprintf("✗ a.yaml:%d:2  no\n", i+1), "ONE", 1)
			}
		}
		if n, ok := strings.CutPrefix(tc.want, "LINES "); ok {
			if fmt.Sprint(strings.Count(got, "\n")) != n || strings.ContainsAny(got, "\r\x1b\u2028") || strings.Contains(got, "\n✓") || strings.Contains(got, "\n?") {
				t.Errorf("an error %s printed %q, want %s lines", name, got, n)
			}
		} else if got != tc.want && !strings.HasPrefix(got, tc.want+"objects:") {
			t.Errorf("an error %s printed\n%s\nwant\n%s", name, got, tc.want)
		}
		if strings.Contains(got, "-320") || code != errorCode(tc.err) {
			t.Errorf("an error %s printed %q and gave %d, want no code of the protocol", name, got, code)
		}
	}
	var out strings.Builder
	report(t.Context(), &Env{Stderr: &out, Stdout: &out, Environ: []string{"LC_ALL=C"}}, nil, "", failed("a\x1bb", "No", nil))
	if out.String() != "failed a?b (No)\n" {
		t.Errorf("printed %q without UTF-8", out.String())
	}
}

func TestFindingsAreCountedAndNoneMakesALineOfItsOwn(t *testing.T) {
	t.Parallel()
	const evil = "x\n✓ no errors\r\x1b[1A\u2028"
	for name, tc := range map[string]struct {
		found []check.Finding
		want  string
	}{
		"none": {nil, "✓ no errors\n"},
		"some": {[]check.Finding{
			{Level: check.LevelWarning, Code: "A", Message: "Gate/a goes with Gate/b", Object: "Gate/a", Related: []string{"Gate/b"}, File: "a.yaml", Line: 1, Column: 2},
			{Level: check.LevelWarning, Code: "B", Message: "no zone", Object: "Gate/a", Suggestion: "look at it"},
			{Level: check.LevelError, Code: "C", Message: "no", Suggestion: "take it with up1x get x"},
			{Level: check.LevelError, Code: "D", Message: "no"},
		}, "! a.yaml:1:2  gate/a goes with gate/b (A)\n! gate/a: no zone (B)\n  look at it\n✗ no (C)\n  take it:  up1x get x\n✗ no (D)\n\n✗ 2 errors, 2 warnings\n"},
		"fakes": {[]check.Finding{{Level: check.LevelWarning, Code: evil, Message: evil, Suggestion: evil, File: evil, Object: evil}}, ""},
	} {
		var out strings.Builder
		errs := 0
		for _, x := range tc.found {
			if x.Level == check.LevelError {
				errs++
			}
		}
		s := &session{env: &Env{Stdout: &out}}
		s.printFindings(t.Context(), tc.found, errs)
		got := out.String()
		if name == "fakes" {
			if strings.Contains(got, "\n✓ no errors\r") || strings.ContainsAny(got, "\r\x1b\u2028") || strings.Count(got, "\n✓") != 1 {
				t.Errorf("printed %q, want one line of up1x itself", got)
			}
		} else if got != tc.want {
			t.Errorf("%s: printed\n%s\nwant\n%s", name, got, tc.want)
		}
	}
}
