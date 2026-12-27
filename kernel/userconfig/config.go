package userconfig

import (
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/value"
	"github.com/up1x/up1x/kernel/yamlval"
	"github.com/up1x/up1x/spec"
)

// configFile is the file of the configuration that the user writes.
const configFile = "config.yaml"

// localPlaces are the places of this machine that sudo.nopasswd is meant
// for: the machine itself, and the Host that the exec plugin brings for it.
// A remote Host says so in its own spec, as its name may stand for another
// machine in each workspace.
var localPlaces = []string{"local", "host/local"}

// LocalPlaces returns the places that stand for this machine: local, for an
// action that names no place, and host/local.
func LocalPlaces() []string { return slices.Clone(localPlaces) }

// DefaultRunAs is the user that a kernel running as root runs plugins as,
// unless runAs names another.
const DefaultRunAs = "nobody"

var configSchema = sync.OnceValues(func() (*schema.Schema, error) {
	doc, err := value.Decode(spec.ConfigSchema())
	if err != nil {
		return nil, fmt.Errorf("schema of %s: %w", configFile, err)
	}
	s, err := schema.Compile(doc)
	if err != nil {
		return nil, fmt.Errorf("schema of %s: %w", configFile, err)
	}
	return s, nil
})

// Config is the configuration a user writes in config.yaml.
type Config struct {
	// EnvAllow are the names of the environment variables that the kernel
	// keeps and passes to plugins that run the user's own programs.
	EnvAllow []string
	// OfficialSources are the paths, with every symbolic link resolved, of
	// working copies of the up1x repository, inside which a local Package
	// may use a group under up1x.dev.
	OfficialSources []string
	// SudoNopasswd are the places, such as local or host/local, where
	// raising privileges takes no password, in every workspace.
	SudoNopasswd []string
	// AllowRoot lets the kernel run as root.
	AllowRoot bool
	// RunAs is the user, by name or numeric id, that a kernel running as
	// root runs plugins and actions with privilege user as; empty means
	// DefaultRunAs. See RunAsUser.
	RunAs string
	// Contexts are the servers that the user reaches, by name, and Workspaces
	// the name of the context of each workspace that has one, by the real path
	// of its folder.
	Contexts   []Context
	Workspaces map[string]string
	// Trust are the workspaces that the user trusts without being asked.
	Trust []TrustRule
	// Serve are the settings of up1x serve.
	Serve Serve
	// Warnings are what the configuration holds that up1x accepts but
	// doubts, one sentence each.
	Warnings []string
}

