package cli

import (
	"context"
	"os"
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

// Levels of what up1x doctor finds.
const (
	levelOK      = "ok"
	levelNote    = "note"
	levelWarning = "warning"
)

// finding is something that up1x doctor tells. Next is what to do about it, unless Message
// says so.
type finding struct {
	Level   string `json:"level"`
	Message string `json:"message"`
	Next    string `json:"next,omitzero"`
}

// text returns f in one line.
func (f finding) text() string {
	if f.Next == "" {
		return f.Message
	}
	return f.Message + "; " + f.Next
}

// examination is what up1x doctor found so far. It writes each finding as it comes, but for
// the warnings, which a person reads at the end.
type examination struct {
	env   *Env
	found []finding
}

func (x *examination) add(f finding) {
	f.Message, f.Next = validText(f.Message), validText(f.Next)
	if x.found = append(x.found, f); f.Level != levelWarning {
		c := signSucceeded
		if f.Level == levelNote {
			c = signNote
		}
		say(x.env.Stdout, "%s %s\n", x.env.mark(x.env.Stdout, c), x.env.signs(sudoers.Printable(f.text())))
	}
}

func (x *examination) ok(format string, args ...any) {
	x.add(finding{Level: levelOK, Message: sprintf(format, args...)})
}

// note tells what is no fault, and warn what may be one, with next, what to do about it, or
// nothing.
func (x *examination) note(next, format string, args ...any) {
	x.add(finding{Level: levelNote, Message: sprintf(format, args...), Next: next})
}

func (x *examination) warn(next, format string, args ...any) {
	x.add(finding{Level: levelWarning, Message: sprintf(format, args...), Next: next})
}

// cmdDoctor reports what may be wrong with the workspace, its store and
// its kernel. It never starts a kernel. It exits with 1 when it warns. With
// --sudoers it suggests rules of sudoers instead.
func cmdDoctor(ctx context.Context, s *session, f *flags) error {
	if f.sudoers {
		return suggestSudoers(ctx, s, f.output)
	}
	x := &examination{env: s.env, found: []finding{}}
	err := examine(ctx, s, x)
	if s.env.doc != nil {
		if perr := s.print(map[string]any{"findings": x.found}); perr != nil {
			return perr
		}
	}
	if err != nil {
		return err
	}
	for _, f := range x.found {
		if f.Level == levelWarning {
			say(s.env.Stdout, "%s %s\n", s.sign(signWarning), s.env.signs(sudoers.Printable(f.text())))
			err = &exitError{code: ExitFailed}
		}
	}
	return err
}

// examine adds to x what there is to tell of the workspace, its store and its kernel.
func examine(ctx context.Context, s *session, x *examination) error {
	x.ok("workspace %s, entry %s", s.entry.Dir, s.entry.Name)
	if os.Getuid() == 0 {
		rootWarning(s, x)
	} else {
		sudoWarning(ctx, s, x)
	}
	if len(s.cfg.OfficialSources) > 0 {
		x.warn("", "%s", msg(msgDevMode, strings.Join(s.cfg.OfficialSources, ", ")))
	}
	if env, err := storeloc.DefaultDir(s.loc.ID); err == nil {
		if env != s.loc.Dir {
			x.warn("", "the store is at %s, as store-path says, but the environment points at %s", s.loc.Dir, env)
		} else {
			x.ok("store %s", s.loc.Dir)
		}
	}
	orphanWarnings(s, x)
	if path, found, err := secret.StatKeyFile(s.loc.Dir); err != nil {
		x.warn("", "%v; values of Secrets cannot be opened until it is fixed", err)
	} else if found {
		x.warn("", "%s", msg(msgSecretKeyFile, path))
	}
	svc := daemon.NewService(s.loc.ID, daemon.ServiceOptions{})
	installed := svc.Installed()
	if installed {
		x.ok("kernel service %s installed at %s", svc.Name, svc.Path)
		if !svc.Linger(ctx) {
			x.warn("", "%s", daemon.LingerWarning)
		}
	}
	c, err := daemon.Dial(ctx, s.loc)
	switch {
	case err != nil && installed:
		x.warn("", "no kernel runs, though its service is installed; the next command asks the service manager to start it")
	case err != nil:
		x.ok("no kernel runs; the next command starts one")
	default:
		// A server tells the rest to someone it knows, and any kernel reads its store for one.
		if err := s.hello(ctx, c); err != nil {
			_ = c.Close()
			return err
		}
		st := reconciledStatus(ctx, c, x)
		var tp daemon.ToolProblems
		toolErr := c.Call(ctx, daemon.MethodToolProblems, nil, &tp)
		var sp daemon.SecretProblems
		secretErr := c.Call(ctx, daemon.MethodSecretProblems, nil, &sp)
		var found api.CheckResult
		// What keeps the files from being checked is told of below.
		_ = c.Call(ctx, api.MethodCheck, api.CheckParams{Entry: s.entry.Name}, &found)
		_ = c.Close()
		x.ok("kernel %s runs (pid %d)", st.Version, st.PID)
		statusWarnings(s, st, x)
		storeNotes(found, x)
		if toolErr != nil {
			x.warn("", "the tools of the Packages could not be checked: %v", toolErr)
		}
		for _, m := range tp.Problems {
			x.warn("", "%s", m)
		}
		secretWarnings(sp, secretErr, x)
	}
	agentsNote(s, x)
	caretZero(s.entry, x)
	return nil
}

// reconciledStatus returns the status of the kernel of c once its controllers looked, which
// what it said as c connected may be from before.
func reconciledStatus(ctx context.Context, c *daemon.Client, x *examination) daemon.Status {
	var now daemon.Status
	if err := c.Call(ctx, daemon.MethodStatus, daemon.StatusParams{Reconciled: true}, &now); err != nil {
		x.warn("", "the kernel does not say how its objects are: %v", err)
		return c.Status
	}
	return now
}

// storeNotes notes each object that only the store holds, as found has it.
func storeNotes(found api.CheckResult, x *examination) {
	for _, f := range found.Findings {
		if f.Code == check.OnlyInStore {
			x.note(f.Suggestion, "%s", f.Message)
		}
	}
}

// agentsNote notes that an agent at the command line counts as the user in the workspace.
func agentsNote(s *session, x *examination) {
	trusted, err := s.agentsTrusted()
	if err != nil {
		x.warn("", "what you trust of the workspace could not be read: %v", err)
	} else if trusted != "" {
		x.note("", "%s", trusted)
	}
}

// statusWarnings warns of what the status st of the running kernel says.
func statusWarnings(s *session, st daemon.Status, x *examination) {
	if st.Version != s.env.Version {
		x.warn("", "the kernel is version %s and this up1x %s; the next command replaces it", st.Version, s.env.Version)
	}
	if st.NotLoaded != "" {
		x.warn("", "the kernel has nothing installed: %s", st.NotLoaded)
	}
	if !st.LoginShell {
		x.warn("", "the kernel could not read the PATH of your login shell; plugins get its own PATH")
	}
	for _, o := range st.NotReady {
		if o.Reason == render.ReasonSuspended {
			// Someone stopped it: nothing is wrong with it.
			continue
		}
		x.warn("", "%s is not Ready (%s): %s", o.Object, o.Reason, o.Message)
	}
	if len(st.ShortSecrets) > 0 {
		x.warn("", "these values of Secrets are shorter than %d characters, so they are masked only where a whole string or line is the value: %s",
			secret.MinMaskLength, strings.Join(st.ShortSecrets, ", "))
	}
}

// secretWarnings warns of the Secrets without a value and of a key of the
// store in no backup.
func secretWarnings(sp daemon.SecretProblems, err error, x *examination) {
	if err != nil {
		x.warn("", "the Secrets could not be checked: %v", err)
		return
	}
	if len(sp.Missing) > 0 {
		x.warn("write them with up1x secret set: "+strings.Join(sp.Missing, ", "), "these keys of Secrets have no value")
	}
	if sp.KeyNotBackedUp {
		x.warn("run up1x store backup --with-key", "the key of the store is in no backup; without it the values of Secrets are lost with the store")
	}
}

// rootWarning warns that up1x runs as root, and names the user that
// plugins and actions with privilege user run as, or why they cannot.
func rootWarning(s *session, x *examination) {
	runAs := s.cfg.RunAsUser()
	c, err := plugin.LookupRunAs(runAs)
	if err != nil {
		x.warn("", "up1x runs as root, as allowRoot or %s allows: actions with privilege root run without sudo, and plugins cannot run as runAs: %v; actions with privilege user fail until runAs names a user that is not root",
			principal.EnvAllowRoot, err)
		return
	}
	x.warn("", "up1x runs as root, as allowRoot or %s allows: actions with privilege root run without sudo, and plugins and actions with privilege user run as runAs %s",
		principal.EnvAllowRoot, c)
}

// caretZero warns of each Package of the workspace required with ^ at a
// 0.0.x version, which matches that version only.
func caretZero(e workspace.Entry, x *examination) {
	root, err := os.OpenRoot(e.Dir)
	if err != nil {
		return
	}
	defer func() { _ = root.Close() }()
	files, err := workspace.Load(root, e.Name)
	if err != nil {
		x.warn("", "the workspace files do not load: %v", err)
		return
	}
	var spec kinds.ProjectSpec
	if err := value.UnmarshalValue(files.Project.Object.Spec, &spec); err != nil {
		return
	}
	for _, item := range spec.Packages {
		at := strings.LastIndexByte(item, '@')
		if at < 0 || !strings.HasPrefix(item[at+1:], "^") {
			continue
		}
		v, err := semver.Parse(item[at+2:])
		if err == nil && v.Major == 0 && v.Minor == 0 {
			x.warn(sprintf("write =%s or ~%[1]s to say so", item[at+2:]), "%s: ^ at 0.0.x matches that one version only", item)
		}
	}
}

// orphanWarnings tells of the stores whose workspace no longer has their
// id, from their summaries: as a warning when that workspace is this one,
// as after git clean, and as a note otherwise.
func orphanWarnings(s *session, x *examination) {
	stores, err := storeloc.Stores()
	if err != nil {
		x.warn("", "the stores could not be listed: %v", err)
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
			x.warn(msg(msgRelinkStore, st.ID), "%s", msg(msgOrphanStore, st.Dir, st.Workspace))
		default:
			// A workspace removed on purpose leaves its store; that is no
			// fault of this one.
			x.note(msg(msgRelinkOther, st.ID, st.Dir), "%s", msg(msgOtherOrphanStore, st.Dir, st.Workspace))
		}
	}
}
