package userconfig

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
)

// TrustRule is an item of trust: workspaces that the user trusts without being
// asked.
type TrustRule struct {
	Name string `json:"name"`
	// Path is a glob of the folders of the workspaces.
	Path string `json:"path"`
	// Packages are globs of the addresses of Packages, one of which each Package
	// of the workspace has to match; nil takes any.
	Packages []string `json:"packages"`
	// Allow is true, as config.schema.json wants it.
	Allow bool `json:"allow"`
}

// resolve checks the globs of r, and makes that of the path absolute, with the
// symbolic links before its first wildcard resolved, as the path of a workspace is.
func (r *TrustRule) resolve() error {
	p := r.Path
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		p = literal(home) + "/" + rest
	}
	if !filepath.IsAbs(p) {
		return fmt.Errorf("path %q is relative; write an absolute path, or one that starts with ~/", r.Path)
	}
	if !doublestar.ValidatePattern(p) {
		return fmt.Errorf("path %q is not a valid pattern", r.Path)
	}
	for _, g := range r.Packages {
		if !doublestar.ValidatePattern(g) {
			return fmt.Errorf("packages has %q, which is not a valid pattern", g)
		}
	}
	base, pattern := doublestar.SplitPattern(p)
	if !strings.ContainsAny(pattern, `*?[{\`) {
		if resolved, err := filepath.EvalSymlinks(filepath.Join(base, pattern)); err == nil {
			r.Path = literal(resolved)
			return nil
		}
	}
	if resolved, err := filepath.EvalSymlinks(base); err == nil {
		base = resolved
	}
	r.Path = strings.TrimSuffix(literal(base), "/") + "/" + strings.TrimSuffix(pattern, "/")
	return nil
}

// literal returns the glob that matches p alone.
func literal(p string) string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`, `]`, `\]`, `{`, `\{`, `}`, `\}`).Replace(p)
}

// TrustedBy returns the name of the first rule under trust that covers the
// workspace in dir, whose Packages come from sources, or "" when none does.
// The sources are addresses without a version.
func (c *Config) TrustedBy(dir string, sources []string) string {
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return ""
	}
	for _, r := range c.Trust {
		if ok, _ := doublestar.Match(r.Path, dir); !ok {
			continue
		}
		if r.Packages != nil && slices.ContainsFunc(sources, func(s string) bool {
			return !slices.ContainsFunc(r.Packages, func(g string) bool {
				ok, _ := doublestar.Match(g, s)
				return ok
			})
		}) {
			continue
		}
		return r.Name
	}
	return ""
}

// checkTrustRules returns the rules as resolve makes them, and tells add what is
// wrong with each.
func checkTrustRules(rules []TrustRule, add func(at string, err error)) []TrustRule {
	names := map[string]bool{}
	for i := range rules {
		at := fmt.Sprintf("/trust/%d", i)
		if names[rules[i].Name] {
			add(at+"/name", errors.New("another rule has this name"))
		}
		names[rules[i].Name] = true
		add(at+"/path", rules[i].resolve())
	}
	return rules
}
