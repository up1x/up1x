package cli

import (
	"context"
	"reflect"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/sudoers"
)

// cmdLock resolves the Packages from git again. It shows what that changes,
// as a dry run finds it, before anything is written.
func cmdLock(ctx context.Context, s *session, f *flags) error {
	if len(f.args) < 1 || len(f.args) > 2 || f.args[0] != "update" {
		return usage("usage: up1x lock update [<package>] [--dry-run] [--save-only] [--no-sudo-cache]")
	}
	p := api.UpdateLockParams{Entry: s.entry.Name, SaveOnly: f.saveOnly, NoSudoCache: f.noSudoCache}
	if len(f.args) == 2 {
		p.Package = f.args[1]
	}
	for {
		p.DryRun, p.Confirm = true, ""
		var plan apply.WorkspaceResult
		if err := s.call(ctx, api.MethodUpdateLock, p, &plan); err != nil {
			return err
		}
		if f.dryRun && f.output != "" {
			return s.print(plan, f.output)
		}
		if f.output == "" || plan.NeedsConfirmation != nil {
			printPlan(s, &plan)
		}
		if f.dryRun {
			return nil
		}
		if t := plan.NeedsConfirmation; t != nil {
			if !s.interactive() {
				return usage("%s", msg(msgNeedsConfirmLock))
			}
			if !s.ask(msg(msgConfirmUpdate)) {
				return &exitError{code: ExitFailed}
			}
			p.Confirm = t.Digest
		}
		p.DryRun = false
		var res apply.WorkspaceResult
		if err := s.call(ctx, api.MethodUpdateLock, p, &res); err != nil {
			return err
		}
		if res.NeedsConfirmation != nil {
			// A version was tagged between the question and the answer.
			continue
		}
		if f.output != "" {
			return s.print(res, f.output)
		}
		if len(res.LockChanges) > 0 {
			say(s.env.Stdout, "%s\n", msg(msgLockUpdated))
		}
		return s.awaitAll(ctx, res.Runs, f.wait)
	}
}

// printPlan writes what an update of the lock would change: the lock, the
// Packages, and the effective specs of objects with the Runs they cause.
func printPlan(s *session, plan *apply.WorkspaceResult) {
	w := s.env.Stdout
	printWarnings(s, plan.Warnings)
	for _, c := range plan.LockChanges {
		say(w, "%s\n", sudoers.Printable(c))
	}
	if plan.NeedsConfirmation != nil {
		printTable(s, plan.NeedsConfirmation)
	}
	printChanges(s, plan.Changes)
	for _, c := range plan.Changes {
		if c.Op == apply.OpNone && c.Converge == nil && c.Prune == nil {
			continue
		}
		say(w, "%s/%s:\n", c.Target.Kind, c.Target.Name)
		for _, op := range c.Diff {
			say(w, "  %s %s %s\n", op.Op, sudoers.Printable(op.Path), jsonText(op.Value))
		}
		if c.Converge != nil {
			say(w, "  run %s: %s\n", c.Converge.Action, traitsText(c.Converge.Traits, false))
		}
		if c.Prune != nil {
			say(w, "  run %s: %s\n", c.Prune.Action, traitsText(c.Prune.Traits, false))
		}
	}
	if plan.PrunePostponed > 0 {
		say(w, "%s\n", msg(msgPrunePostponed, plan.PrunePostponed))
	}
}

// jsonText returns v as JSON on one line, or nothing for no value.
func jsonText(v any) string {
	if v == nil {
		return ""
	}
	b, err := jcs.Marshal(v)
	if err != nil {
		return err.Error()
	}
	return sudoers.Printable(string(b))
}

// traitsText returns the complete traits t in a few words.
func traitsText(t kinds.Traits, agentic bool) string {
	words := []string{string(t.Effect), string(t.Reversibility), "not idempotent", "no dry run", string(t.Privilege)}
	if t.Idempotent != nil && *t.Idempotent {
		words[2] = "idempotent"
	}
	if t.DryRun != nil && *t.DryRun {
		words[3] = "dry run"
	}
	if agentic {
		words = append(words, "agentic")
	}
	return strings.Join(words, ", ")
}

// printTable writes the install table t, and for a Package that changes what
// it was.
func printTable(s *session, t *apply.InstallTable) {
	line := tableLine(s)
	for _, p := range t.Packages {
		line("%s %s %s (%s)", p.Change, p.Name, p.Version, p.Source)
		if p.Was != nil && p.Was.Version != p.Version {
			line("  was: %s", p.Was.Version)
		}
		if p.Commit != "" {
			line("  commit: %s", p.Commit)
		}
		permissions := strings.Join(p.Permissions, ", ")
		if p.Was != nil && !slices.Equal(p.Was.Permissions, p.Permissions) {
			permissions = orNone(permissions) + " (was " + orNone(strings.Join(p.Was.Permissions, ", ")) + ")"
		}
		if permissions != "" {
			line("  permissions: %s", permissions)
		}
		for _, m := range p.ToolProblems {
			line("  warning: %s", m)
		}
		printKinds(s, p)
		for _, o := range p.Objects {
			line("  object %s/%s", o.Kind, o.Name)
		}
		for _, pr := range p.Proposals {
			line("  %s policy proposal %s: %s", pr.Change, pr.Name, jsonText(pr.Spec))
		}
	}
}

// tableLine returns what writes a line of the install table, or of another text
// that holds what a Package wrote. Nothing in a line
// controls the terminal, since the text of a Package could otherwise hide what
// the user is about to confirm.
func tableLine(s *session) func(format string, args ...any) {
	return func(format string, args ...any) {
		say(s.env.Stdout, "%s\n", sudoers.Printable(sprintf(format, args...)))
	}
}

// printKinds writes the kinds of p with the traits of their actions.
func printKinds(s *session, p apply.InstallPackage) {
	line := tableLine(s)
	was := map[string]apply.InstallKind{}
	if p.Was != nil {
		for _, k := range p.Was.Kinds {
			was[k.Kind] = k
		}
	}
	for _, k := range p.Kinds {
		line("  kind %s", k.Kind)
		old, known := was[k.Kind]
		delete(was, k.Kind)
		for _, a := range k.Actions {
			traits := traitsText(a.Traits, a.Agentic)
			i := slices.IndexFunc(old.Actions, func(b apply.InstallAction) bool { return b.Name == a.Name })
			switch {
			case i >= 0 && !reflect.DeepEqual(old.Actions[i], a):
				traits += " (was " + traitsText(old.Actions[i].Traits, old.Actions[i].Agentic) + ")"
			case i < 0 && known:
				traits += " (new)"
			}
			line("    action %s: %s", a.Name, traits)
		}
		for _, b := range old.Actions {
			if !slices.ContainsFunc(k.Actions, func(a apply.InstallAction) bool { return a.Name == b.Name }) {
				line("    action %s: removed", b.Name)
			}
		}
	}
	if p.Was != nil {
		for _, k := range p.Was.Kinds {
			if _, gone := was[k.Kind]; gone {
				line("  kind %s: removed", k.Kind)
			}
		}
	}
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}
