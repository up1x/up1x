package exec

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/up1x/up1x/sdk"
)

// runInCaller is the runIn of a Command that runs in the folder that it is called from.
const runInCaller = "caller"

// commandRun runs a Command in the live workspace folder, or in the one that it is called from.
func commandRun(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	spec := r.Object.Spec
	h, err := commandHost(ctx, r)
	if err != nil {
		return nil, err
	}
	p := program{env: map[string]string{}}
	if p.argv, err = stringList(spec["argv"], "spec.argv"); err != nil {
		return nil, err
	}
	script, isScript := spec["script"].(string)
	if isScript {
		if p.argv, err = stringList(spec["interpreter"], "spec.interpreter"); err != nil {
			return nil, err
		}
		if len(p.argv) == 0 {
			p.argv = []string{"sh"}
		}
		p.stdin = script
	}
	if len(p.argv) == 0 {
		return nil, invalid("NoProgram", "the command has no argv and no script")
	}
	if err := addArgs(&p, spec, r.Inputs, isScript); err != nil {
		return nil, err
	}
	workdir, _ := spec["workdir"].(string)
	fromCaller := spec["runIn"] == runInCaller
	if h != nil && fromCaller {
		return nil, invalid(ReasonCallerDirOnRemoteHost, "runIn: caller runs the command in the folder of this machine that it is called from, which "+h.name+" does not have")
	}
	if h != nil && workdir != "" {
		return nil, invalid(ReasonWorkdirOnRemoteHost, "workdir is a folder of the workspace, which "+h.name+" does not have; the command runs in the home of the user there")
	}
	if h == nil {
		if fromCaller {
			// The kernel gives it without links, as it was approved.
			if now, lerr := filepath.EvalSymlinks(r.CallerDir); lerr == nil && now != r.CallerDir {
				return nil, invalid("FolderChanged", "the folder that the command was called from, "+r.CallerDir+", is another one now, "+now)
			}
			p.dir, err = inFolder(r.CallerDir, "folder it is called from", "WorkdirOutsideCallerDir", "workdir", workdir)
		} else {
			p.dir, err = inWorkspace(r.Workspace, "workdir", workdir)
		}
		if err != nil {
			return nil, err
		}
	}
	if env, ok := spec["env"].(map[string]any); ok {
		for k, v := range env {
			s, _ := v.(string)
			p.env[k] = s
		}
	}
	if err := addSecrets(ctx, r, p.env); err != nil {
		return nil, err
	}
	if err := addInputs(ctx, r, p.env); err != nil {
		return nil, err
	}
	return runOn(ctx, r, h, p)
}

// addInputs adds to env the variables of the inputs of r, with the values of the secret ones.
func addInputs(ctx context.Context, r *sdk.Request, env map[string]string) error {
	inputs, err := secretInputs(ctx, r)
	if err != nil {
		return err
	}
	for name, v := range inputs {
		if env[InputEnv(name)], err = inputText(v); err != nil {
			return err
		}
	}
	return nil
}

// addSecrets adds to env the variables of spec.secrets, with the values that the
// Secrets hold now.
func addSecrets(ctx context.Context, r *sdk.Request, env map[string]string) error {
	if ps := commandProblems(r.Object); len(ps) > 0 {
		// The kernel asks no plugin about the objects of a Package that the same apply
		// installs.
		return invalid("InvalidSpec", ps[0].Message)
	}
	secrets, _ := r.Object.Spec["secrets"].(map[string]any)
	return resolveInto(ctx, r, secrets, "InvalidSpec", env)
}

// resolveInto adds to env the variables that secrets names, each a reference {secret, key},
// with the values of the Secrets. One that is no reference is refused with the reason invalidReason.
func resolveInto(ctx context.Context, r *sdk.Request, secrets map[string]any, invalidReason string, env map[string]string) error {
	for _, name := range slices.Sorted(maps.Keys(secrets)) {
		ref, ok := sdk.SecretRefOf(secrets[name])
		if !ok {
			return invalid(invalidReason, "secrets."+name+" is not {secret, key}")
		}
		v, err := r.ResolveSecret(ctx, ref)
		if err != nil {
			return err
		}
		env[name] = v
	}
	return nil
}

