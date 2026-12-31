package mcp

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/up1x/up1x/cmd/up1x/internal/steps"
	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/value"
)

const (
	// maxWait is how many seconds up1x_get waits for a Run at most: clients give up on
	// a call after 60, by default.
	maxWait = 50
	// lookTime is how long one look at the steps of a Run may take while a call waits for it,
	// and readTime how long it reads logs and steps once it waits no more. With maxWait they
	// take less than those 60 seconds.
	lookTime = 2 * time.Second
	readTime = 5 * time.Second
	// maxLogEnd bounds, in bytes, the end of a log that comes with a Run.
	maxLogEnd = 16 << 10
	// maxSteps is how many steps one answer tells of.
	maxSteps = 500
)

// logEnd is the end of the log of a Run. More says that there is more of it to read.
type logEnd struct {
	text string
	more bool
}

// stand is how a Run stood when a call waited for it no longer.
type stand struct {
	run  steps.Run
	next string
	why  []string
	// held are the ends of the logs of its steps that failed meanwhile and whose logs
	// the kernel lets go of soon after.
	held map[string]logEnd
}

// await returns how the Run named name stands once it ended, once nothing of it goes on
// until a person answers, or at deadline. With an error, which only the Run itself gives, it
// returns the last that it knows. What cannot be read of its steps does not end the wait.
func (s *server) await(ctx context.Context, name string, deadline time.Time) (stand, error) {
	st := stand{held: map[string]logEnd{}}
	var failing failedSteps
	for {
		var r steps.Run
		if err := s.Call(ctx, api.MethodGet, api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: name}, &r); err != nil {
			return st, err
		}
		st.run, st.next, st.why = r, "", nil
		if r.Status.Phase.Final() {
			return st, nil
		}
		lctx, cancel := lookUntil(ctx, deadline)
		open, next, why, rests := s.outlook(lctx, r)
		st.next, st.why = next, why
		s.hold(lctx, append(open, r), &failing, st.held)
		cancel()
		if rests || !time.Now().Before(deadline) {
			return st, nil
		}
		pause(ctx)
	}
}

// lookUntil bounds one look at the steps of a Run that is waited for until deadline: to the
// lookTime, and all of them together to the lookTime past deadline.
func lookUntil(ctx context.Context, deadline time.Time) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithDeadline(ctx, deadline.Add(lookTime))
	lctx, lcancel := context.WithTimeout(ctx, lookTime)
	return lctx, func() { lcancel(); cancel() }
}

// outlook returns the steps of r, a Run that has not ended, that have not ended either, and
// what next says of r. When that cannot be read, next says so, and r counts as going on.
func (s *server) outlook(ctx context.Context, r steps.Run) (open []steps.Run, next string, why []string, rests bool) {
	var stuck bool
	var err error
	if p := r.Status.Phase; p != kinds.PhaseAwaitingInput && p != kinds.PhaseUnknown {
		open, stuck, err = steps.Open(ctx, s.Call, r)
	}
	if err == nil {
		next, why, rests, err = s.next(ctx, r, open, stuck)
	}
	if err != nil {
		return open, fmt.Sprintf("The Run has not ended. What it or its steps wait for could not be read. Read it again with up1x_get run/%s and wait %d.", r.Metadata.Name, maxWait), nil, false
	}
	return open, next, why, rests
}

// failedSteps are the steps of a Run that failed while a call waited for it: ended gives
// each once, and unread are those whose logs are still to be read.
type failedSteps struct {
	ended  steps.Ended
	unread []string
}

// hold reads into held the ends of the logs that the kernel lets go of soon, of the steps
// of runs that failed. What cannot be read now is read with the next look.
func (s *server) hold(ctx context.Context, runs []steps.Run, failing *failedSteps, held map[string]logEnd) {
	for _, r := range runs {
		below, _ := failing.ended.Below(ctx, s.Call, r)
		for _, step := range below {
			if failed(step.Status.Phase) && step.Status.Logs == kinds.LogsEphemeral {
				failing.unread = append(failing.unread, step.Metadata.Name)
			}
		}
	}
	failing.unread = slices.DeleteFunc(failing.unread, func(name string) bool {
		end := s.logEnd(ctx, name)
		if end.text == "" && end.more {
			return false
		}
		held[name] = end
		return true
	})
}

// pause waits until it is time to look at a Run again.
func pause(ctx context.Context) {
	select {
	case <-ctx.Done():
	case <-time.After(pollInterval):
	}
}

// failed reports whether a Run in the phase p has something to tell of why it did not
// succeed.
func failed(p kinds.Phase) bool {
	return p == kinds.PhaseUnknown || p.Final() && p != kinds.PhaseSucceeded
}

