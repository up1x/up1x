package cli

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/up1x/up1x/cmd/up1x/internal/outcome"
	"github.com/up1x/up1x/cmd/up1x/internal/steps"
	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	kernelrun "github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/sudoers"
	"github.com/up1x/up1x/kernel/value"
)

// sign is what a line begins with to say how the thing that it is about stands.
type sign struct {
	// char is the sign itself, and word what stands for it where the locale is not UTF-8.
	char, word string
	color      color
}

var (
	signSucceeded = sign{"✓", "ok", green}
	signFailed    = sign{"✗", "failed", red}
	signRunning   = sign{"●", "run", ""}
	signWaits     = sign{"?", "waits", yellow}
	signSkipped   = sign{"-", "-", ""}
	signAdded     = sign{"+", "+", green}
	signChanged   = sign{"~", "~", yellow}
	signRemoved   = sign{"-", "-", red}
	signWarning   = sign{"!", "warn", yellow}
	signNote      = sign{"-", "note", ""}
)

// signOf returns the sign of a Run in the phase p.
func signOf(p kinds.Phase) sign {
	switch p {
	case kinds.PhaseSucceeded:
		return signSucceeded
	case kinds.PhasePending, kinds.PhaseRunning, kinds.PhaseCompensating:
		return signRunning
	case kinds.PhaseAwaitingInput, kinds.PhaseUnknown:
		return signWaits
	default:
		return signFailed
	}
}

// word returns how a Run in the phase p stands, as it follows the name of the Run.
func word(p kinds.Phase) string {
	switch p {
	case kinds.PhasePending, kinds.PhaseRunning, kinds.PhaseCompensating:
		return "is " + strings.ToLower(string(p))
	case kinds.PhaseAwaitingInput:
		return "awaits an answer"
	case kinds.PhaseUnknown:
		return "was cut off, so its outcome is not known"
	default:
		return strings.ToLower(string(p))
	}
}

// ascii reports whether the locale says that the terminal or the reader of the output does not
// take UTF-8. One that names no encoding, or that is not set, does not say so.
func (e *Env) ascii() bool {
	locale := cmp.Or(e.getenv("LC_ALL"), e.getenv("LC_CTYPE"), e.getenv("LANG"))
	locale, _, _ = strings.Cut(locale, "@")
	if locale == "C" || locale == "POSIX" {
		return true
	}
	_, encoding, named := strings.Cut(locale, ".")
	return named && !strings.EqualFold(strings.ReplaceAll(encoding, "-", ""), "utf8")
}

// signs returns text, which sudoers.Printable made, without the character that this puts in
// place of others where the locale is not UTF-8.
func (e *Env) signs(text string) string {
	if e.ascii() {
		return strings.ReplaceAll(text, string(utf8.RuneError), "?")
	}
	return text
}

// signText returns c as e shows it, without its color.
func (e *Env) signText(c sign) string {
	if e.ascii() {
		return c.word
	}
	return c.char
}

// sign returns c as the command shows it at the start of a line.
func (s *session) sign(c sign) string { return s.paint(c.color, s.env.signText(c)) }

// The least widths of the columns of a list, and the most that a long name widens them to: what
// is longer still moves only its own line.
const (
	nameWidth, mostName     = 8, 24
	targetWidth, mostTarget = 20, 32
	titleWidth, tookWidth   = 22, 4
	askedWidth              = 24
)

// column is a cell of a line and the width of its column.
type column struct {
	text  string
	width int
}

// row returns the line of a list at level, the first one 0, that begins with c: the columns, and
// then note, which has no column. Nothing in it controls the terminal or ends the line.
func (s *session) row(level int, c sign, columns []column, note string) string {
	text := s.env.signText(c)
	if s.env.ascii() {
		// The words are not as long as each other.
		text = pad(text, len(signFailed.word))
	}
	return strings.Repeat(" ", 2+4*level) + s.paint(c.color, text) + " " + s.cells(columns, note)
}

// cells returns columns, and then note, which has no column, as one line that controls nothing.
func (s *session) cells(columns []column, note string) string {
	var b strings.Builder
	for _, col := range append(columns, column{text: " " + note}) {
		b.WriteString(pad(s.env.signs(sudoers.Printable(col.text)), col.width) + "  ")
	}
	return strings.TrimRight(b.String(), " ")
}

