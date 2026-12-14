package catalog_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

// The kernel knows no kind of the official plugins: it has no code for any
// of them and works with general mechanisms only. These are what it must
// not know.
var (
	officialGroups = []string{"runtime.up1x.dev", "events.up1x.dev", "flow.up1x.dev", "exec.up1x.dev", "http.up1x.dev", "artifact.up1x.dev"}
	officialKinds  = []string{"Service", "Network", "Volume", "Source", "Trigger", "Workflow", "Host", "Command", "HttpApi", "Artifact"}
	domainWords    = []string{"lampu", "invoice"}
	pluginModules  = "github.com/up1x/up1x/plugins"
	// officialInterfaces are the Interfaces the kernel brings as data from
	// spec, whose groups its code never names. Only the secret source is
	// named, since the kernel resolves Secrets through it.
	officialInterfaces = []string{"connection", "notify", "statestore"}
)

// namesInterface reports whether the string literal s names the group of
// the official Interface name: in full, or as the start of a group the
// code completes with the group of the kernel.
func namesInterface(s, name string) bool {
	return s == name || strings.HasSuffix(s, name+".") || strings.Contains(s, name+".up1x.dev")
}

// knowledge returns what the Go files under dir, other than tests, know of
// the official plugins and of a domain, one line per finding.
func knowledge(t *testing.T, dir string) []string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" && p != dir {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		found = append(found, fileKnowledge(t, p, filepath.ToSlash(rel))...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// fileKnowledge returns the findings in the Go file at p, named rel.
func fileKnowledge(t *testing.T, p, rel string) []string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, p, nil, parser.ParseComments)
	if err != nil {
		t.Fatalf("parse %s: %v", rel, err)
	}
	var found []string
	at := func(pos token.Pos, what string) {
		found = append(found, rel+":"+strconv.Itoa(fset.Position(pos).Line)+": "+what)
	}
	for _, imp := range f.Imports {
		path, _ := strconv.Unquote(imp.Path.Value)
		if path == pluginModules || strings.HasPrefix(path, pluginModules+"/") {
			at(imp.Pos(), "imports "+path)
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		s, err := strconv.Unquote(lit.Value)
		if err != nil {
			return true
		}
		for _, g := range officialGroups {
			if strings.Contains(s, g) {
				at(lit.Pos(), "names group "+g)
			}
		}
		if slices.Contains(officialKinds, s) {
			at(lit.Pos(), "names kind "+s)
		}
		for _, name := range officialInterfaces {
			if namesInterface(s, name) {
				at(lit.Pos(), "names Interface "+name)
			}
		}
		return true
	})
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	for i, line := range strings.Split(strings.ToLower(string(data)), "\n") {
		for _, w := range domainWords {
			if strings.Contains(line, w) {
				found = append(found, rel+":"+strconv.Itoa(i+1)+": speaks of "+w)
			}
		}
	}
	return found
}

func TestKernelKnowsNoOfficialPluginOrDomain(t *testing.T) {
	t.Parallel()
	if found := knowledge(t, ".."); len(found) > 0 {
		t.Errorf("the kernel knows what it must not:\n%s", strings.Join(found, "\n"))
	}
}

func TestBlindnessCheckFindsKnowledge(t *testing.T) {
	t.Parallel()
	want := []string{
		"knows.go:4: imports github.com/up1x/up1x/plugins/exec",
		"knows.go:8: names group exec.up1x.dev",
		"knows.go:11: names kind Host",
		"knows.go:19: names Interface statestore",
		"knows.go:20: names Interface notify",
		"knows.go:14: speaks of invoice",
	}
	if diff := cmp.Diff(want, knowledge(t, filepath.Join("testdata", "blind", "knows"))); diff != "" {
		t.Errorf("findings (-want +got):\n%s", diff)
	}
	if found := knowledge(t, filepath.Join("testdata", "blind", "blind")); len(found) > 0 {
		t.Errorf("a general mechanism counts as knowledge:\n%s", strings.Join(found, "\n"))
	}
}
