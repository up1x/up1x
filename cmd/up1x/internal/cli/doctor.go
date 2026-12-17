package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/semver"
	"github.com/up1x/up1x/kernel/storeloc"
	"github.com/up1x/up1x/kernel/sudoers"
	"github.com/up1x/up1x/kernel/value"
	"github.com/up1x/up1x/kernel/workspace"
)

// cmdDoctor reports what may be wrong with the workspace, its store and
// its kernel. It never starts a kernel. It exits with 1 when it warns. With
// --sudoers it suggests rules of sudoers instead.
func cmdDoctor(ctx context.Context, s *session, f *flags) error {
	if len(f.args) > 0 {
		return usage("doctor takes no arguments")
	}
	if f.sudoers {
		return suggestSudoers(ctx, s, f.output)
	}
	var warnings []string
	warn := func(format string, args ...any) {
		warnings = append(warnings, sprintf(format, args...))
	}
	ok := func(format string, args ...any) { say(s.env.Stdout, "ok: %s\n", sprintf(format, args...)) }

	ok("workspace %s, entry %s", s.entry.Dir, s.entry.Name)
	if os.Getuid() == 0 {
		rootWarning(s, warn)
	} else {
		sudoWarning(ctx, s, warn)
	}
	if len(s.cfg.OfficialSources) > 0 {
		warn("%s", msg(msgDevMode, strings.Join(s.cfg.OfficialSources, ", ")))
	}
	if state, err := storeloc.StateDir(); err == nil {
		if env := filepath.Join(state, "stores", s.loc.ID); env != s.loc.Dir {
			warn("the store is at %s, as store-path says, but the environment points at %s", s.loc.Dir, env)
		} else {
			ok("store %s", s.loc.Dir)
		}
	}
	if path, found, err := secret.StatKeyFile(s.loc.Dir); err != nil {
		warn("%v; values of Secrets cannot be opened until it is fixed", err)
	} else if found {
		warn("%s", msg(msgSecretKeyFile, path))
	}
	svc := daemon.NewService(s.loc.ID, daemon.ServiceOptions{})
	installed := svc.Installed()
	if installed {
		ok("kernel service %s installed at %s", svc.Name, svc.Path)
		if !svc.Linger(ctx) {
			warn("%s", daemon.LingerWarning)
		}
	}
	c, err := daemon.Dial(ctx, s.loc)
	switch {
	case err != nil && installed:
		warn("no kernel runs, though its service is installed; the next command asks the service manager to start it")
	case err != nil:
		ok("no kernel runs; the next command starts one")
	default:
		st := c.Status
		var tp daemon.ToolProblems
		toolErr := c.Call(ctx, daemon.MethodToolProblems, nil, &tp)
		_ = c.Close()
		ok("kernel %s runs (pid %d)", st.Version, st.PID)
		statusWarnings(s, st, warn)
		if toolErr != nil {
			warn("the tools of the Packages could not be checked: %v", toolErr)
		}
		for _, m := range tp.Problems {
			warn("%s", sudoers.Printable(m))
		}
	}
	for _, w := range caretZero(s.entry) {
		warn("%s", w)
	}
	for _, w := range warnings {
		say(s.env.Stdout, "warning: %s\n", w)
	}
	if len(warnings) > 0 {
		return &exitError{code: ExitFailed}
	}
	return nil
}

// statusWarnings warns of what the status st of the running kernel says.
func statusWarnings(s *session, st daemon.Status, warn func(string, ...any)) {
	if st.Version != s.env.Version {
		warn("the kernel is version %s and this up1x %s; the next command replaces it", st.Version, s.env.Version)
	}
	if st.NotLoaded != "" {
		warn("the kernel has nothing installed: %s", st.NotLoaded)
	}
	if !st.LoginShell {
		warn("the kernel could not read the PATH of your login shell; plugins get its own PATH")
	}
	for _, o := range st.NotReady {
		warn("%s is not Ready (%s): %s", sudoers.Printable(o.Object), sudoers.Printable(o.Reason), sudoers.Printable(o.Message))
	}
	if len(st.ShortSecrets) > 0 {
		warn("these values of Secrets are shorter than %d characters, so they are masked only where a whole string or line is the value: %s",
			secret.MinMaskLength, strings.Join(st.ShortSecrets, ", "))
	}
}

// rootWarning warns that up1x runs as root, and names the user that
// plugins and actions with privilege user run as, or why they cannot.
func rootWarning(s *session, warn func(string, ...any)) {
	runAs := s.cfg.RunAsUser()
	c, err := plugin.LookupRunAs(runAs)
	if err != nil {
		warn("up1x runs as root, as allowRoot or %s allows: actions with privilege root run without sudo, and plugins cannot run as runAs: %v; actions with privilege user fail until runAs names a user that is not root",
			principal.EnvAllowRoot, err)
		return
	}
	warn("up1x runs as root, as allowRoot or %s allows: actions with privilege root run without sudo, and plugins and actions with privilege user run as runAs %s",
		principal.EnvAllowRoot, c)
}

// caretZero warns of each Package of the workspace required with ^ at a
// 0.0.x version, which matches that version only.
func caretZero(e workspace.Entry) []string {
	root, err := os.OpenRoot(e.Dir)
	if err != nil {
		return nil
	}
	defer func() { _ = root.Close() }()
	files, err := workspace.Load(root, e.Name)
	if err != nil {
		return []string{"the workspace files do not load: " + err.Error()}
	}
	var spec kinds.ProjectSpec
	if err := value.UnmarshalValue(files.Project.Object.Spec, &spec); err != nil {
		return nil
	}
	var out []string
	for _, item := range spec.Packages {
		at := strings.LastIndexByte(item, '@')
		if at < 0 || !strings.HasPrefix(item[at+1:], "^") {
			continue
		}
		v, err := semver.Parse(item[at+2:])
		if err == nil && v.Major == 0 && v.Minor == 0 {
			out = append(out, sprintf("%s: ^ at 0.0.x matches that one version only; write =%s or ~%s to say so", item, item[at+2:], item[at+2:]))
		}
	}
	return out
}