// tell adds to r the end of the log of o, which it is about, and the steps of o. What
// cannot be read is left out, and Next then says how to ask for it.
func (s *server) tell(ctx context.Context, r *runInfo, o steps.Run, held map[string]logEnd) {
	r.log(s.logEnd(ctx, o.Metadata.Name))
	s.tellSteps(ctx, r, o, held)
}

// tellSteps adds to r the steps of o, which it is about, in the order they were made.
func (s *server) tellSteps(ctx context.Context, r *runInfo, o steps.Run, held map[string]logEnd) {
	below, err := steps.Of(ctx, s.Call, o)
	if err != nil {
		r.say(allSteps(r.Run))
		return
	}
	for _, c := range below {
		step := runInfo{Run: c.Metadata.Name, Step: c.Metadata.Labels[run.LabelStep], Target: c.Spec.Target.Kind + "/" + c.Spec.Target.Name, Action: c.Spec.Action, Phase: c.Status.Phase}
		if failed(step.Phase) {
			step.Error = c.Status.Error
			end, ok := held[step.Run]
			if !ok {
				end = s.logEnd(ctx, step.Run)
			}
			step.log(end)
		}
		s.tellSteps(ctx, &step, c, held)
		r.Steps = append(r.Steps, step)
	}
}

// logEnd returns the end of the log of the Run named run: whole lines, or of one line that
// is longer than maxLogEnd, whole characters. It is empty when the caller may not read it.
//
// shortcut: it reads the log from its start; let api/get give the end of one when logs
// grow so long that this takes more than the readTime.
func (s *server) logEnd(ctx context.Context, run string) logEnd {
	var end []byte
	p := api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: run, Subresource: api.SubLogs}
	for {
		var logs api.Logs
		if err := s.Call(ctx, api.MethodGet, p, &logs); err != nil {
			return logEnd{more: !steps.Refused(err)}
		}
		for _, e := range logs.Entries {
			// One byte more tells whether a line begins where the rest does.
			end = append(end, e.Data...)
			end = end[max(0, len(end)-maxLogEnd-1):]
		}
		if p.After = logs.Next; logs.Ended || len(logs.Entries) == 0 {
			break
		}
	}
	return logEnd{string(steps.LogEnd(end, maxLogEnd)), len(end) > maxLogEnd}
}

func (r *runInfo) log(end logEnd) {
	if r.Log = end.text; end.more {
		r.say(allLog(r.Run))
	}
}

// say adds text to Next, once.
func (r *runInfo) say(text string) {
	if !strings.Contains(r.Next, text) {
		r.Next = strings.TrimSpace(r.Next + " " + text)
	}
}

// dropResult takes the log and the steps from r, and says how to read them.
func (r *runInfo) dropResult() {
	if len(r.Steps) > 0 {
		r.say(allSteps(r.Run))
	}
	r.Log, r.Steps = "", nil
	r.say(allLog(r.Run))
}

func allLog(run string) string {
	return "There is more of its log: read it with up1x_get run/" + run + " and the subresource logs."
}

func allSteps(run string) string {
	return "It has more steps: list them with up1x_get run/" + run + " and the subresource runs."
}

// trim leaves in runs, which one answer tells of, maxSteps steps and maxLogText of logs.
// Those that failed keep theirs before the others.
func trim(runs []runInfo) {
	if countSteps(runs) > maxSteps {
		dropSteps(runs, func(r runInfo) bool { return r.Phase == kinds.PhaseSucceeded })
	}
	left := maxSteps
	if countSteps(runs) > maxSteps {
		dropSteps(runs, func(runInfo) bool { left--; return left < 0 })
	}
	left = maxLogText
	trimLogs(runs, true, &left)
	trimLogs(runs, false, &left)
}

func countSteps(runs []runInfo) int {
	n := 0
	for _, r := range runs {
		n += len(r.Steps) + countSteps(r.Steps)
	}
	return n
}

func dropSteps(runs []runInfo, gone func(runInfo) bool) {
	for i := range runs {
		r := &runs[i]
		n := len(r.Steps)
		if r.Steps = slices.DeleteFunc(r.Steps, gone); len(r.Steps) < n {
			r.say(allSteps(r.Run))
		}
		dropSteps(r.Steps, gone)
	}
}

