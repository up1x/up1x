package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/check"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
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
	if f.sudoers {
		return suggestSudoers(ctx, s, f.output)
	}
	if f.output != "" {
		return usage("doctor takes -o only with --sudoers")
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
	orphanWarnings(s, warn)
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
		// A server tells the rest to someone it knows, and any kernel reads its store for one.
		if err := s.hello(ctx, c); err != nil {
			_ = c.Close()
			return err
		}
		st := reconciledStatus(ctx, c, warn)
		var tp daemon.ToolProblems
		toolErr := c.Call(ctx, daemon.MethodToolProblems, nil, &tp)
		var sp daemon.SecretProblems
		secretErr := c.Call(ctx, daemon.MethodSecretProblems, nil, &sp)
		var found api.CheckResult
		// What keeps the files from being checked is told of below.
		_ = c.Call(ctx, api.MethodCheck, api.CheckParams{Entry: s.entry.Name}, &found)
		_ = c.Close()
		ok("kernel %s runs (pid %d)", st.Version, st.PID)
		statusWarnings(s, st, warn)
		storeNotes(s, found)
		if toolErr != nil {
			warn("the tools of the Packages could not be checked: %v", toolErr)
		}
		for _, m := range tp.Problems {
			warn("%s", m)
		}
		secretWarnings(sp, secretErr, warn)
	}
	agentsNote(s, warn)
	for _, w := range caretZero(s.entry) {
		warn("%s", w)
	}
	for _, w := range warnings {
		say(s.env.Stdout, "warning: %s\n", sudoers.Printable(w))
	}
	if len(warnings) > 0 {
		return &exitError{code: ExitFailed}
	}
	return nil
}

// reconciledStatus returns the status of the kernel of c once its controllers looked, which
// what it said as c connected may be from before.
func reconciledStatus(ctx context.Context, c *daemon.Client, warn func(string, ...any)) daemon.Status {
	var now daemon.Status
	if err := c.Call(ctx, daemon.MethodStatus, daemon.StatusParams{Reconciled: true}, &now); err != nil {
		warn("the kernel does not say how its objects are: %v", err)
		return c.Status
	}
	return now
}

// storeNotes notes each object that only the store holds, as found has it.
func storeNotes(s *session, found api.CheckResult) {
	for _, x := range found.Findings {
		if x.Code == check.OnlyInStore {
			say(s.env.Stdout, "note: %s\n", sudoers.Printable(x.Message+"; "+x.Suggestion))
		}
	}
}

// agentsNote notes that an agent at the command line counts as the user in the workspace.
func agentsNote(s *session, warn func(string, ...any)) {
	trusted, err := s.agentsTrusted()
	if err != nil {
		warn("what you trust of the workspace could not be read: %v", err)
	} else if trusted != "" {
		say(s.env.Stdout, "note: %s\n", trusted)
	}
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
		if o.Reason == render.ReasonSuspended {
			// Someone stopped it: nothing is wrong with it.
			continue
		}
		warn("%s is not Ready (%s): %s", o.Object, o.Reason, o.Message)
	}
	if len(st.ShortSecrets) > 0 {
		warn("these values of Secrets are shorter than %d characters, so they are masked only where a whole string or line is the value: %s",
			secret.MinMaskLength, strings.Join(st.ShortSecrets, ", "))
	}
}

// secretWarnings warns of the Secrets without a value and of a key of the
// store in no backup.
func secretWarnings(sp daemon.SecretProblems, err error, warn func(string, ...any)) {
	if err != nil {
		warn("the Secrets could not be checked: %v", err)
		return
	}
	if len(sp.Missing) > 0 {
		warn("these keys of Secrets have no value; write them with up1x secret set: %s", strings.Join(sp.Missing, ", "))
	}
	if sp.KeyNotBackedUp {
		warn("the key of the store is in no backup; without it the values of Secrets are lost with the store: run up1x store backup --with-key")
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

// orphanWarnings tells of the stores whose workspace no longer has their
// id, from their summaries: as a warning when that workspace is this one,
// as after git clean, and as a note otherwise.
func orphanWarnings(s *session, warn func(string, ...any)) {
	stores, err := storeloc.Stores()
	if err != nil {
		warn("the stores could not be listed: %v", err)
		return
	}
	for _, st := range stores {
		if st.ID == s.loc.ID {
			continue
		}
		orphan, err := st.Orphaned()
		switch {
		case err != nil || !orphan:
		case st.Workspace == s.loc.Workspace:
			// As after git clean: this workspace most likely wants it back.
			warn("%s", msg(msgOrphanStore, st.Dir, st.Workspace, st.ID))
		default:
			// A workspace removed on purpose leaves its store; that is no
			// fault of this one.
			say(s.env.Stdout, "note: %s\n", msg(msgOtherOrphanStore, st.Dir, st.Workspace, st.ID, st.Dir))
		}
	}
}
