package mcp

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/up1x/up1x/cmd/up1x/internal/outcome"
	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/value"
)

// family is a kernel that has the Run top, which it makes for each write, and its steps.
type family struct {
	top   object.Object
	below []object.Object
	// log gives the log of a Run after an entry of it.
	log func(name string, after int64) (api.Logs, error)
}

func (f *family) answer(method string, params any) (any, error) {
	switch p := params.(type) {
	case api.GetParams:
		if p.Subresource == api.SubLogs {
			return f.log(p.Name, p.After)
		}
		return f.top, nil
	case api.ListParams:
		list := api.List{Items: []object.Object{}}
		if labels, found := strings.CutPrefix(p.LabelSelector, run.LabelChildOf+"="+runID); found {
			for _, o := range f.below {
				if labels == ",!"+run.LabelResolvesFor && o.Metadata.Labels[run.LabelResolvesFor] != "" {
					continue
				}
				// Of what a list of ended Runs leaves out.
				if p.FieldSelector == "" || strings.Contains(p.FieldSelector, "!=Running") == (o.Status["phase"] != "Running") {
					list.Items = append(list.Items, o)
				}
			}
		}
		return list, nil
	}
	switch method {
	case api.MethodRun, api.MethodCancel:
		return api.RunResult{Run: f.top}, nil
	case api.MethodApply, api.MethodDelete:
		return apply.Result{ApplyID: "the-apply", Runs: []string{runID}, Changes: []apply.Change{}}, nil
	}
	return nil, errors.New("unexpected " + method)
}

func printed(texts ...string) api.Logs {
	logs := api.Logs{Entries: []api.LogEntry{}, Ended: true}
	for i, text := range texts {
		logs.Entries = append(logs.Entries, api.LogEntry{Seq: int64(i + 1), Stream: "stdout", Data: text})
	}
	return logs
}

func step(i int, status map[string]any) object.Object {
	o := runWith(status)
	o.Metadata.Name = fmt.Sprintf("01a29395-46c2-7f02-9cdd-%012d", i)
	return o
}

func TestAnAnswerWithHundredsOfStepsStaysShortAndKeepsWhatFailed(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		message, spec int
		failed        int
	}{
		"steps that fail with long logs":            {message: 100, failed: 130},
		"steps that fail with long errors too":      {message: 10 << 10, failed: 130},
		"more steps that fail than one answer has":  {message: 10 << 10, failed: maxSteps + 100},
		"an object that leaves no room for a step":  {message: 100, spec: maxAnswer - 3000, failed: 130},
		"an object that leaves room for a few logs": {message: 100, spec: maxAnswer / 2, failed: 130},
	} {
		f := &family{
			top: runWith(map[string]any{"phase": "Failed", "orchestrator": true}),
			log: func(string, int64) (api.Logs, error) { return printed(strings.Repeat("\x1b wrote\n", 2100)), nil },
		}
		f.top.Spec["inputs"] = map[string]any{"text": strings.Repeat("s", tc.spec)}
		for i := range maxSteps {
			f.below = append(f.below, step(i, map[string]any{"phase": "Succeeded"}))
		}
		for i := range tc.failed {
			f.below = append(f.below, step(1000+i, map[string]any{"phase": "Failed", "error": map[string]any{"reason": "Bad", "message": strings.Repeat("e", tc.message)}}))
		}
		calls := map[string]map[string]any{"up1x_get": {"up1x_target": "run/" + runID}, "up1x_cancel": {"up1x_target": "run/" + runID}}
		if tc.spec == 0 {
			maps.Copy(calls, writes)
		}
		for tool, args := range calls {
			body, failed := fake(f.answer).callForTest(t, tool, args)
			if failed || len(body) > maxAnswer {
				t.Errorf("%s: %s = failed %t with %d bytes: %.300s", name, tool, failed, len(body), body)
				continue
			}
			var got struct {
				outcome.Run
				Runs []outcome.Run `json:"runs"`
			}
			v, err := value.Decode([]byte(body))
			if err != nil {
				t.Fatal(err)
			}
			obj, _ := v.(map[string]any)
			for _, extra := range []string{"apiVersion", "kind", "metadata", "spec", "status", "applyId", "changes", "note"} {
				delete(obj, extra)
			}
			if err := value.UnmarshalValue(obj, &got); err != nil {
				t.Fatal(err)
			}
			r := got.Run
			if len(got.Runs) > 0 {
				r = got.Runs[0]
			}
			if !strings.Contains(r.Next, "the subresource runs") {
				t.Errorf("%s: next of %s = %q, want how to list all steps", name, tool, r.Next)
			}
			if tc.spec > maxAnswer/2 {
				if !strings.Contains(r.Next, "the subresource logs") || len(r.Steps) != 0 {
					t.Errorf("%s: %s has %d steps and next %q, want how to read the rest", name, tool, len(r.Steps), r.Next)
				}
				continue
			}
			if want := min(tc.failed, maxSteps); len(r.Steps) != want || r.Steps[0].Phase != kinds.PhaseFailed || r.Steps[0].Log == "" || r.Steps[0].Error.Message == "" {
				t.Errorf("%s: %s has %d steps, want the %d that failed, with the log of the first", name, tool, len(r.Steps), want)
			} else if last := r.Steps[want-1]; last.Log != "" || !strings.Contains(last.Next, "up1x_get run/"+last.Run+" and the subresource logs") {
				t.Errorf("%s: the last step of %s = %.300v, want how to read its log", name, tool, last)
			}
		}
	}
}

