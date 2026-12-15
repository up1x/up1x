package main

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/up1x/up1x/sdk"
)

// hostArgv says that exec and exec-root run no program of their own.
func hostArgv(_ context.Context, o sdk.Object) ([]string, string) {
	h, err := hostOf(o)
	if err != nil {
		return nil, err.Error()
	}
	if h != nil {
		return nil, "it runs on " + h.name + " through ssh, not on this machine"
	}
	return nil, "its program and arguments come from each Run"
}

// commandArgv returns the argv that executeRoot gives to sudo for every Run
// of the Command o, or why a rule of sudoers without a password cannot hold
// for it.
func commandArgv(_ context.Context, o sdk.Object) ([]string, string) {
	if host, _ := o.Spec["host"].(string); !isLocal(host) {
		return nil, "it runs on " + host + ", not on this machine"
	}
	if _, ok := o.Spec["script"]; ok {
		return nil, "it runs a script, which sudo does not see"
	}
	const env = ", which a rule of sudoers without a password refuses"
	if _, ok := o.Spec["inputs"]; ok {
		return nil, "its inputs reach the program as environment variables" + env
	}
	if vars, _ := o.Spec["env"].(map[string]any); len(vars) > 0 {
		return nil, "its env passes variables" + env
	}
	if vars := forwarded(os.Environ()); len(vars) > 0 {
		return nil, "env.allow in the user configuration passes " + strings.Join(slices.Sorted(maps.Keys(vars)), ", ") + " to every program" + env
	}
	argv, err := stringList(o.Spec["argv"], "spec.argv")
	if err != nil {
		return nil, err.Error()
	}
	if len(argv) == 0 {
		return nil, "it names no program"
	}
	path, err := programPath(argv[0], "")
	if err != nil {
		return nil, err.Error()
	}
	if !filepath.IsAbs(path) {
		if strings.ContainsRune(argv[0], filepath.Separator) {
			return nil, "the path of its program, " + argv[0] + ", is relative to the folder it runs in; write an absolute path"
		}
		return nil, "its program, " + argv[0] + ", is not in the PATH of the user, so sudo looks for it; write its absolute path"
	}
	return append([]string{path}, argv[1:]...), ""
}
