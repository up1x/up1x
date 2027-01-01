package plugins

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestAPluginThatIsNotNamedOrNotThereIsAMistakeInTheCall(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		args []string
		want string
	}{
		"no name":         {nil, "needs the name of a plugin of up1x: events, exec, http, runtime"},
		"an unknown name": {[]string{"nothing"}, `no plugin "nothing"`},
		"one without":     {[]string{"flow"}, `no plugin "flow"`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var stderr strings.Builder
			if code := Run("0.1.0", tt.args, &stderr); code != 2 || !strings.Contains(stderr.String(), tt.want) {
				t.Errorf("Run = %d %q, want 2 and %q", code, stderr.String(), tt.want)
			}
		})
	}
}

func TestNoPluginImportsTheKernel(t *testing.T) {
	t.Parallel()
	const kernel = "github.com/up1x/up1x/kernel"
	files := 0
	err := filepath.WalkDir(".", func(p string, _ fs.DirEntry, err error) error {
		if err != nil || filepath.Ext(p) != ".go" {
			return err
		}
		files++
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range f.Imports {
			if path, _ := strconv.Unquote(imp.Path.Value); path == kernel || strings.HasPrefix(path, kernel+"/") {
				t.Errorf("%s imports %s; a plugin talks to the kernel over its protocol only", p, path)
			}
		}
		return nil
	})
	if err != nil || files < 20 {
		t.Errorf("read %d files, %v", files, err)
	}
}