func TestAWriteWhoseLogsAndStepsAreTooLongStillNamesItsRun(t *testing.T) {
	t.Parallel()
	// Each character takes six in JSON.
	long := strings.Repeat("\x01", maxPackageText)
	f := &family{
		top: runWith(map[string]any{"phase": "Failed", "orchestrator": true}),
		log: func(string, int64) (api.Logs, error) { return printed("wrote\n"), nil },
	}
	for i := range maxSteps {
		f.below = append(f.below, step(i, map[string]any{"phase": "Failed", "error": map[string]any{"reason": long, "message": long}}))
	}
	for tool, args := range writes {
		body, failed := fake(f.answer).callForTest(t, tool, args)
		if failed || !strings.Contains(body, `"run":"`+runID+`"`) || !strings.Contains(body, `"phase":"Failed"`) ||
			!strings.Contains(body, allLog(runID)) || !strings.Contains(body, allSteps(runID)) {
			t.Errorf("%s = failed %t %.300s, want the Run and how to read its log and steps", tool, failed, body)
		}
	}
}

func TestTheEndOfALogIsWholeLines(t *testing.T) {
	t.Parallel()
	line := strings.Repeat("l", 1023) + "\n"
	for name, tc := range map[string]struct {
		pages []api.Logs
		want  string
		more  bool
	}{
		"nothing":                     {[]api.Logs{printed()}, "", false},
		"as much as there may be":     {[]api.Logs{printed(strings.Repeat(line, 16))}, strings.Repeat(line, 16), false},
		"one line more":               {[]api.Logs{printed("first\n" + strings.Repeat(line, 16))}, strings.Repeat(line, 16), true},
		"a line that is cut":          {[]api.Logs{printed("first ", strings.Repeat(line, 16))}, strings.Repeat(line, 15), true},
		"one line that is too long":   {[]api.Logs{printed(strings.Repeat("é", outcome.MaxLogEnd) + "\n")}, strings.Repeat("é", outcome.MaxLogEnd/2-1) + "\n", true},
		"a line without its end":      {[]api.Logs{printed(strings.Repeat(line, 16), "end")}, strings.Repeat(line, 15) + "end", true},
		"pages, and streams as mixed": {[]api.Logs{{Entries: printed("a", "b\n").Entries, Next: 2}, printed("c")}, "ab\nc", false},
	} {
		asked := 0
		s := fake(func(string, any) (any, error) { asked++; return tc.pages[asked-1], nil })
		if got := s.reader().LogEnd(t.Context(), runID); got.Text != tc.want || got.More != tc.more || asked != len(tc.pages) {
			t.Errorf("%s: %d bytes from %.10q, more %t; want %d bytes and %t", name, len(got.Text), got.Text, got.More, len(tc.want), tc.more)
		}
	}
	// What the caller may not read is not even said to be there.
	for err, more := range map[error]bool{jsonrpc.NewError(jsonrpc.CodeDenied, "Forbidden", "no"): false, jsonrpc.ErrClosed: true} {
		s := fake(func(string, any) (any, error) { return nil, err })
		if got := s.reader().LogEnd(t.Context(), runID); got.Text != "" || got.More != more {
			t.Errorf("a log that fails with %v = %+v, want more %t", err, got, more)
		}
	}
}