// pad returns text with spaces up to width.
func pad(text string, width int) string {
	return text + strings.Repeat(" ", max(0, width-utf8.RuneCountInString(text)))
}

// printHints writes, below what a command concluded, each of hints: what it is for, and the
// command to run for it.
func printHints(s *session, indent string, hints [][2]string) {
	width := 0
	for _, h := range hints {
		width = max(width, utf8.RuneCountInString(h[0]))
	}
	for _, h := range hints {
		say(s.env.Stdout, "%s%s  %s\n", indent, pad(s.env.signs(sudoers.Printable(h[0])), width), h[1])
	}
}

// calledOf names the target and the action of r as a person types them after up1x run, such as
// deploy/test ship, without the action run.
func calledOf(r runObject) string {
	name := outcome.Target(r.Spec.Target.Kind, r.Spec.Target.Name)
	if r.Spec.Action == "run" {
		return name
	}
	return name + " " + r.Spec.Action
}

// titleOf is calledOf as one line.
func titleOf(r runObject) string { return sudoers.Printable(calledOf(r)) }

// stepTitle is titleOf after the name of the step that r is, if it is one.
func stepTitle(r runObject) string {
	if step := r.Metadata.Labels[kernelrun.LabelStep]; step != "" {
		return sudoers.Printable(step) + ": " + titleOf(r)
	}
	return titleOf(r)
}

// timeOf reads a time of the status of a Run, and reports whether there is one.
func timeOf(text string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339Nano, text)
	return t, err == nil
}

// ago tells when at was, such as 5m ago.
func ago(at time.Time) string { return shortDuration(time.Since(at)) + " ago" }

// when is ago, and for a time that is still to come tells how far off it is, such as in 5d.
func when(at time.Time) string {
	if left := time.Until(at); left > 0 {
		return "in " + shortDuration(left)
	}
	return ago(at)
}

