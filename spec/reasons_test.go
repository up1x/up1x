package spec_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// reason is the form of a reason, which tells it from a message.
var reason = regexp.MustCompile(`^[A-Z][A-Za-z]+$`)

// TestEveryReasonIsInTheSpec finds the reasons that the code gives, and the types
// of the conditions that the kernel writes, and looks for each as `Reason` in the
// text of the spec.
func TestEveryReasonIsInTheSpec(t *testing.T) {
	var spec strings.Builder
	for _, pattern := range []string{"*.md", "*/*.md"} {
		files, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range files {
			data, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			spec.Write(data)
		}
	}
	var sources []string
	for _, dir := range []string{"cmd", "kernel", "sdk", "plugins"} {
		err := filepath.WalkDir(filepath.Join("..", dir), func(name string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && slices.Contains([]string{"testplugin", "kerneltest", "testdata"}, d.Name()) {
				return fs.SkipDir
			}
			if strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") {
				sources = append(sources, name)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	found := reasonsIn(t, sources)
	if len(found) < 100 {
		t.Errorf("found %d reasons only: the code writes them in another way now", len(found))
	}
	for r, at := range found {
		if !strings.Contains(spec.String(), "`"+r+"`") {
			t.Errorf("%s: the reason %s is not in the spec", at, r)
		}
	}
}

// TestAReasonIsFoundHoweverItIsWritten keeps reasonsIn from missing one.
func TestAReasonIsFoundHoweverItIsWritten(t *testing.T) {
	file := filepath.Join(t.TempDir(), "x.go")
	src := `package x
const ReasonNamed = "Named"
const ConditionTyped = "Typed"
const ConditionNot ConditionStatus = "Unknown"
func fail(code int, reason, msg string) error { return nil }
func f() {
	_ = T{Reason: "InField", Message: "NotOne"}
	_ = fail(1, "AsArgument", "NotOne")
	reason, other := "Assigned", "NotOne"
	e.Reason = "InMember"
	if e.Reason == "Compared" {}
}`
	if err := os.WriteFile(file, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	var got []string
	for r := range reasonsIn(t, []string{file}) {
		got = append(got, r)
	}
	slices.Sort(got)
	if want := []string{"AsArgument", "Assigned", "InField", "InMember", "Named", "Typed"}; !slices.Equal(got, want) {
		t.Errorf("reasons = %v, want %v", got, want)
	}
}

// reasonsIn returns the reasons that the files give, each with a place: the
// constants named Reason and Condition, and the literals that go into what is
// called reason, a field, a variable or a parameter.
func reasonsIn(t *testing.T, files []string) map[string]string {
	t.Helper()
	fset := token.NewFileSet()
	var parsed []*ast.File
	// params holds, by the name of a function, which of its parameters is reason.
	params := map[string]int{}
	for _, name := range files {
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		parsed = append(parsed, f)
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok {
				if i := slices.Index(paramNames(fn), "reason"); i >= 0 {
					params[fn.Name.Name] = i
				}
			}
		}
	}
	found := map[string]string{}
	add := func(e ast.Expr) {
		lit, ok := e.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return
		}
		if s, err := strconv.Unquote(lit.Value); err == nil && reason.MatchString(s) {
			found[s] = fset.Position(lit.Pos()).String()
		}
	}
	for _, f := range parsed {
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.ValueSpec:
				if lastName(n.Type) == "ConditionStatus" {
					return true
				}
				for i, name := range n.Names {
					if i < len(n.Values) && (strings.HasPrefix(name.Name, "Condition") || isReason(name)) {
						add(n.Values[i])
					}
				}
			case *ast.KeyValueExpr:
				if isReason(n.Key) {
					add(n.Value)
				}
			case *ast.AssignStmt:
				for i, l := range n.Lhs {
					if i < len(n.Rhs) && isReason(l) {
						add(n.Rhs[i])
					}
				}
			case *ast.CallExpr:
				if i, ok := params[lastName(n.Fun)]; ok && i < len(n.Args) {
					add(n.Args[i])
				}
			}
			return true
		})
	}
	return found
}

func paramNames(fn *ast.FuncDecl) []string {
	var names []string
	for _, field := range fn.Type.Params.List {
		for _, name := range field.Names {
			names = append(names, name.Name)
		}
	}
	return names
}

// isReason reports whether e is called a reason.
func isReason(e ast.Expr) bool {
	name := lastName(e)
	return name == "reason" || strings.HasPrefix(name, "Reason") || strings.HasPrefix(name, "reason")
}

// lastName returns x of x and of a.x.
func lastName(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return e.Sel.Name
	}
	return ""
}