func TestTheLogOfAStepIsReadBeforeTheKernelLetsGoOfIt(t *testing.T) {
	t.Parallel()
	reads := 0
	f := &family{top: runWith(map[string]any{"phase": "Running", "orchestrator": true})}
	f.below = []object.Object{step(1, map[string]any{"phase": "Failed", "logs": "ephemeral"})}
	f.log = func(name string, _ int64) (api.Logs, error) {
		if name == runID {
			return printed(), nil
		}
		// Whoever asks later gets nothing, and the Run ends only then.
		reads++
		f.top.Status["phase"] = "Failed"
		if reads > 1 {
			return printed("no longer held\n"), nil
		}
		return printed("why it failed\n"), nil
	}
	body, failed := fake(f.answer).callForTest(t, "up1x_get", map[string]any{"up1x_target": "run/" + runID, "wait": maxWait})
	if failed || !strings.Contains(body, `"log":"why it failed\n"`) || !strings.Contains(body, `"phase":"Failed"`) {
		t.Errorf("up1x_get = %s, want the log as it was held", body)
	}
}

func TestOnlyARunIsWaitedForAndNoLongerThanAClientDoes(t *testing.T) {
	t.Parallel()
	f := &family{top: runWith(map[string]any{"phase": "Succeeded"}), log: func(string, int64) (api.Logs, error) { return printed(), nil }}
	for _, tc := range []struct {
		target string
		wait   any
		want   string
	}{
		{"run/" + runID, 0, ""},
		{"run/" + runID, maxWait, ""},
		{"run/" + runID, maxWait + 1, "wait is from 0 to 50"},
		{"run/" + runID, -1, "wait is from 0 to 50"},
		{"run/" + runID, 1.5, "integer"},
		{"machine/m1", 1, "only a Run is waited for"},
	} {
		from := time.Now()
		body, failed := fake(f.answer).callForTest(t, "up1x_get", map[string]any{"up1x_target": tc.target, "wait": tc.wait})
		if failed != (tc.want != "") || !strings.Contains(body, tc.want) || time.Since(from) > 5*time.Second {
			t.Errorf("up1x_get %s that waits %v = failed %t %s, want %q", tc.target, tc.wait, failed, body, tc.want)
		}
	}
}

func TestACancelWhoseRunCannotBeToldIsNoError(t *testing.T) {
	t.Parallel()
	long := runWith(map[string]any{"phase": "Cancelled"})
	long.Spec["inputs"] = map[string]any{"text": strings.Repeat("l", maxAnswer)}
	for want, get := range map[string]func() (any, error){
		"you may not get it": func() (any, error) {
			return nil, jsonrpc.NewError(jsonrpc.CodeDenied, "Forbidden", "you may not get it")
		},
		"the answer has": func() (any, error) { return long, nil },
	} {
		s := fake(func(method string, params any) (any, error) {
			if method == api.MethodCancel {
				return api.RunResult{Run: runWith(map[string]any{"phase": "Cancelled"})}, nil
			}
			if p, _ := params.(api.GetParams); p.Subresource == api.SubLogs {
				return printed(), nil
			}
			return get()
		})
		body, failed := s.callForTest(t, "up1x_cancel", map[string]any{"up1x_target": "run/" + runID})
		if failed || !strings.Contains(body, `"phase":"Cancelled"`) || !strings.Contains(body, "The cancel is taken. ") || !strings.Contains(body, want) {
			t.Errorf("up1x_cancel = failed %t %.300s, want that it is taken and %q", failed, body, want)
		}
	}
}