// tookText returns how long something took, such as 3.2s or 1m5s.
func tookText(d time.Duration) string {
	if d = d.Round(100 * time.Millisecond); d < time.Minute {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	return d.Round(time.Second).String()
}

// tookOf returns how long the Run r took, nothing for one that never began, and for one that has
// not ended how long that is ago.
func tookOf(r runObject) string {
	from, began := timeOf(r.Status.StartedAt)
	to, ended := timeOf(r.Status.FinishedAt)
	switch {
	case !r.Status.Phase.Final():
		return ageOfRun(r).Truncate(time.Second).String()
	case began && ended:
		return tookText(to.Sub(from))
	}
	return ""
}

// runRow returns the line of the Run r in a list of Runs.
func (s *session) runRow(r runObject, note string) string {
	return s.row(0, signOf(r.Status.Phase), []column{{calledOf(r), titleWidth}, {tookOf(r), tookWidth}}, note)
}

// stepList is how the steps of a Run, and those below them, are listed.
type stepList struct {
	// planned are the steps that the action has, and none when they cannot be read.
	planned []kinds.PlacedStep
	// name and target are the widths of these columns. Without the one of targets all steps run
	// on the same Host, which then says nothing.
	name, target int
	// told are the questions and the skipped steps that have a line, and any is set once one of
	// the list was printed.
	told map[string]bool
	any  bool
	// asked is the version of the Run at which its questions were last read.
	asked string
}

// stepRow returns the line of r, the step named name, at level of the list l.
func (s *session) stepRow(l *stepList, level int, name string, r runObject, note string) string {
	return s.placedRow(l, level, signOf(r.Status.Phase), name, calledOf(r), tookOf(r), note)
}

func (s *session) placedRow(l *stepList, level int, c sign, name, target, took, note string) string {
	// The columns of a step further down are below those of the first level.
	columns := []column{{name, max(0, l.name-4*level)}}
	if l.target > 0 || level > 0 {
		columns = append(columns, column{target, l.target})
	}
	return s.row(level, c, append(columns, column{took, tookWidth}), note)
}

// stepName returns the name of r, a step of parent, or the id of the child of a Composition that
// it converges or deletes.
func stepName(parent, r runObject) string {
	for _, c := range parent.Status.Calls {
		if c.Run == r.Metadata.Name {
			return c.ID
		}
	}
	return cmp.Or(r.Metadata.Labels[kernelrun.LabelStep], r.Spec.Target.Name)
}

// plannedTarget returns what the step p runs, as calledOf does, or nothing for one that asks or
// whose target only its object tells.
func plannedTarget(p kinds.PlacedStep) string {
	t, err := p.ParseTarget()
	if p.Ask != nil || err != nil || t.Name == "" {
		return ""
	}
	return calledOf(runObject{Spec: kinds.RunSpec{Target: kinds.ObjectRef{Kind: t.Kind, Name: t.Name}, Action: p.Action}})
}

// listOf returns how the steps of the Run r are listed.
func (s *session) listOf(ctx context.Context, r runObject) *stepList {
	if l := s.lists[r.Metadata.Name]; l != nil {
		return l
	}
	l := &stepList{planned: s.plannedOf(ctx, r), name: nameWidth, target: targetWidth, told: map[string]bool{}}
	host := len(l.planned) > 0 && !r.Status.Orchestrator
	for _, p := range l.planned {
		if n := utf8.RuneCountInString(p.ID); n <= mostName {
			l.name = max(l.name, n)
		}
		if n := utf8.RuneCountInString(plannedTarget(p)); n <= mostTarget {
			l.target = max(l.target, n)
		}
		host = host && p.Target == l.planned[0].Target && strings.HasPrefix(p.Target, "host/")
	}
	if host {
		l.target = 0
	}
	if s.lists == nil {
		s.lists = map[string]*stepList{}
	}
	s.lists[r.Metadata.Name] = l
	return l
}

// plannedOf returns the steps that the action of the Run r has, those that its Definition writes
// or those of the spec of its target, or none when they cannot be read.
func (s *session) plannedOf(ctx context.Context, r runObject) []kinds.PlacedStep {
	get := func(ref api.Ref) (o object.Object, ok bool) {
		err := s.callOnce(ctx, api.MethodGet, api.GetParams{Ref: ref}, &o)
		return o, err == nil
	}
	var d api.Discovery
	if err := s.callOnce(ctx, api.MethodDiscover, nil, &d); err != nil {
		return nil
	}
	target := r.Spec.Target
	i := slices.IndexFunc(d.Kinds, func(k api.KindInfo) bool { return k.APIVersion == target.APIVersion && k.Names.Kind == target.Kind })
	if i < 0 {
		return nil
	}
	group, _, _ := strings.Cut(target.APIVersion, "/")
	def, ok := get(api.Ref{APIVersion: kinds.APIVersion, Kind: kinds.Definition, Name: d.Kinds[i].Names.Plural + "." + group})
	if !ok {
		return nil
	}
	var spec kinds.DefinitionSpec
	if err := value.UnmarshalValue(def.Spec, &spec); err != nil {
		return nil
	}
	i = slices.IndexFunc(spec.Actions, func(a kinds.Action) bool { return a.Name == r.Spec.Action })
	if i < 0 {
		return nil
	}
	a := spec.Actions[i]
	if a.StepsFrom == nil {
		return kinds.PlaceSteps(a.Steps, a.Finally)
	}
	var written map[string]any
	if j := r.Status.Judged; j != nil {
		written = j.Spec
	} else if o, ok := get(api.Ref{APIVersion: target.APIVersion, Kind: target.Kind, Name: target.Name}); ok && o.Metadata.Generation == r.Status.Generation {
		written = o.Spec
	}
	stepsIn := func(from *kinds.FieldRef) (items []kinds.StepItem) {
		if from != nil {
			v, _ := kinds.SpecField(written, from.Path)
			_ = value.UnmarshalValue(v, &items) // Without them there is no plan.
		}
		return items
	}
	return kinds.PlaceSteps(stepsIn(a.StepsFrom), stepsIn(a.FinallyFrom))
}

// stepLine is a line that is due of the step at index at of the plan.
type stepLine struct {
	at   int
	tell func() error
}

// tellSteps prints a line for each of ended, steps of the Run r that ended, for each question of
// its steps that was answered, and for each step that is known to be skipped, in the order of the
// steps. Below one that failed are those below it that did, and the end of the log.
func (s *session) tellSteps(ctx context.Context, r runObject, ended []runObject) error {
	l := s.listOf(ctx, r)
	due, err := s.answersOf(ctx, r, l)
	if err != nil {
		return err
	}
	for _, step := range ended {
		name := stepName(r, step)
		due = append(due, stepLine{l.index(name), func() error { return s.tellStep(ctx, l, 0, name, step, false) }})
	}
	slices.SortStableFunc(due, func(a, b stepLine) int { return cmp.Compare(a.at, b.at) })
	for _, line := range due {
		// One that waits for others than those before it may still run.
		if !slices.ContainsFunc(l.planned, func(p kinds.PlacedStep) bool { return p.Needs != nil }) {
			s.tellSkipped(r, l, line.at)
		}
		l.any = true
		if err := line.tell(); err != nil {
			return err
		}
	}
	if r.Status.Phase.Final() {
		s.tellSkipped(r, l, len(l.planned))
	}
	return nil
}

// index returns the place of the step named name, or -1 when it is not known.
func (l *stepList) index(name string) int {
	return slices.IndexFunc(l.planned, func(p kinds.PlacedStep) bool { return p.ID == name })
}

// tellSkipped prints a line for each of the first n steps of l, those of the Run r, that did not
// run and has none yet. A retry does not tell a question that it skips from one whose answer it
// reuses, and has the other steps that it reuses among its calls.
func (s *session) tellSkipped(r runObject, l *stepList, n int) {
	reuses := r.Spec.RetryOf != "" && !r.Spec.FromStart
	if r.Spec.DryRun || !l.any && len(r.Status.Calls) == 0 && r.Status.Phase != kinds.PhaseSucceeded {
		return
	}
	for _, p := range l.planned[:max(0, n)] {
		if l.told[p.ID] || called(r, p.ID) || p.Ask != nil && (reuses || !r.Status.Phase.Final()) {
			continue
		}
		l.told[p.ID], l.any = true, true
		c, note := signSkipped, "skipped"
		if failedAt(r) == p.ID {
			c, note = signFailed, "could not run"
		}
		say(s.env.Stdout, "%s\n", s.placedRow(l, 0, c, p.ID, plannedTarget(p), "", note))
	}
}

// called reports whether the Run r made, or reuses, a Run for its step id.
func called(r runObject, id string) bool {
	return slices.ContainsFunc(r.Status.Calls, func(c kinds.RunCall) bool { return c.ID == id })
}

// answersOf returns the lines of the questions of the steps of the Run r that were answered and
// have none yet.
func (s *session) answersOf(ctx context.Context, r runObject, l *stepList) (due []stepLine, err error) {
	version := r.Metadata.ResourceVersion
	if version != "" && l.asked == version || !slices.ContainsFunc(l.planned, func(p kinds.PlacedStep) bool { return p.Ask != nil && !l.told[p.ID] }) {
		return nil, nil
	}
	var all []inputObject
	p := api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: r.Metadata.Name, Subresource: api.SubInput}
	if err := s.call(ctx, api.MethodGet, p, &all); err != nil && !steps.Refused(err) {
		return nil, err
	}
	l.asked = version
	for _, in := range all {
		id, answers := in.Metadata.Labels[kernelrun.LabelStep], in.Status.Answers
		at := l.index(id)
		if at < 0 || l.told[id] || in.Status.Phase != kinds.InputSatisfied || len(answers) == 0 {
			continue
		}
		l.told[id] = true
		due = append(due, stepLine{at, func() error {
			// The answer stands where the others have how long they took.
			say(s.env.Stdout, "%s\n", s.placedRow(l, 0, signSucceeded, id, in.Spec.Prompt, answers[len(answers)-1].Value, ""))
			return nil
		}})
	}
	return due, nil
}

