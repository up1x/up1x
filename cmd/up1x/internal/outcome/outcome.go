// Package outcome says, for the clients of the kernel, what came of a call: how a Run
// stands, with the end of its log and its steps, and what an apply or a delete changed.
// The command line with -o and the MCP server answer in the same form.
package outcome

import (
	"cmp"
	"context"
	"strings"
	"time"

	"github.com/up1x/up1x/cmd/up1x/internal/steps"
	"github.com/up1x/up1x/cmd/up1x/internal/why"
	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/ids"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/run"
)

// MaxLogEnd bounds, in bytes, the end of a log that comes with a Run.
const MaxLogEnd = 16 << 10

// Run is how a Run stands.
type Run struct {
	Run string `json:"run"`
	// Step is the name of the step that the Run is.
	Step   string `json:"step,omitzero"`
	Target string `json:"target,omitzero"`
	Action string `json:"action,omitzero"`
	// Phase is the last one known, and empty when none is.
	Phase   kinds.Phase     `json:"phase,omitzero"`
	DryRun  bool            `json:"dryRun,omitzero"`
	Plan    map[string]any  `json:"plan,omitzero"`
	Outputs map[string]any  `json:"outputs,omitzero"`
	Error   *kinds.RunError `json:"error,omitzero"`
	// Log is the end of what the Run printed, as text.
	Log string `json:"log,omitzero"`
	// Steps are the Runs that the Run made, in that order, each with Error and Log only
	// when it failed.
	Steps []Run `json:"steps,omitzero"`
	// Why says why the Run asks for an approval, for the person who gives it.
	Why []string `json:"why,omitzero"`
	// Next is what to do about a Run that has not ended, or whose answer is
	// not whole.
	Next string `json:"next,omitzero"`
}

// Of returns how o stands, without its log, its steps and what to do next.
func Of(o steps.Run) Run {
	return Run{
		Run: o.Metadata.Name, Step: o.Metadata.Labels[run.LabelStep], Target: Target(o.Spec.Target.Kind, o.Spec.Target.Name), Action: o.Spec.Action, Phase: o.Status.Phase,
		DryRun: o.Spec.DryRun, Plan: o.Status.Plan, Outputs: o.Status.Outputs, Error: o.Status.Error,
	}
}

// Target returns an object as a person names it, such as deploy/test.
func Target(kind, name string) string { return strings.ToLower(kind) + "/" + name }

// BehalfOf returns the object that a plugin made the Run with spec for, as Target gives it,
// such as the Trigger trigger/nightly, or nothing when there is none.
func BehalfOf(spec kinds.RunSpec) string {
	kind, name, ok := strings.Cut(spec.OnBehalfOf, "/")
	if !ok {
		return ""
	}
	kind, _, _ = strings.Cut(kind, ".") // Its group, which a plugin may write.
	return Target(kind, name)
}

// Brief is a Run as a list tells of it.
type Brief struct {
	Run       string      `json:"run"`
	Target    string      `json:"target,omitzero"`
	Action    string      `json:"action,omitzero"`
	Phase     kinds.Phase `json:"phase,omitzero"`
	Principal string      `json:"principal,omitzero"`
	// OnBehalfOf is the object that a plugin made the Run for, such as trigger/nightly.
	OnBehalfOf string    `json:"onBehalfOf,omitzero"`
	Created    time.Time `json:"created,omitzero"`
}

// BriefOf returns o as a list tells of it.
func BriefOf(o steps.Run) Brief {
	return Brief{
		Run: o.Metadata.Name, Target: Target(o.Spec.Target.Kind, o.Spec.Target.Name), Action: o.Spec.Action, Phase: o.Status.Phase,
		Principal: o.Spec.Principal, OnBehalfOf: BehalfOf(o.Spec), Created: CreatedAt(o.Metadata.Name),
	}
}

// CreatedAt returns when what has id was made, which that tells, or zero when it does not.
func CreatedAt(id string) time.Time {
	at, _ := ids.Time(id)
	return at.UTC()
}

// Say adds text to Next, once.
func (r *Run) Say(text string) {
	if !strings.Contains(r.Next, text) {
		r.Next = strings.TrimSpace(r.Next + " " + text)
	}
}

// Change is a change of an object, with the object as Target gives it.
type Change struct {
	apply.Change
	Target string `json:"target"`
}