// Config reads config.yaml in the folder. A missing file is an empty
// configuration. Problems in the file are returned together as a
// yamlval.Errors.
func (f *Folder) Config() (*Config, error) {
	data, err := f.read(configFile)
	if isNotExist(err) {
		return &Config{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the user configuration: %w", err)
	}
	return parseConfig(filepath.Join(f.path, configFile), data)
}

// parseConfig reads data, the content of the configuration file name.
func parseConfig(name string, data []byte) (*Config, error) {
	docs, err := yamlval.Parse(name, data)
	if err != nil {
		return nil, err
	}
	if len(docs) == 0 {
		return &Config{}, nil
	}
	var errs yamlval.Errors
	for _, d := range docs[1:] {
		errs.Add(d.Position(""), configFile+" holds one document")
	}
	d := &docs[0]
	m := maps.Clone(d.Value)
	s, err := configSchema()
	if err != nil {
		return nil, err
	}
	if err := s.Validate(m); err != nil {
		ve, ok := errors.AsType[*schema.ValidationError](err)
		if !ok {
			return nil, err
		}
		for _, p := range ve.Problems {
			errs.Add(d.Position(p.Pointer), p.Message)
		}
	}
	if len(errs) > 0 {
		errs.Sort()
		return nil, errs
	}
	var raw struct {
		Env struct {
			Allow []string `json:"allow"`
		} `json:"env"`
		Dev struct {
			OfficialSources []string `json:"officialSources"`
		} `json:"dev"`
		Sudo struct {
			Nopasswd []string `json:"nopasswd"`
		} `json:"sudo"`
		AllowRoot bool   `json:"allowRoot"`
		RunAs     string `json:"runAs"`
		Contexts  map[string]struct {
			URL    string `json:"url"`
			CAFile string `json:"caFile"`
		} `json:"contexts"`
		Workspaces map[string]string `json:"workspaces"`
		Serve      Serve             `json:"serve"`
		Trust      []TrustRule       `json:"trust"`
	}
	if err := value.UnmarshalValue(m, &raw); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	c := &Config{EnvAllow: raw.Env.Allow, SudoNopasswd: raw.Sudo.Nopasswd, AllowRoot: raw.AllowRoot, RunAs: raw.RunAs, Serve: raw.Serve}
	add := func(at string, err error) {
		if err != nil {
			errs.Add(d.Position(at), strings.TrimPrefix(at, "/")+": "+err.Error())
		}
	}
	c.Trust = checkTrustRules(raw.Trust, add)
	add("/serve/tlsCert", absolute(raw.Serve.TLSCert))
	add("/serve/tlsKey", absolute(raw.Serve.TLSKey))
	for _, name := range slices.Sorted(maps.Keys(raw.Contexts)) {
		x := raw.Contexts[name]
		add("/contexts/"+name+"/url", CheckURL(x.URL))
		add("/contexts/"+name+"/caFile", absolute(x.CAFile))
		c.Contexts = append(c.Contexts, Context{Name: name, URL: strings.TrimSuffix(x.URL, "/"), CAFile: x.CAFile})
	}
	for _, p := range slices.Sorted(maps.Keys(raw.Workspaces)) {
		at := string(jsontext.Pointer("/workspaces").AppendToken(p))
		add(at, absolute(p))
		if _, ok := raw.Contexts[raw.Workspaces[p]]; !ok {
			errs.Add(d.Position(at), fmt.Sprintf("workspaces names the context %q, which contexts does not have", raw.Workspaces[p]))
		}
		if c.Workspaces == nil {
			c.Workspaces = map[string]string{}
		}
		if dir, err := filepath.EvalSymlinks(p); err == nil {
			// One that is not there, such as on a disk that is not mounted, has
			// no commands either.
			c.Workspaces[dir] = raw.Workspaces[p]
		}
	}
	for _, p := range raw.Sudo.Nopasswd {
		if !slices.Contains(localPlaces, p) {
			c.Warnings = append(c.Warnings, fmt.Sprintf(
				"sudo.nopasswd lists %s, which may stand for another machine in each workspace; it is meant for local and host/local, and a remote Host says nopasswd in its own spec", p))
		}
	}
	for i, p := range raw.Dev.OfficialSources {
		resolved, msg := officialSource(p)
		if msg != "" {
			errs.Add(d.Position(fmt.Sprintf("/dev/officialSources/%d", i)), msg)
			continue
		}
		c.OfficialSources = append(c.OfficialSources, resolved)
	}
	if len(errs) > 0 {
		errs.Sort()
		return nil, errs
	}
	return c, nil
}

// officialSource returns the resolved path of p, an item of
// dev.officialSources, or why it cannot be one.
func officialSource(p string) (resolved, problem string) {
	if !filepath.IsAbs(p) {
		return "", fmt.Sprintf("official source %q must be an absolute path", p)
	}
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", fmt.Sprintf("official source %q cannot be used: %v", p, err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Sprintf("official source %q cannot be used: %v", p, err)
	}
	if !info.IsDir() {
		return "", fmt.Sprintf("official source %q is not a folder", p)
	}
	return resolved, ""
}

// RunAsUser returns the user that a kernel running as root runs plugins
// and actions with privilege user as: runAs, or DefaultRunAs.
func (c *Config) RunAsUser() string {
	if c.RunAs == "" {
		return DefaultRunAs
	}
	return c.RunAs
}

// DevMode reports whether official sources are configured, the mode for
// developing the official plugins, of which every command warns.
func (c *Config) DevMode() bool {
	return len(c.OfficialSources) > 0
}

// OfficialSource reports whether the folder dir, once its symbolic links
// are resolved, is one of the official sources or inside one. Paths are
// compared one element at a time, so /x/up1x-other is not inside /x/up1x.
func (c *Config) OfficialSource(dir string) bool {
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(c.OfficialSources, func(src string) bool {
		return within(src, resolved)
	})
}

// within reports whether the clean absolute path p is base or below it,
// compared one path element at a time.
func within(base, p string) bool {
	if p == base || base == string(filepath.Separator) {
		return true
	}
	return strings.HasPrefix(p, base+string(filepath.Separator))
}