// passSteps makes tellSteps not tell of the questions that were answered and the steps that
// were skipped before the command began to wait for the Run r.
func (s *session) passSteps(ctx context.Context, r runObject) {
	if !steps.Has(r) {
		return
	}
	l := s.listOf(ctx, r)
	_, _ = s.answersOf(ctx, r, l) // What cannot be read now is told once it can.
	last := -1
	for _, c := range r.Status.Calls {
		last = max(last, l.index(c.ID))
	}
	for _, p := range l.planned[:last+1] {
		if p.Ask == nil && !called(r, p.ID) {
			l.told[p.ID] = true
		}
	}
}

// tellStep prints the line of r, the step named name, at level of the list l, and why it failed
// below it.
func (s *session) tellStep(ctx context.Context, l *stepList, level int, name string, r runObject, logged bool) error {
	below, err := s.failedBelow(ctx, r)
	if err != nil {
		return err
	}
	say(s.env.Stdout, "%s\n", s.stepRow(l, level, name, r, s.noteOf(r, below)))
	return s.tellBelow(ctx, l, level+1, r, below, logged)
}

// tellBelow prints, at level, why the Run r failed: below, those of its steps that did, or the
// end of its log unless logged says that it was printed.
func (s *session) tellBelow(ctx context.Context, l *stepList, level int, r runObject, below []runObject, logged bool) error {
	for _, step := range below {
		if err := s.tellStep(ctx, l, level, stepName(r, step), step, false); err != nil {
			return err
		}
	}
	if logged || phaseCode(r.Status.Phase) != ExitFailed || steps.Has(r) {
		return nil
	}
	// What a kernel that went away did not tell is still in the log.
	if err := s.printTail(ctx, r.Metadata.Name, strings.Repeat(" ", 2+4*level)); err != nil && !s.away(err) && !steps.Refused(err) {
		return err
	}
	return nil
}

