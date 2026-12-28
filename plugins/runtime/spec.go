package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/up1x/up1x/sdk"
)

// configMacro stands, in command and env, for the path of the config file.
const configMacro = "{config}"

// dockerOnly are the fields that only a container has.
var dockerOnly = []string{"image", "build", "entrypoint", "ports", "healthcheck", "labels", "networks", "volumes"}

// validate says what of the spec of the Service o its backend does not
// take.
func validate(o *sdk.Object) []sdk.Problem {
	spec := o.Spec
	backend, system := placeOf(spec)
	has := func(k string) bool { _, ok := spec[k]; return ok }
	var out []sdk.Problem
	refuse := func(field, why string) {
		out = append(out, sdk.Problem{Field: "/spec/" + field, Message: why})
	}
	managed := backend == backendLaunchd || backend == backendSystemd
	refuseSecrets(spec, backend, managed, refuse)
	if system && !managed {
		refuse("scope", "scope system needs backend launchd or systemd")
	}
	if has("user") && backend != backendDocker && (!managed || !system) {
		refuse("user", "a service of the user runs as the user; user needs scope system")
	}
	if u, _ := spec["user"].(string); managed && strings.Contains(u, ":") {
		refuse("user", "a service takes a user without a group")
	}
	if backend == backendDocker {
		if !has("image") && !has("build") {
			refuse("image", "backend docker needs image or build")
		}
		if has("config") {
			refuse("config", "backend docker takes a file as a bind in volumes")
		}
		return out
	}
	for _, k := range dockerOnly {
		if has(k) {
			refuse(k, "only backend docker has "+k)
		}
	}
	argv := stringsOf(spec["command"])
	switch {
	case len(argv) == 0 || argv[0] == "":
		refuse("command", "backend "+backend+" needs a command, the program and its arguments")
	case system && !filepath.IsAbs(argv[0]):
		refuse("command", "scope system needs the absolute path of the program")
	case managed && strings.Contains(argv[0], "/") && !filepath.IsAbs(argv[0]):
		refuse("command", "a service does not run in the workspace, so its program is a name found in the PATH or an absolute path")
	}
	if c := mapOf(spec["config"]); c != nil {
		path, _ := c["path"].(string)
		switch {
		case system && path == "":
			refuse("config", "scope system needs config.path, as a daemon of the machine cannot read the folders of the user")
		case !system && path != "":
			refuse("config/path", "config.path needs scope system; the config of a service of the user is kept with the store, and "+configMacro+" stands for its path")
		case path != filepath.Clean(path) && path != "":
			refuse("config/path", "config.path has a part that is empty, . or ..")
		}
	}
	return out
}

// refuseSecrets refuses what of the secrets of spec the backend, managed or not, does not take.
func refuseSecrets(spec map[string]any, backend string, managed bool, refuse func(field, why string)) {
	if _, ok := spec["secrets"]; ok && managed {
		// The values would stay in the file of the service.
		refuse("secrets", "backend "+backend+" does not support secrets yet; docker and process do")
	}
	for _, name := range sortedKeys(mapOf(spec["secrets"])) {
		if _, both := mapOf(spec["env"])[name]; both {
			refuse("secrets/"+name, name+" is in env too; write it in one of them")
		}
		if backend == backendDocker && (strings.HasPrefix(name, "DOCKER_") || name == "HOME" || name == "PATH") {
			// The docker program gets the values in its own environment.
			refuse("secrets/"+name, "the docker program reads "+name+" itself, so it cannot be one of secrets")
		}
	}
}

// configFile is the config file of a Service.
type configFile struct {
	// name is the name of the file in the workspace, and path where it is
	// written for scope system.
	name, path string
	digest     string
	data       []byte
}

// readConfig returns the config file of r.Object, or nil when it has none.
func (p *plugin) readConfig(ctx context.Context, r *sdk.Request) (*configFile, error) {
	c := mapOf(r.Object.Spec["config"])
	if c == nil {
		return nil, nil
	}
	file := mapOf(c["file"])
	path, _ := file["path"].(string)
	sum, _ := file["digest"].(string)
	data, err := p.blob(ctx, r, sum)
	if err != nil {
		return nil, err
	}
	dest, _ := c["path"].(string)
	return &configFile{name: filepath.Base(path), path: dest, digest: sum, data: data}, nil
}

// secretEnv returns the variables of spec.secrets as KEY=value, sorted, with the values
// that the Secrets hold now.
func (p *plugin) secretEnv(ctx context.Context, r *sdk.Request) ([]string, error) {
	secrets := mapOf(r.Object.Spec["secrets"])
	var out []string
	for _, name := range sortedKeys(secrets) {
		ref, ok := sdk.SecretRefOf(secrets[name])
		if !ok {
			return nil, &sdk.Error{Code: sdk.CodeInvalidInput, Reason: "InvalidSpec", Message: "secrets." + name + " is not {secret, key}"}
		}
		v, err := p.secret(ctx, r, ref)
		if err != nil {
			return nil, err
		}
		if strings.ContainsRune(v, 0) {
			// Before anything that runs is stopped for it.
			return nil, &sdk.Error{Code: sdk.CodeInvalidInput, Reason: "InvalidInput", Message: "the value of " + name + " holds a NUL byte, which no environment variable can"}
		}
		out = append(out, name+"="+v)
	}
	return out, nil
}

// command returns the program of o with its arguments, and its variables as
// KEY=value, sorted, with config, when not empty, in place of configMacro.
func command(o *sdk.Object, config string) (argv, env []string) {
	put := func(v string) string {
		if config == "" {
			return v
		}
		return strings.ReplaceAll(v, configMacro, config)
	}
	for _, a := range stringsOf(o.Spec["command"]) {
		argv = append(argv, put(a))
	}
	vars := mapOf(o.Spec["env"])
	for _, k := range sortedKeys(vars) {
		env = append(env, k+"="+put(fmt.Sprint(vars[k])))
	}
	return argv, env
}

// ofAgent returns env, whose variables are KEY=value, with the mark of a program that comes
// from an agent in place of what the spec says of that variable. It counts for nothing in
// what tells whether a program is to run again: who has it run may change with each Run.
func ofAgent(env []string) []string {
	const mark = sdk.AgentEnv + "="
	return append(slices.DeleteFunc(slices.Clone(env), func(kv string) bool { return strings.HasPrefix(kv, mark) }), mark+"1")
}

// digest returns a digest of the lists, which tells apart each list and
// each of their values.
func digest(lists ...[]string) string {
	h := sha256.New()
	for _, l := range lists {
		_, _ = fmt.Fprintf(h, "%q\n", l)
	}
	return hex.EncodeToString(h.Sum(nil))
}