func TestACancelOfARunWhoseFinallyRunsAnswersHowItStands(t *testing.T) {
	t.Parallel()
	f := &family{top: runWith(map[string]any{"phase": "Running", "composition": true, "cancelling": true}), log: func(string, int64) (api.Logs, error) { return printed(), nil }}
	f.below = []object.Object{step(1, map[string]any{"phase": "Cancelled"}), step(2, map[string]any{"phase": "Running"})}
	s := fake(f.answer)
	s.settleTime = pollInterval
	body, failed := s.callForTest(t, "up1x_cancel", map[string]any{"up1x_target": "run/" + runID})
	if failed || !strings.Contains(body, `"cancelling":true`) || !strings.Contains(body, "The Run is cancelled, and ends once ") || !strings.Contains(body, f.below[1].Metadata.Name) {
		t.Errorf("up1x_cancel = failed %t %s, want the Run Running, cancelled, with its steps", failed, body)
	}
}

func TestTheRunThatReadsASecretIsNoStep(t *testing.T) {
	t.Parallel()
	f := &family{top: runWith(map[string]any{"phase": "Succeeded", "orchestrator": true}), log: func(string, int64) (api.Logs, error) { return printed(), nil }}
	f.below = []object.Object{step(1, map[string]any{"phase": "Succeeded"}), step(2, map[string]any{"phase": "Succeeded"})}
	f.below[0].Metadata.Labels = map[string]string{run.LabelResolvesFor: runID}
	for _, sub := range []string{"", api.SubRuns} {
		body, failed := fake(f.answer).callForTest(t, "up1x_get", map[string]any{"up1x_target": "run/" + runID, "subresource": sub})
		if failed || strings.Contains(body, f.below[0].Metadata.Name) || !strings.Contains(body, f.below[1].Metadata.Name) {
			t.Errorf("up1x_get with the subresource %q = %s, want the second step alone", sub, body)
		}
	}
}

// runningFamily is a kernel whose Run goes on, behind another one, and has a step that failed
// and whose log is held for a while only.
func runningFamily() *family {
	f := &family{log: func(string, int64) (api.Logs, error) { return printed("wrote\n"), nil }}
	f.top = runWith(map[string]any{"phase": "Running", "orchestrator": true, "conditions": []any{
		map[string]any{"type": run.WaitingForLock, "status": "True", "message": "waits for run/holder, which runs on the same object"},
	}})
	f.below = []object.Object{step(1, map[string]any{"phase": "Failed", "logs": "ephemeral"})}
	return f
}

func isLog(params any) (name string, ok bool) {
	p, _ := params.(api.GetParams)
	return p.Name, p.Subresource == api.SubLogs
}

