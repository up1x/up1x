package main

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

// commandRun runs a Command in the live workspace folder.
func commandRun(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	spec := r.Object.Spec
	if err := checkCommandHost(spec); err != nil {
		return nil, err
	}
	p := program{env: map[string]string{}}
	var err error
	if p.argv, err = stringList(spec["argv"], "spec.argv"); err != nil {
		return nil, err
	}
	if script, ok := spec["script"].(string); ok {
		if p.argv, err = stringList(spec["interpreter"], "spec.interpreter"); err != nil {
			return nil, err
		}
		p.stdin = script
	}
	if len(p.argv) == 0 {
		return nil, invalid("NoProgram", "the command has no argv and no interpreter")
	}
	workdir, _ := spec["workdir"].(string)
	if p.dir, err = inWorkspace(r.Workspace, workdir); err != nil {
		return nil, err
	}
	if env, ok := spec["env"].(map[string]any); ok {
		for k, v := range env {
			s, _ := v.(string)
			p.env[k] = s
		}
	}
	for name, v := range r.Inputs {
		s, err := inputText(v)
		if err != nil {
			return nil, err
		}
		p.env[InputEnv(name)] = s
	}
	return execute(ctx, r, p)
}

// checkCommandHost refuses a Command whose host is not the machine of the
// kernel, the only one that can be reached for now.
func checkCommandHost(spec map[string]any) error {
	if host, _ := spec["host"].(string); host != "" && host != "host/local" && host != "host.exec.up1x.dev/local" {
		return invalid("UnsupportedHost", "only host/local can run programs for now, not "+host)
	}
	return nil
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

// inWorkspace returns the folder workdir names under the workspace, and
// refuses one that is absolute or leaves the workspace, also through a
// symbolic link.
func inWorkspace(workspace, workdir string) (string, error) {
	if workspace == "" {
		return "", errors.New("the kernel sent no workspace; the plugin needs the permission host-env")
	}
	if filepath.IsAbs(workdir) {
		return "", invalid("WorkdirOutsideWorkspace", "workdir "+workdir+" is absolute; write it relative to the workspace")
	}
	root, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return "", fmt.Errorf("read workspace: %w", err)
	}
	dir := filepath.Join(root, workdir)
	if !within(root, dir) {
		return "", invalid("WorkdirOutsideWorkspace", "workdir "+workdir+" leaves the workspace")
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return "", invalid("WorkdirNotFound", "workdir "+workdir+" does not exist")
	}
	if err != nil {
		return "", fmt.Errorf("read workdir %s: %w", workdir, err)
	}
	if !within(root, resolved) {
		return "", invalid("WorkdirOutsideWorkspace", "workdir "+workdir+" leads out of the workspace")
	}
	return resolved, nil
}

func within(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
