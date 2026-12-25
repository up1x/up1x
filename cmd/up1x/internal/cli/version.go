package cli

import "runtime"

// cmdVersion runs up1x version. It uses no workspace, no configuration and no
// kernel, so that it answers whatever is wrong with those.
func cmdVersion(env *Env, f *flags) error {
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
