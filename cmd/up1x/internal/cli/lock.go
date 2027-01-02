package cli

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"unicode/utf16"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/sudoers"
)

// cmdLockUpdate resolves the Packages from git again. It shows what that changes,
// as a dry run finds it, before anything is written.
func cmdLockUpdate(ctx context.Context, s *session, f *flags) error {
	return s.answering(ctx, f, func() (*apply.WorkspaceResult, error) { return s.updateLock(ctx, f) })
}

// updateLock is cmdLockUpdate, and returns what the API answered, or nil when nothing
// was updated.
func (s *session) updateLock(ctx context.Context, f *flags) (*apply.WorkspaceResult, error) {
	p := api.UpdateLockParams{Entry: s.entry.Name, SaveOnly: f.saveOnly, NoSudoCache: f.noSudoCache}
	if len(f.args) == 1 {
		p.Package = f.args[0]
	}
	for {
		p.DryRun, p.Confirm = true, ""
		var plan apply.WorkspaceResult
		if err := s.call(ctx, api.MethodUpdateLock, p, &plan); err != nil {
			return nil, err
		}
		printPlan(s, &plan)
		if f.dryRun {
			conclude(s, "", true, plan.Changes)
			return &plan, nil
		}
		if t := plan.NeedsConfirmation; t != nil {
			if !s.interactive() {
				return nil, &usageError{msg: msg(msgNeedsConfirmLock), details: planned(&plan)}
			}
			if yes, err := s.ask(ctx, msg(msgConfirmUpdate)); err != nil {
				return nil, err
			} else if !yes {
				return nil, &exitError{code: ExitFailed}
			}
			p.Confirm = t.Digest
		}
		p.DryRun = false
		var res apply.WorkspaceResult
		if err := s.call(ctx, api.MethodUpdateLock, p, &res); err != nil {
			return nil, err
		}
		if res.NeedsConfirmation != nil {
			// A version was tagged between the question and the answer.
			continue
		}
		if len(res.LockChanges) > 0 {
			s.gap()
			say(s.env.Stdout, "%s %s\n", s.sign(signSucceeded), msg(msgLockUpdated))
			if len(res.Runs) == 0 && summaryOf(res.Changes, nil, nil) == (summary{}) {
				return &res, nil
			}
			s.listed = true
		}
		return &res, s.awaitChanges(ctx, res.Runs, res.Changes, f.wait)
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
	printChanges(s, plan.Changes, true, plan.Held...)
	if plan.PrunePostponed > 0 {
		s.listed = true
		say(w, "%s\n", msg(msgPrunePostponed, plan.PrunePostponed))
	}
}

// jsonText returns v as JSON on one line, or nothing for no value. What a line cannot show is
// escaped, which JSON reads as the same.
func jsonText(v any) string {
	if v == nil {
		return ""
	}
	b, err := jcs.Marshal(v)
	if err != nil {
		return err.Error()
	}
	if showsAsItIs(string(b)) {
		return string(b)
	}
	var out strings.Builder
	for _, r := range string(b) {
		if !needsEscape(r) {
			out.WriteRune(r)
			continue
		}
		for _, unit := range utf16.Encode([]rune{r}) {
			fmt.Fprintf(&out, `\u%04x`, unit)
		}
	}
	return out.String()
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
	if t.RunsPrograms != nil && *t.RunsPrograms {
		words = append(words, "runs programs")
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