// failedBelow returns the steps of the Run r that did not succeed, once r did not either.
func (s *session) failedBelow(ctx context.Context, r runObject) ([]runObject, error) {
	if !outcome.Failed(r.Status.Phase) {
		return nil, nil
	}
	below, err := steps.Of(ctx, s.call, r)
	return slices.DeleteFunc(below, func(c runObject) bool { return !outcome.Failed(c.Status.Phase) }), err
}

// noteOf returns what the line of the Run r says after how long it took: nothing for one that
// succeeded or goes on, and else why it did not, which below, its steps that failed, may tell.
func (s *session) noteOf(r runObject, below []runObject) string {
	p := r.Status.Phase
	if !p.Final() || p == kinds.PhaseSucceeded {
		return ""
	}
	why := causeOf(r, below)
	if p == kinds.PhaseFailed {
		return why
	}
	return word(p) + afterWord(p, why)
}

// afterWord returns why as it follows what word says of the phase p, without saying that again.
func afterWord(p kinds.Phase, why string) string {
	if w := word(p); len(why) >= len(w) && strings.EqualFold(why[:len(w)], w) {
		return why[len(w):]
	}
	if why != "" {
		return ": " + why
	}
	return ""
}

// causeOf returns why the Run r did not succeed, without what the lines of below, its steps that
// failed, say already. The text comes from a plugin.
func causeOf(r runObject, below []runObject) string {
	e := r.Status.Error
	if e == nil {
		return ""
	}
	text := cmp.Or(e.Message, e.Reason)
	if e.Reason == reasonExitCode {
		// Which program it was the name of the step tells, or its log.
		if _, code, ok := strings.CutLast(text, " exited with "); ok {
			return code
		}
	}
	if len(below) > 0 {
		for _, b := range below {
			why := string(b.Status.Phase)
			if be := b.Status.Error; be != nil {
				why = cmp.Or(be.Message, be.Reason)
			}
			for _, c := range r.Status.Calls {
				if c.Run == b.Metadata.Name {
					text = strings.Replace(text, "step "+c.ID+" failed: "+why, "", 1)
					text = strings.Replace(text, "call "+c.ID+" failed: "+why, "", 1)
				}
			}
		}
		if before, _, ok := strings.CutLast(text, "; the steps that succeeded: ["); ok {
			text = before
		}
		text = strings.Trim(text, "; ")
	}
	if text == "" || strings.EqualFold(text, string(r.Status.Phase)) {
		return ""
	}
	if e.Reason == string(r.Status.Phase) {
		return text
	}
	return text + " (" + e.Reason + ")"
}

