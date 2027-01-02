package cli

import (
	"cmp"
	"encoding/json/jsontext"
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/up1x/up1x/cmd/up1x/internal/outcome"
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

// styles reports whether the command may write escapes to w, for colors and for the
// lines that tell how Runs go: to a terminal, for a person who does not turn
// them off.
func (e *Env) styles(w io.Writer, agent bool) bool {
	return !agent && e.isTerminal(w) && e.getenv("NO_COLOR") == "" && e.getenv("TERM") != "dumb"
}

// paint returns text in the color c where the command may write escapes. What
// comes from an object or a plugin goes through sudoers.Printable first. The
// color never tells more than the text does.
func (s *session) paint(c color, text string) string {
	if !s.styled {
		return text
	}
	return colored(c, text)
}

// colored returns text in the color c, if it is one.
func colored(c color, text string) string {
	if c == "" {
		return text
	}
	return "\x1b[" + string(c) + "m" + text + "\x1b[0m"
}

// signOfChange returns the sign of c. One of an object that stays as it is would make a
// Run that converges it, or has a warning.
func signOfChange(c apply.Change) sign {
	switch {
	case c.Op == apply.OpCreate:
		return signAdded
	case c.Op == apply.OpUpdate:
		return signChanged
	case c.Op == apply.OpDelete:
		return signRemoved
	case wouldRun(c):
		return signRunning
	default:
		return signWarning
	}
}

// wouldRun reports whether c is of a dry run and would make a Run. One that was made has a name,
// and a line of its own.
func wouldRun(c apply.Change) bool {
	return c.Converge != nil && c.Converge.Name == "" || c.Prune != nil && c.Prune.Name == ""
}

// printChanges writes a line for each object that changes, the new ones first and those that go
// last, with how its spec
// changes below it: only its name for a new one, whose spec is in the files. One
// that no longer has the suspend it was stopped with starts. What a dry run would run is
// behind the name, as no Run tells it then.
// As a plan, it tells the spec of a new one too, as it may come from a Package,
// and the traits of the Runs. held are the objects that the files no longer declare and
// that stay all the same. What the Project holds in a short form, such as services, is
// told only under the object that it makes.
func printChanges(s *session, changes []apply.Change, plan bool, held ...apply.HeldPrune) {
	below := func(text string) {
		say(s.env.Stdout, "%s%s\n", belowChange, s.env.signs(sudoers.Printable(text)))
	}
	order := []apply.Op{apply.OpCreate, apply.OpUpdate, apply.OpDelete, apply.OpNone}
	for _, c := range slices.SortedStableFunc(slices.Values(changes), func(a, b apply.Change) int {
		return cmp.Compare(slices.Index(order, a.Op), slices.Index(order, b.Op))
	}) {
		if c.Op == apply.OpNone && !wouldRun(c) && len(c.Warnings) == 0 {
			continue
		}
		s.listed = true
		var notes []string
		if c.Started {
			notes = append(notes, msg(msgStarts))
		}
		for _, r := range []*apply.RunRef{c.Converge, c.Prune} {
			switch {
			case r == nil || plan || r.Name != "":
			case r == c.Prune:
				notes = append(notes, msg(msgWouldRun, r.Action)+" ("+string(r.Traits.Complete().Reversibility)+")")
			default:
				notes = append(notes, msg(msgWouldRun, r.Action))
			}
		}
		name := outcome.Target(c.Target.Kind, c.Target.Name)
		say(s.env.Stdout, "%s\n", s.row(0, signOfChange(c), []column{{name, titleWidth}}, strings.Join(notes, ", ")))
		if plan || c.Op != apply.OpCreate {
			printDiff(s, shownDiff(c), c.Op == apply.OpCreate)
		}
		for _, r := range []*apply.RunRef{c.Converge, c.Prune} {
			if plan && r != nil {
				below("run " + r.Action + ": " + traitsText(r.Traits, false))
			}
		}
		if len(c.DroppedLabels) > 0 {
			below(msg(msgDroppedLabels, strings.Join(c.DroppedLabels, ", ")))
		}
		if len(c.UnmatchedPolicies) > 0 {
			below(msg(msgUnmatchedPolicies, strings.Join(c.UnmatchedPolicies, ", ")))
		}
		for _, w := range c.Warnings {
			say(s.env.Stdout, "%s%s %s\n", belowChange, s.paint(yellow, "warning:"), s.env.signs(sudoers.Printable(w)))
		}
	}
	for _, h := range held {
		s.listed = true
		why := msg(msgPruneRejected)
		if h.Condition == apply.ConditionPruneDenied {
			why = msg(msgPruneDenied, h.Policy)
		}
		say(s.env.Stdout, "%s\n", s.row(0, signWarning, []column{{outcome.Target(h.Target.Kind, h.Target.Name), titleWidth}}, why))
	}
}

// isProject reports whether c is that of the Project of the workspace.
func isProject(c apply.Change) bool {
	return c.Target.APIVersion == kinds.APIVersion && c.Target.Kind == kinds.Project
}

// withoutProject returns changes without that of the Project when another object changes too and
// no field of the Project itself does: any change of up1x.yaml changes the Project, which
// holds the short form.
func withoutProject(changes []apply.Change) []apply.Change {
	if !slices.ContainsFunc(changes, func(c apply.Change) bool { return c.Op != apply.OpNone && !isProject(c) }) {
		return changes
	}
	return slices.DeleteFunc(slices.Clone(changes), func(c apply.Change) bool {
		return isProject(c) && (c.Op != apply.OpUpdate || len(shownDiff(c)) == 0) && len(c.Warnings)+len(c.DroppedLabels)+len(c.UnmatchedPolicies) == 0
	})
}

// shownDiff returns the diff of c without what a Project holds in a short form, which is
// told under the object that it makes.
func shownDiff(c apply.Change) []apply.PatchOp {
	if !isProject(c) {
		return c.Diff
	}
	return slices.DeleteFunc(slices.Clone(c.Diff), func(op apply.PatchOp) bool {
		field, _, _ := strings.Cut(strings.TrimPrefix(op.Path, "/"), "/")
		return !kinds.IsReservedKey(field)
	})
}

const (
	// belowChange is the indent of what is told of a change below its object.
	belowChange = "      "
	// mostField is how long a line with what a field was and is may be, before each gets its own.
	mostField = 100
)

// printDiff writes for each field that changes what it was and what it is, or for a new object
// only what it is.
func printDiff(s *session, diff []apply.PatchOp, anew bool) {
	for _, op := range diff {
		name, unset := s.env.signs(sudoers.Printable(fieldName(op.Path))), msg(msgNotSet)
		was, is := unset, unset
		if op.Op != "add" {
			was = msg(msgNotShown)
			if op.Was != nil {
				was = s.env.signs(jsonText(op.Was))
			}
		}
		if op.Op != "remove" {
			is = s.env.signs(cmp.Or(jsonText(op.Value), "null"))
		}
		line := belowChange + name + ": "
		if !anew {
			line += was + " -> "
		}
		line += is
		oldLines, newLines := textLines(op.Was), textLines(op.Value)
		if oldLines == nil && newLines == nil && utf8.RuneCountInString(line) <= mostField {
			say(s.env.Stdout, "%s\n", line)
			continue
		}
		say(s.env.Stdout, "%s%s:\n", belowChange, name)
		if slices.Equal(oldLines, newLines) {
			// They differ in what lines do not show, such as the newline at the end.
			oldLines, newLines = nil, nil
		}
		for _, side := range []struct {
			sign  sign
			text  string
			lines []string
		}{{signRemoved, was, oldLines}, {signAdded, is, newLines}} {
			if side.text == unset {
				continue
			}
			if side.lines == nil {
				side.lines = []string{side.text}
			}
			for _, l := range side.lines {
				say(s.env.Stdout, "%s  %s %s\n", belowChange, s.sign(side.sign), strings.TrimRight(s.env.signs(l), " "))
			}
		}
	}
}

// textLines returns the lines of v when it is a text of many, each behind a bar, so that none
// passes for a value or for another line of the command, and nil for anything else.
func textLines(v any) []string {
	text, _ := v.(string)
	if !strings.Contains(text, "\n") {
		return nil
	}
	var out []string
	for l := range strings.Lines(text) {
		out = append(out, "| "+sudoers.Printable(strings.TrimSuffix(l, "\n")))
	}
	return out
}

// fieldName returns the field that the JSON Pointer ptr names as a person writes it, such as
// env.MODE, or ptr itself when that would not tell where a name in it ends.
func fieldName(ptr string) string {
	names := slices.Collect(jsontext.Pointer(ptr).Tokens())
	if slices.ContainsFunc(names, func(n string) bool { return n == "" || strings.ContainsAny(n, "./") }) {
		return ptr
	}
	return strings.Join(names, ".")
}

// summary counts the objects that a command made, changed and deleted, and those of its Runs
// that did not succeed or await an answer.
type summary struct {
	Created int `json:"created"`
	Updated int `json:"updated"`
	Deleted int `json:"deleted"`
	Failed  int `json:"failed"`
	Waiting int `json:"waiting"`
}

// summaryOf returns the summary of changes and of runs, of which those that the command
// waited for ended with codes.
func summaryOf(changes []apply.Change, runs []string, codes []int) (n summary) {
	for _, c := range changes {
		switch c.Op {
		case apply.OpCreate:
			n.Created++
		case apply.OpUpdate:
			n.Updated++
		case apply.OpDelete:
			// Without a Run, which a dry run does not name, it is gone at once, and
			// otherwise once that succeeded.
			if c.Prune == nil || c.Prune.Name == "" {
				n.Deleted++
			} else if i := slices.Index(runs, c.Prune.Name); i >= 0 && i < len(codes) && codes[i] == ExitSucceeded {
				n.Deleted++
			}
		default:
		}
	}
	for _, c := range codes {
		switch c {
		case ExitSucceeded:
		case ExitAwaiting:
			n.Waiting++
		default:
			n.Failed++
		}
	}
	return n
}

// gap ends the list that the command printed last, if any, with an empty line.
func (s *session) gap() {
	if s.listed {
		say(s.env.Stdout, "\n")
	}
	s.listed = false
}

// conclude writes, as the last line of a command that made changes and waited for their Runs,
// how many of the objects of changes did and how many Runs did not succeed, without what is zero. done is
// what the command did, or empty when the counts say it. Of a dry run it says what would change.
func conclude(s *session, done string, dryRun bool, changes []apply.Change) {
	s.gap()
	runs := len(s.waited)
	if dryRun {
		for _, c := range changes {
			if wouldRun(c) {
				runs++
			}
		}
	}
	n, of := summaryOf(changes, s.waited, s.codes), len(changes)
	if n == (summary{}) && runs == 0 {
		text := msg(msgNoChanges)
		switch {
		case of == 1:
			text += msg(msgInOneObject)
		case of > 1:
			text += msg(msgInObjects, of)
		}
		say(s.env.Stdout, "%s %s\n", s.sign(signSucceeded), text)
		return
	}
	created, updated, deleted := msgCreated, msgUpdated, msgDeleted
	if dryRun {
		done, created, updated, deleted = msg(msgDryRun), msgToCreate, msgToUpdate, msgToDelete
	}
	var parts []string
	for _, p := range []struct {
		n  int
		id string
		c  color
	}{
		{n.Created, created, ""},
		{n.Updated, updated, ""},
		{n.Deleted, deleted, ""},
		{n.Failed, msgFailed, red},
		{n.Waiting, msgAwaiting, yellow},
	} {
		if p.n > 0 {
			parts = append(parts, s.paint(p.c, msg(p.id, p.n)))
		}
	}
	if len(parts) == 0 {
		parts = []string{msg(msgNoObject)}
	}
	c := signSucceeded
	switch {
	case n.Failed > 0:
		c = signFailed
	case n.Waiting > 0:
		c = signWaits
	}
	if done != "" {
		done += ": "
	}
	say(s.env.Stdout, "%s %s%s\n", s.sign(c), done, strings.Join(parts, ", "))
}
