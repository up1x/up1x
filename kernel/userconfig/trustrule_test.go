package userconfig_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestATrustRuleCoversTheFoldersAndPackagesItNames(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	for _, dir := range []string{"work/shop/api", "work/[a]", "other", "real/x"} {
		if err := os.MkdirAll(filepath.Join(home, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(home, "real"), filepath.Join(home, "link")); err != nil {
		t.Fatal(err)
	}
	exec, flow, other := "github.com/up1x/up1x//plugins/exec", "github.com/up1x/up1x//plugins/flow", "git+https://github.com/up1x/up1x"
	for _, tc := range []struct {
		rule, dir string
		sources   []string
		want      bool
	}{
		{"path: ~/work/shop", "work/shop", []string{other}, true},
		{"path: ~/work/shop/", "work/shop", nil, true},
		{"path: ~/work/shop", "work/shop/api", nil, false},
		{"path: ~/work/*", "work/shop", nil, true},
		{"path: ~/work/*", "work/shop/api", nil, false},
		{"path: ~/work/*", "work", nil, false},
		{"path: ~/work/**", "work/shop/api", nil, true},
		{"path: ~/work/**", "work", nil, true},
		{"path: ~/work/**", "other", nil, false},
		{"path: " + home + "/work/**", "work/shop", nil, true},
		// The path of a workspace has no symbolic links.
		{"path: ~/link/x", "link/x", nil, true},
		{"path: ~/link/*", "real/x", nil, true},
		{`path: '~/work/\[a\]'`, "work/[a]", nil, true},
		{"path: ~/work/**, packages: ['github.com/up1x/up1x//**']", "work/shop", []string{exec, flow}, true},
		{"path: ~/work/**, packages: ['github.com/up1x/up1x//**']", "work/shop", nil, true},
		{"path: ~/work/**, packages: ['github.com/up1x/up1x//**']", "work/shop", []string{exec, "github.com/evil/up1x//plugins/exec"}, false},
		{"path: ~/work/**, packages: ['github.com/up1x/up1x//**']", "work/shop", []string{other}, false},
		{"path: ~/work/**, packages: ['github.com/up1x/up1x//**']", "work/shop", []string{"github.com/up1x/up1x-evil//plugins/exec"}, false},
		{"path: ~/work/**, packages: [" + exec + ", " + flow + "]", "work/shop", []string{flow}, true},
		{"path: ~/work/**, packages: []", "work/shop", []string{flow}, false},
	} {
		c, err := folder(t, "trust: [{ name: r, "+tc.rule+", allow: true }]\n").Config()
		if err != nil {
			t.Errorf("%s: %v", tc.rule, err)
			continue
		}
		if got := c.TrustedBy(filepath.Join(home, tc.dir), tc.sources); (got == "r") != tc.want {
			t.Errorf("a rule with %s covers %s with %v: %q, want %t", tc.rule, tc.dir, tc.sources, got, tc.want)
		}
	}
}

func TestATrustRuleThatIsWrongIsAnErrorAtItsLine(t *testing.T) {
	const good = "trust:\n  - { name: a, path: /srv/a, allow: true }\n"
	for _, tc := range []struct{ rule, want string }{
		{"{ name: b, path: work/b, allow: true }", "write an absolute path"},
		{"{ name: b, path: ./b, allow: true }", "write an absolute path"},
		{"{ name: b, path: '~other/b', allow: true }", "write an absolute path"},
		{"{ name: b, path: '/srv/[b', allow: true }", "not a valid pattern"},
		{"{ name: b, path: /srv/b, packages: ['[x'], allow: true }", "not a valid pattern"},
		{"{ name: a, path: /srv/b, allow: true }", "another rule has this name"},
		{"{ name: b, path: /srv/b, allow: false }", "must be true"},
		{"{ name: b, path: /srv/b }", "allow"},
		{"{ path: /srv/b, allow: true }", "name"},
		{"{ name: b, path: /srv/b, deny: true, allow: true }", "deny"},
	} {
		errs := configErrors(t, folder(t, good+"  - "+tc.rule+"\n"))
		if len(errs) != 1 || errs[0].Pos.Line != 3 || !strings.Contains(errs[0].Msg, tc.want) {
			t.Errorf("%s = %v, want one error at line 3 with %q", tc.rule, errs, tc.want)
		}
	}
}