// trimLogs takes from left what the logs of runs take that failed, or of those that did
// not, and removes each that takes more than is left.
func trimLogs(runs []runInfo, ofFailed bool, left *int) {
	for i := range runs {
		r := &runs[i]
		if r.Log != "" && failed(r.Phase) == ofFailed {
			// A log is text that a kernel sent as JSON, so this cannot fail.
			b, _ := jcs.Marshal(r.Log)
			if len(b) > *left {
				r.Log = ""
				r.say(allLog(r.Run))
			} else {
				*left -= len(b)
			}
		}
		trimLogs(r.Steps, ofFailed, left)
	}
}

// cutErrors cuts the errors of runs and of their steps.
func cutErrors(runs []runInfo) {
	cut := func(text string) string {
		r := []rune(text)
		return string(r[:min(len(r), maxPackageText)])
	}
	for i := range runs {
		r := &runs[i]
		if e := r.Error; e != nil {
			r.Error = &kinds.RunError{Code: e.Code, Reason: cut(e.Reason), Message: cut(e.Message), Retryable: e.Retryable}
		}
		cutErrors(r.Steps)
	}
}

// addResult adds to obj, a Run as the API gives it, what the tools that make Runs answer
// besides: the end of its log, its steps, and, unless it ended, next and why. It only
// helps, so what cannot be read adds nothing.
func (s *server) addResult(ctx context.Context, obj map[string]any, held map[string]logEnd) {
	var o steps.Run
	if err := value.UnmarshalValue(value.Clone(obj), &o); err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, readTime)
	defer cancel()
	r := runInfo{Run: o.Metadata.Name, Phase: o.Status.Phase}
	if !r.Phase.Final() {
		lctx, cancel := context.WithTimeout(ctx, lookTime)
		_, r.Next, r.Why, _ = s.outlook(lctx, o)
		cancel()
	}
	s.tell(ctx, &r, o, held)
	runs := []runInfo{r}
	trim(runs)
	r = runs[0]
	// The object itself may leave little room for them, or none.
	short := func() bool {
		put(obj, r)
		_, err := encode(obj)
		return err == nil
	}
	if short() {
		return
	}
	cutErrors(r.Steps)
	if short() {
		return
	}
	r.dropResult()
	put(obj, r)
}

// put sets in obj, a Run as the API gives it, the members that addResult adds.
func put(obj map[string]any, r runInfo) {
	set := func(name string, v any, has bool) {
		if delete(obj, name); has {
			obj[name] = v
		}
	}
	set("next", r.Next, r.Next != "")
	set("why", r.Why, len(r.Why) > 0)
	set("log", r.Log, r.Log != "")
	set("steps", r.Steps, len(r.Steps) > 0)
}

type cancelArgs struct {
	Target string `json:"up1x_target"`
}

// cancel cancels a Run, and returns it as up1x_get does, once it and its steps ended or
// after the settleTime. The cancel is taken by then, so that nothing after it is an error.
func (s *server) cancel(ctx context.Context, a cancelArgs) (any, error) {
	ref, err := s.target(ctx, a.Target)
	if err != nil {
		return nil, err
	}
	if !isRun(ref) {
		return nil, invalid("only a Run is cancelled, so up1x_target is run/<id>, not " + a.Target)
	}
	var res api.RunResult
	if err := s.Call(ctx, api.MethodCancel, api.CancelParams{Run: ref.Name}, &res); err != nil {
		return nil, err
	}
	obj, err := s.cancelled(ctx, ref)
	if err == nil {
		_, err = encode(obj)
	}
	if err != nil {
		obj = map[string]any{
			"apiVersion": ref.APIVersion, "kind": ref.Kind, "metadata": map[string]any{"name": ref.Name},
			"next": fmt.Sprintf("The cancel is taken. How the Run stands now cannot be told (%v); read its status with up1x_get run/%s and the subresource status.", err, ref.Name),
		}
		if phase := res.Run.Status["phase"]; phase != nil {
			obj["status"] = map[string]any{"phase": phase}
		}
	}
	return obj, nil
}

// cancelled returns the Run ref, just cancelled, once it and its steps ended.
func (s *server) cancelled(ctx context.Context, ref api.Ref) (map[string]any, error) {
	deadline := time.Now().Add(s.settleTime)
	st, err := s.await(ctx, ref.Name, deadline)
	if err != nil {
		return nil, err
	}
	for ctx.Err() == nil && time.Now().Before(deadline) {
		lctx, cancel := lookUntil(ctx, deadline)
		open, _, err := steps.Open(lctx, s.Call, st.run)
		cancel()
		if err == nil && len(open) == 0 {
			break
		}
		pause(ctx)
	}
	v, err := s.read(ctx, api.GetParams{Ref: ref})
	if err != nil {
		return nil, err
	}
	obj, _ := v.(map[string]any)
	s.addResult(ctx, obj, st.held)
	return obj, nil
}