// reasonExitCode is the reason of a program that failed.
const reasonExitCode = "ExitCode"

// failedAt returns the name of the step that made the Run r fail, if one did.
func failedAt(r runObject) string {
	if r.Status.Error == nil || r.Status.Error.Reason != kernelrun.ReasonCallFailed {
		return ""
	}
	details, _ := r.Status.Error.Details.(map[string]any)
	step, _ := details["failed"].(string)
	return step
}

// tellRun prints how the Run r, which the command waited for, ended. One that is told as a whole
// gets a conclusion below the lines of its steps, and any other a line of a list. logged says
// that its log was printed.
func (s *session) tellRun(ctx context.Context, r runObject, logged bool) error {
	below, err := s.failedBelow(ctx, r)
	if err != nil {
		return err
	}
	var hints [][2]string
	if r.Status.StartedAt != "" && r.Status.Phase != kinds.PhaseSucceeded && (steps.Has(r) || r.Status.Logs != kinds.LogsEphemeral) {
		hints = append(hints, [2]string{msg(msgWholeLog), "up1x logs " + shortID(r.Metadata.Name)})
	}
	if !s.whole() {
		say(s.env.Stdout, "%s\n", s.runRow(r, s.noteOf(r, below)))
		if len(below) > 0 {
			err = s.tellBelow(ctx, s.listOf(ctx, r), 1, r, below, logged)
		} else {
			err = s.tellBelow(ctx, nil, 1, r, nil, logged)
		}
		printHints(s, "      ", hints)
		return err
	}
	if s.follows {
		// Its whole follows, and concludes.
		return s.tellStep(ctx, &stepList{name: nameWidth, target: targetWidth}, 0, stepName(runObject{}, r), r, logged)
	}
	if l := s.lists[r.Metadata.Name]; l != nil && l.any {
		say(s.env.Stdout, "\n")
	}
	text := titleOf(r) + " " + word(r.Status.Phase)
	if step := failedAt(r); step != "" {
		text += " at " + step
		if again, ok := s.retryOf(ctx, r, step); ok {
			hints = slices.Insert(hints, 0, again)
		}
	}
	if took := tookOf(r); took != "" && r.Status.Phase == kinds.PhaseSucceeded {
		text += " in " + took
	} else if took != "" {
		text += " after " + took
	}
	text += afterWord(r.Status.Phase, causeOf(r, below))
	say(s.env.Stdout, "%s %s\n", s.sign(signOf(r.Status.Phase)), s.env.signs(sudoers.Printable(text)))
	if !steps.Has(r) {
		err = s.tellBelow(ctx, nil, 0, r, nil, logged)
	}
	printHints(s, "  ", hints)
	return err
}

// retryOf returns the hint that runs r again, which failed at step: the retry of the Run at the top
// of those that r is a step of, as a step has none of its own. There is none to give to a
// caller who may not read that Run.
func (s *session) retryOf(ctx context.Context, r runObject, step string) ([2]string, bool) {
	top, err := s.topOf(ctx, r)
	if err != nil {
		return [2]string{}, false
	}
	again := "up1x run retry " + shortID(top.Metadata.Name)
	for _, of := range []runObject{r, top} {
		if slices.ContainsFunc(s.listOf(ctx, of).planned, func(p kinds.PlacedStep) bool { return p.Finally && called(of, p.ID) }) {
			// What cleaned up may have undone what the steps did.
			return [2]string{msg(msgStartOver), again + " --from-start"}, true
		}
	}
	return [2]string{msg(msgGoOnFrom, step), again}, true
}

// tellOpen prints how the Run r stands, which the command no longer waits for though it has not
// ended.
func (s *session) tellOpen(r runObject) {
	id := " (" + shortID(r.Metadata.Name) + ")"
	if s.whole() {
		say(s.env.Stdout, "%s %s %s%s\n", s.sign(signOf(r.Status.Phase)), titleOf(r), word(r.Status.Phase), id)
		return
	}
	say(s.env.Stdout, "%s\n", s.runRow(r, word(r.Status.Phase)+id))
}