// commandProblems says what of the spec of the Command o cannot work.
func commandProblems(o sdk.Object) []sdk.Problem {
	env, _ := o.Spec["env"].(map[string]any)
	secrets, _ := o.Spec["secrets"].(map[string]any)
	var out []sdk.Problem
	if names := argsInputs(o.Spec); len(names) > 1 {
		out = append(out, sdk.Problem{Field: "/spec/inputs", Message: keywordArgs + " marks at most one input; here it marks " + strings.Join(names, ", ")})
	}
	for _, name := range slices.Sorted(maps.Keys(secrets)) {
		if _, both := env[name]; both {
			out = append(out, sdk.Problem{Field: "/spec/secrets/" + name, Message: name + " is in env too; write it in one of them"})
		}
		if strings.HasPrefix(name, InputEnv("")) {
			// An input, also one that the schema of inputs does not name, would take its place.
			out = append(out, sdk.Problem{Field: "/spec/secrets/" + name, Message: name + " is the name of the variable of an input; give the secret another name"})
		}
	}
	return out
}

func commandValidate(_ context.Context, o sdk.Object, _ []sdk.ValidateRef) ([]sdk.Problem, error) {
	return commandProblems(o), nil
}

// commandHost returns the remote machine that the host of the Command of
// r stands for, or nil for host/local.
func commandHost(ctx context.Context, r *sdk.Request) (*remote, error) {
	host, _ := r.Object.Spec["host"].(string)
	if isLocal(host) {
		return nil, nil
	}
	_, name, _ := strings.Cut(host, "/")
	o, err := r.GetObject(ctx, sdk.ObjectRef{APIVersion: hostAPIVersion, Kind: kindHost, Name: name})
	if err != nil {
		return nil, err
	}
	return hostOf(o)
}

// isLocal reports whether host, the host of a Command, is host/local.
func isLocal(host string) bool {
	return host == "" || host == "host/local" || host == "host.exec.up1x.dev/local"
}

// InputEnv is the environment variable that carries the input named name:
// UP1X_INPUT_ and the name in capitals, with - as _.
func InputEnv(name string) string {
	return "UP1X_INPUT_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
}

// withEnv returns env with the variables of extra set, replacing those of
// the same name.
func withEnv(env []string, extra map[string]string) []string {
	out := slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		_, ok := extra[name]
		return ok
	})
	for _, k := range slices.Sorted(maps.Keys(extra)) {
		out = append(out, k+"="+extra[k])
	}
	return out
}

// inWorkspace is inFolder for the workspace.
func inWorkspace(workspace, field, dir string) (string, error) {
	if workspace == "" {
		return "", errors.New("the kernel sent no workspace; the plugin needs the permission host-env")
	}
	return inFolder(workspace, "workspace", "WorkdirOutsideWorkspace", field, dir)
}

// inFolder returns the folder that dir, which was given as field, names under folder, which
// what names, and refuses with the reason outside one that is absolute or leaves it, also through a
// symbolic link.
func inFolder(folder, what, outside, field, dir string) (string, error) {
	if folder == "" {
		return "", errors.New("the kernel sent no " + what)
	}
	named := field + " " + dir
	if filepath.IsAbs(dir) {
		return "", invalid(outside, named+" is absolute; write it relative to the "+what)
	}
	root, err := filepath.EvalSymlinks(folder)
	if errors.Is(err, fs.ErrNotExist) {
		return "", invalid("FolderNotFound", "the "+what+", "+folder+", does not exist any more")
	}
	if err != nil {
		return "", fmt.Errorf("read the %s: %w", what, err)
	}
	dir = filepath.Join(root, dir)
	if !within(root, dir) {
		return "", invalid(outside, named+" leaves the "+what)
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return "", invalid("WorkdirNotFound", named+" does not exist")
	}
	if err != nil {
		return "", fmt.Errorf("read %s: %w", named, err)
	}
	if !within(root, resolved) {
		return "", invalid(outside, named+" leads out of the "+what)
	}
	return resolved, nil
}

func within(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
