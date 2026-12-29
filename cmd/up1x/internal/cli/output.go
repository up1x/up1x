package cli

import (
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/sudoers"
)

// color is one of the 16 colors of a terminal, as its escape names it.
type color string

const (
	red    color = "31"
	green  color = "32"
	yellow color = "33"
)

// styles reports whether the command may write escapes, for colors and for the
// lines that tell how Runs go: to a terminal, for a person who does not turn
// them off.
func (e *Env) styles(agent bool) bool {
	return !agent && e.isTerminal(e.Stdout) && e.getenv("NO_COLOR") == "" && e.getenv("TERM") != "dumb"
}

// paint returns text in the color c where the command may write escapes. What
// comes from an object or a plugin goes through sudoers.Printable first. The
// color never tells more than the text does.
func (s *session) paint(c color, text string) string {
	if !s.styled || c == "" {
		return text
	}
	return "\x1b[" + string(c) + "m" + text + "\x1b[0m"
}

// opColors are the colors of the ops of changes and of those of a diff.
var opColors = map[string]color{
	string(apply.OpCreate): green, string(apply.OpUpdate): yellow, string(apply.OpDelete): red, "start": green,
	"add": green, "replace": yellow, "remove": red,
}

// phaseColor returns the color of a Run in the phase p.
func phaseColor(p kinds.Phase) color {
	switch p {
	case kinds.PhaseSucceeded:
		return green
	case kinds.PhasePending, kinds.PhaseRunning, kinds.PhaseCompensating:
		return ""
	case kinds.PhaseAwaitingInput:
		return yellow
	default:
		return red
	}
}

// printChanges writes a line for each object that changes, with how its spec
// changes below it: only its name for a new one, whose spec is in the files. One
// that no longer has the suspend it was stopped with starts.
// As a plan, it tells the spec of a new one too, as it may come from a Package,
// and the traits of the Runs. held are the objects that the files no longer declare and
// that stay all the same. What the Project holds in a short form, such as services, is
// told only under the object that it makes.
func printChanges(s *session, changes []apply.Change, plan bool, held ...apply.HeldPrune) {
	shown := len(held)
	for _, c := range changes {
		if c.Op == apply.OpNone && c.Converge == nil && c.Prune == nil && len(c.Warnings) == 0 {
			continue
		}
		shown++
		op, line := string(c.Op), " "+c.Target.Kind+"/"+c.Target.Name
		switch {
		case c.Started:
			op, line = "start", msg(msgStarts, line)
		case c.Converge != nil:
			line += " (" + c.Converge.Action + ")"
		}
		if c.Prune != nil {
			line += " (prune, " + string(c.Prune.Traits.Reversibility) + ")"
		}
		say(s.env.Stdout, "%s%s\n", s.paint(opColors[op], op), sudoers.Printable(line))
		if plan || c.Op != apply.OpCreate {
			printDiff(s, shownDiff(c))
		}
		for _, r := range []*apply.RunRef{c.Converge, c.Prune} {
			if plan && r != nil {
				say(s.env.Stdout, "  %s\n", sudoers.Printable("run "+r.Action+": "+traitsText(r.Traits, false)))
			}
		}
		if len(c.DroppedLabels) > 0 {
			say(s.env.Stdout, "  %s\n", sudoers.Printable(msg(msgDroppedLabels, strings.Join(c.DroppedLabels, ", "))))
		}
		if len(c.UnmatchedPolicies) > 0 {
			say(s.env.Stdout, "  %s\n", sudoers.Printable(msg(msgUnmatchedPolicies, strings.Join(c.UnmatchedPolicies, ", "))))
		}
		for _, w := range c.Warnings {
			say(s.env.Stdout, "  %s %s\n", s.paint(yellow, "warning:"), sudoers.Printable(w))
		}
	}
	for _, h := range held {
		why := msg(msgPruneRejected)
		if h.Condition == apply.ConditionPruneDenied {
			why = msg(msgPruneDenied, h.Policy)
		}
		say(s.env.Stdout, "%s %s\n", s.paint(yellow, "keep"), sudoers.Printable(h.Target.Kind+"/"+h.Target.Name+": "+why))
	}
	if shown == 0 {
		say(s.env.Stdout, "%s\n", msg(msgNoChanges))
	}
}

// shownDiff returns the diff of c without what a Project holds in a short form, which is
// told under the object that it makes.
func shownDiff(c apply.Change) []apply.PatchOp {
	if c.Target.APIVersion != kinds.APIVersion || c.Target.Kind != kinds.Project {
		return c.Diff
	}
	return slices.DeleteFunc(slices.Clone(c.Diff), func(op apply.PatchOp) bool {
		field, _, _ := strings.Cut(strings.TrimPrefix(op.Path, "/"), "/")
		return !kinds.IsReservedKey(field)
	})
}

// printDiff writes a line for each field that changes, with its new value.
func printDiff(s *session, diff []apply.PatchOp) {
	for _, op := range diff {
		text := " " + sudoers.Printable(op.Path)
		if op.Op != "remove" {
			text += " " + jsonText(op.Value)
		}
		say(s.env.Stdout, "  %s%s\n", s.paint(opColors[op.Op], op.Op), text)
	}
}

// printSummary writes how many objects an apply made, changed and deleted, and
// how many of runs, its Runs, which ended with codes, did not succeed or await
// an approval.
func printSummary(s *session, changes []apply.Change, runs []string, codes []int) {
	var created, updated, deleted, failed, awaiting int
	for _, c := range changes {
		switch c.Op {
		case apply.OpCreate:
			created++
		case apply.OpUpdate:
			updated++
		case apply.OpDelete:
			// Without a Run it is gone at once, and otherwise once that succeeded.
			if c.Prune == nil {
				deleted++
			} else if i := slices.Index(runs, c.Prune.Name); i >= 0 && codes[i] == ExitSucceeded {
				deleted++
			}
		default:
		}
	}
	for _, c := range codes {
		switch c {
		case ExitSucceeded:
		case ExitAwaiting:
			awaiting++
		default:
			failed++
		}
	}
	var parts []string
	for _, p := range []struct {
		n  int
		id string
		c  color
	}{
		{created, msgCreated, ""},
		{updated, msgUpdated, ""},
		{deleted, msgDeleted, ""},
		{failed, msgFailed, red},
		{awaiting, msgAwaiting, yellow},
	} {
		if p.n > 0 {
			parts = append(parts, s.paint(p.c, msg(p.id, p.n)))
		}
	}
	if len(parts) > 0 {
		say(s.env.Stdout, "%s\n", strings.Join(parts, ", "))
	}
}
