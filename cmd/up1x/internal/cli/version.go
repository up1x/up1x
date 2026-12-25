package cli

import "runtime"

// cmdVersion runs up1x version. It uses no workspace, no configuration and no
// kernel, so that it answers whatever is wrong with those.
func cmdVersion(env *Env, args []string) error {
	f, err := parseFlags("version", args)
	if err != nil {
		return err
	}
	if len(f.args) != 0 {
		return usage("usage: up1x version [-o json|yaml]")
	}
	if f.output != "" {
		return (&session{env: env}).print(struct {
			Version string `json:"version"`
			Commit  string `json:"commit,omitempty"`
			OS      string `json:"os"`
			Arch    string `json:"arch"`
		}{env.Version, env.Commit, runtime.GOOS, runtime.GOARCH}, f.output)
	}
	commit := ""
	if env.Commit != "" {
		commit = ", commit " + env.Commit
	}
	say(env.Stdout, "up1x %s %s/%s%s\n", env.Version, runtime.GOOS, runtime.GOARCH, commit)
	return nil
}