func TestARunWhoseStepsCannotBeReadIsStillToldAndWaitedFor(t *testing.T) {
	t.Parallel()
	list := func(field string) func(any) bool {
		return func(params any) bool {
			p, ok := params.(api.ListParams)
			return ok && strings.Contains(p.FieldSelector, field)
		}
	}
	for name, tc := range map[string]struct {
		fails func(params any) bool
		// more is whether next says that some could not be read.
		more bool
	}{
		"steps that have not ended": {list("!=Succeeded"), true},
		"steps that ended":          {list("!=Running"), false},
		"any step":                  {list(""), true},
		"the Run that it waits for": {func(params any) bool { p, _ := params.(api.GetParams); return p.Name == "holder" }, true},
	} {
		for what, call := range map[string]struct {
			tool string
			args map[string]any
			wait time.Duration
			ends bool
		}{
			"made":              {"up1x_run", writes["up1x_run"], settleTime, false},
			"waited for":        {"up1x_get", map[string]any{"up1x_target": "run/" + runID, "wait": 30}, 30 * time.Second, false},
			"that ends by then": {"up1x_get", map[string]any{"up1x_target": "run/" + runID, "wait": 30}, 20 * time.Second, true},
		} {
			synctest.Test(t, func(t *testing.T) {
				from, f := time.Now(), runningFamily()
				s := fake(func(method string, params any) (any, error) {
					if call.ends && time.Since(from) >= call.wait {
						f.top.Status["phase"] = "Succeeded"
					} else if tc.fails(params) {
						return nil, errors.New("not now")
					}
					return f.answer(method, params)
				})
				s.settleTime = settleTime
				body, failed := s.callForTest(t, call.tool, call.args)
				if failed || call.ends != strings.Contains(body, `"phase":"Succeeded"`) {
					t.Errorf("a Run %s, without %s = failed %t %s, want the Run", what, name, failed, body)
				}
				if !call.ends && (!strings.Contains(body, "Read it again with up1x_get run/"+runID+" and wait 50.") || strings.Contains(body, "could not be read") != tc.more) {
					t.Errorf("a Run %s, without %s = %s, want how to read it again", what, name, body)
				}
				if took := time.Since(from); took < call.wait || took > call.wait+time.Second {
					t.Errorf("a Run %s, without %s took %s, want %s", what, name, took, call.wait)
				}
			})
		}
	}
}

func TestAReadThatHangsKeepsNoClientWaitingPastItsLimit(t *testing.T) {
	t.Parallel()
	for name, hangs := range map[string]func(params any) bool{
		"the log of a step": func(params any) bool { run, ok := isLog(params); return ok && run != runID },
		"every log":         func(params any) bool { _, ok := isLog(params); return ok },
		"each step":         func(params any) bool { _, ok := params.(api.ListParams); return ok },
	} {
		for tool, args := range map[string]map[string]any{
			"up1x_get": {"up1x_target": "run/" + runID, "wait": maxWait}, "up1x_run": writes["up1x_run"], "up1x_cancel": {"up1x_target": "run/" + runID},
		} {
			synctest.Test(t, func(t *testing.T) {
				s := fake(runningFamily().answer)
				s.settleTime = settleTime
				answer, forever := s.Call, false
				s.Call = func(ctx context.Context, method string, params, result any) error {
					if !hangs(params) {
						return answer(ctx, method, params, result)
					}
					if _, ok := ctx.Deadline(); !ok {
						forever = true
						return errors.New("no limit")
					}
					<-ctx.Done()
					return ctx.Err()
				}
				from := time.Now()
				body, failed := s.callForTest(t, tool, args)
				if took := time.Since(from); failed || forever || took > 58*time.Second {
					t.Errorf("%s while the read of %s hangs = failed %t, for ever %t, after %s: %s", tool, name, failed, forever, took, body)
				}
				if !strings.Contains(body, "the subresource logs") && !strings.Contains(body, "the subresource runs") {
					t.Errorf("%s while the read of %s hangs = %s, want how to read what is missing", tool, name, body)
				}
			})
		}
	}
}

func TestTheLogOfAStepThatCouldNotBeReadIsReadAgainWhileItIsHeld(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		from, f := time.Now(), runningFamily()
		f.log = func(name string, _ int64) (api.Logs, error) {
			switch past := time.Since(from); {
			case name == runID:
				return printed(), nil
			case past < time.Second:
				return api.Logs{}, errors.New("not now")
			case past < 30*time.Second:
				return printed("why it failed\n"), nil
			}
			return printed("no longer held\n"), nil
		}
		body, failed := fake(f.answer).callForTest(t, "up1x_get", map[string]any{"up1x_target": "run/" + runID, "wait": maxWait})
		if failed || !strings.Contains(body, `"log":"why it failed\n"`) {
			t.Errorf("up1x_get = %s, want the log as it was held", body)
		}
	})
}