// Changes returns those of all, the changes of an apply or a delete, that tell something. Of
// one that was made, its Runs tell the rest, and as the change was written before they ran,
// what it says of them is old.
func Changes(all []apply.Change, dryRun bool) []Change {
	out := []Change{}
	for _, c := range all {
		if !dryRun {
			c.Converge, c.Prune = nil, nil
		}
		if c.Op != apply.OpNone || c.Converge != nil || c.Prune != nil || len(c.Warnings) > 0 {
			out = append(out, Change{Change: c, Target: Target(c.Target.Kind, c.Target.Name)})
		}
	}
	return out
}

// Failed reports whether a Run in the phase p has something to tell of why it did not
// succeed.
func Failed(p kinds.Phase) bool {
	return p == kinds.PhaseUnknown || p.Final() && p != kinds.PhaseSucceeded
}

// Words are how a Run tells its reader what to do.
type Words struct {
	// Cannot is said after who answers a question, to a reader who may not.
	Cannot string
	// Again says how to look again at the Run named run, which goes on by itself or not.
	Again func(run string, goes bool) string
	// Log and Steps say how to read the whole log and all steps of the Run named run.
	Log, Steps func(run string) string
}

// Reader reads how Runs stand.
type Reader struct {
	Call  steps.Call
	Words Words
	// Whole makes each log a whole one rather than its end, and gives a step that succeeded
	// its log too.
	Whole bool
}

// End is the end of the log of a Run. More says that there is more of it to read.
type End struct {
	Text string
	More bool
}

// Tail keeps of what is written to it as much as its End needs.
type Tail []byte

func (t *Tail) Write(b []byte) (int, error) {
	// One byte more tells whether a line begins where the rest does.
	all := append(*t, b...)
	*t = all[max(0, len(all)-MaxLogEnd-1):]
	return len(b), nil
}

// End returns whole lines, or of one line that is longer than MaxLogEnd, whole characters.
func (t Tail) End() End {
	return End{string(steps.LogEnd(t, MaxLogEnd)), len(t) > MaxLogEnd}
}

// LogEnd returns the end of the log of the Run named name, or all of it for Whole. It is empty
// when the caller may not read it.
//
// shortcut: it reads the log from its start; let api/get give the end of one when logs
// grow so long that this takes too long.
func (r Reader) LogEnd(ctx context.Context, name string) End {
	var tail Tail
	var whole strings.Builder
	p := api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: name, Subresource: api.SubLogs}
	for {
		var logs api.Logs
		if err := r.Call(ctx, api.MethodGet, p, &logs); err != nil {
			return End{More: !steps.Refused(err)}
		}
		for _, e := range logs.Entries {
			if r.Whole {
				whole.WriteString(e.Data)
			} else {
				_, _ = tail.Write([]byte(e.Data))
			}
		}
		if p.After = logs.Next; logs.Ended || len(logs.Entries) == 0 {
			if r.Whole {
				return End{Text: whole.String()}
			}
			return tail.End()
		}
	}
}

// Read returns how the Run named name stands now, with its log and its steps. held are the
// ends of the logs that were read before, as the kernel lets go of some soon.
func (r Reader) Read(ctx context.Context, name string, held map[string]End) (Run, error) {
	var o steps.Run
	if err := r.Call(ctx, api.MethodGet, api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: name}, &o); err != nil {
		return Run{Run: name}, err
	}
	out := Of(o)
	if !out.Phase.Final() {
		_, out.Next, out.Why, _ = r.Outlook(ctx, o)
	}
	r.Tell(ctx, &out, o, held)
	return out, nil
}

// Tell adds to info the end of the log of o, which it is about, and the steps of o. What
// cannot be read is left out, and Next then says how to ask for it.
func (r Reader) Tell(ctx context.Context, info *Run, o steps.Run, held map[string]End) {
	r.tellLog(ctx, info, held)
	r.tellSteps(ctx, info, o, held)
}

func (r Reader) tellLog(ctx context.Context, info *Run, held map[string]End) {
	end, ok := held[info.Run]
	if !ok {
		end = r.LogEnd(ctx, info.Run)
	}
	if info.Log = end.Text; end.More {
		info.Say(r.Words.Log(info.Run))
	}
}

// tellSteps adds to info the steps of o, which it is about, in the order they were made.
func (r Reader) tellSteps(ctx context.Context, info *Run, o steps.Run, held map[string]End) {
	below, err := steps.Of(ctx, r.Call, o)
	if err != nil {
		info.Say(r.Words.Steps(info.Run))
		return
	}
	for _, c := range below {
		step := Of(c)
		step.Plan, step.Outputs, step.DryRun = nil, nil, false
		if !Failed(step.Phase) {
			step.Error = nil
		}
		if r.Whole || Failed(step.Phase) {
			r.tellLog(ctx, &step, held)
		}
		r.tellSteps(ctx, &step, c, held)
		info.Steps = append(info.Steps, step)
	}
}

// Outlook returns the steps of o, a Run that has not ended, that have not ended either, and
// what to do about o, with why it or its steps ask for an approval. It reports whether nothing
// of o goes on until a person answers. When that cannot be read, next says so, and o counts
// as going on.
func (r Reader) Outlook(ctx context.Context, o steps.Run) (open []steps.Run, next string, why []string, rests bool) {
	var stuck bool
	var err error
	if p := o.Status.Phase; p != kinds.PhaseAwaitingInput && p != kinds.PhaseUnknown {
		open, stuck, err = steps.Open(ctx, r.Call, o)
	}
	if err == nil {
		next, why, rests, err = r.next(ctx, o, open, stuck)
	}
	if err != nil {
		return open, r.again("The Run has not ended. What it or its steps wait for could not be read.", o.Metadata.Name, true), nil, false
	}
	return open, next, why, rests
}

// again returns text, and then how to look at the Run named name again.
func (r Reader) again(text, name string, goes bool) string {
	return strings.TrimSpace(text + " " + r.Words.Again(name, goes))
}

// why returns why the Run named name asks for an approval, as far as that can be read: it
// only helps the reader tell the person.
func (r Reader) why(ctx context.Context, name string) []string {
	var ins []object.Object
	p := api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: name, Subresource: api.SubInput}
	if err := r.Call(ctx, api.MethodGet, p, &ins); err != nil {
		return nil
	}
	for _, in := range ins {
		plan, _ := in.Spec["plan"].(map[string]any)
		if in.Status["phase"] == string(kinds.InputPending) && plan != nil {
			return why.Lines(plan)
		}
	}
	return nil
}

// next says what to do about o, a Run that has not ended, and why it or its steps ask for an
// approval. open are its steps that have not ended, and stuck whether they all wait for a
// person, as steps.Open gives them. It reports whether nothing of o goes on until a person
// answers.
func (r Reader) next(ctx context.Context, o steps.Run, open []steps.Run, stuck bool) (next string, why []string, rests bool, err error) {
	name := o.Metadata.Name
	if p := o.Status.Phase; p == kinds.PhaseAwaitingInput || p == kinds.PhaseUnknown {
		if p == kinds.PhaseAwaitingInput {
			why = r.why(ctx, name)
		}
		return r.again("A person answers this in their own terminal: up1x approve "+name+"."+r.Words.Cannot, name, false), why, true, nil
	}
	rests = stuck
	if o.Behind, err = steps.Behind(ctx, r.Call, o); err != nil {
		return "", nil, false, err
	}
	// behind tells whose answers step, a Run called title, waits for.
	behind := func(title string, step steps.Run) {
		next += title + " waits for run/" + run.WaitsForRun(step.Status) + ", which awaits an answer. "
		for _, asks := range step.Behind {
			next += "A person gives it in their own terminal: up1x approve " + asks + ". "
			why = append(why, r.why(ctx, asks)...)
		}
	}
	if len(o.Behind) > 0 {
		behind("The Run", o)
		rests = true
	}
	goes := cmp.Or(run.WaitsFor(o.Status), "goes on")
	if o.Status.Cancelling {
		goes = "is cancelled, and ends once the step that runs stopped and its finally steps, if any, ran"
	}
	for _, step := range open {
		title := steps.Title(step)
		if step.Status.Phase == kinds.PhaseAwaitingInput {
			next += "A person answers its step " + title + " in their own terminal: up1x approve " + step.Metadata.Name + ". "
			why = append(why, r.why(ctx, step.Metadata.Name)...)
		} else if len(step.Behind) > 0 {
			behind("Its step "+title, step)
		} else if w := run.WaitsFor(step.Status); w != "" {
			goes = "goes on, and its step " + title + " " + w
		}
	}
	if next != "" {
		return r.again(strings.TrimSpace(next)+r.Words.Cannot, name, !rests), why, rests, nil
	}
	return r.again("The Run "+goes+".", name, !rests), nil, false, nil
}
