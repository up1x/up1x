package steps_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/up1x/up1x/cmd/up1x/internal/steps"
	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/value"
)

func named(name string, st kinds.RunStatus) steps.Run {
	return steps.Run{APIVersion: kinds.APIVersion, Kind: kinds.Run, Metadata: object.Meta{Name: name}, Status: st}
}

// workflow is a Run of an orchestrator that waits for runs and, unless it is empty, until
// wakeAt.
func workflow(name, wakeAt string, runs ...string) steps.Run {
	return named(name, kinds.RunStatus{Phase: kinds.PhaseRunning, Orchestrator: true, Waiting: &kinds.RunWaiting{Runs: runs, WakeAt: wakeAt}})
}

func composition(name string) steps.Run {
	return named(name, kinds.RunStatus{Phase: kinds.PhaseRunning, Composition: true})
}

// kernel answers api/list with the Runs below each Run, in pages of one.
func kernel(below map[string][]steps.Run, err error) steps.Call {
	return func(_ context.Context, method string, params, result any) error {
		p, _ := params.(api.ListParams)
		parent, ok := strings.CutPrefix(p.LabelSelector, run.LabelChildOf+"=")
		if method != api.MethodList || p.Kind != kinds.Run || !ok {
			return errors.New("not a list of child Runs")
		}
		if err != nil {
			return err
		}
		page := map[string]any{"items": []any{}, "resourceVersion": "1"}
		all := below[parent]
		i := slices.IndexFunc(all, func(r steps.Run) bool { return r.Metadata.Name == p.Continue }) + 1
		if i < len(all) {
			page["items"] = all[i : i+1]
		}
		if i+1 < len(all) {
			page["continue"] = all[i].Metadata.Name
		}
		b, err := jcs.Marshal(page)
		if err != nil {
			return err
		}
		return value.Unmarshal(b, result)
	}
}

func TestARunRestsOnceAllThatIsLeftBelowItAwaitsAnAnswer(t *testing.T) {
	t.Parallel()
	asks := func(name string) steps.Run { return named(name, kinds.RunStatus{Phase: kinds.PhaseAwaitingInput}) }
	runs := func(name string) steps.Run { return named(name, kinds.RunStatus{Phase: kinds.PhaseRunning}) }
	denied := jsonrpc.NewError(jsonrpc.CodeDenied, "Forbidden", "no")
	for name, tc := range map[string]struct {
		run   steps.Run
		below map[string][]steps.Run
		err   error
		open  string
		rests bool
	}{
		"a Run without steps":               {run: runs("w"), below: map[string][]steps.Run{"w": {asks("a")}}},
		"a Workflow before its first step":  {run: workflow("w", "")},
		"a step that asks":                  {run: workflow("w", "", "a"), below: map[string][]steps.Run{"w": {asks("a")}}, open: "a", rests: true},
		"two that ask":                      {run: workflow("w", "", "a", "b"), below: map[string][]steps.Run{"w": {asks("a"), asks("b")}}, open: "a b", rests: true},
		"one that asks and one that runs":   {run: workflow("w", "", "a", "b"), below: map[string][]steps.Run{"w": {asks("a"), runs("b")}}, open: "a b"},
		"one that is tried again later":     {run: workflow("w", "2026-12-29T00:00:00Z", "a"), below: map[string][]steps.Run{"w": {asks("a")}}, open: "a"},
		"one that ended since":              {run: workflow("w", "", "a", "b"), below: map[string][]steps.Run{"w": {asks("a")}}, open: "a"},
		"a Workflow that is invoked":        {run: named("w", kinds.RunStatus{Phase: kinds.PhaseRunning, Orchestrator: true}), below: map[string][]steps.Run{"w": {asks("a")}}, open: "a"},
		"a step of a Workflow in it":        {run: workflow("w", "", "v"), below: map[string][]steps.Run{"w": {workflow("v", "", "a")}, "v": {asks("a")}}, open: "v a", rests: true},
		"a Workflow in it that goes on":     {run: workflow("w", "", "v"), below: map[string][]steps.Run{"w": {workflow("v", "", "a", "b")}, "v": {asks("a"), runs("b")}}, open: "v a b"},
		"a Workflow in it without a step":   {run: workflow("w", "", "v"), below: map[string][]steps.Run{"w": {workflow("v", "")}}, open: "v"},
		"a part of a Composition":           {run: composition("c"), below: map[string][]steps.Run{"c": {asks("a")}}, open: "a", rests: true},
		"a part of a Composition that runs": {run: composition("c"), below: map[string][]steps.Run{"c": {runs("a")}}, open: "a"},
		"a Workflow in a Composition":       {run: composition("c"), below: map[string][]steps.Run{"c": {workflow("w", "", "a")}, "w": {asks("a")}}, open: "w a", rests: true},
		"steps that the caller may not see": {run: workflow("w", "", "a"), below: map[string][]steps.Run{"w": {asks("a")}}, err: denied},
	} {
		open, rests, err := steps.Open(t.Context(), kernel(tc.below, tc.err), tc.run)
		var got []string
		for _, r := range open {
			got = append(got, r.Metadata.Name)
		}
		if err != nil || strings.Join(got, " ") != tc.open || rests != tc.rests {
			t.Errorf("%s: Open = %q %t %v, want %q %t", name, got, rests, err, tc.open, tc.rests)
		}
	}
	if _, _, err := steps.Open(t.Context(), kernel(nil, jsonrpc.ErrClosed), workflow("w", "", "a")); !errors.Is(err, jsonrpc.ErrClosed) {
		t.Errorf("Open without a kernel = %v, want its error", err)
	}
}

func TestARunIsBehindTheAnswersThatTheHolderOfItsLeaseWaitsFor(t *testing.T) {
	t.Parallel()
	asks := func(name string) steps.Run { return named(name, kinds.RunStatus{Phase: kinds.PhaseAwaitingInput}) }
	runs := func(name string) steps.Run { return named(name, kinds.RunStatus{Phase: kinds.PhaseRunning}) }
	queued := func(name, holder string) steps.Run {
		return named(name, kinds.RunStatus{Phase: kinds.PhasePending, Conditions: []any{
			map[string]any{"type": run.WaitingForLock, "message": "waits for run/" + holder + ", which runs on the same object"},
		}})
	}
	for name, tc := range map[string]struct {
		holders []steps.Run
		below   map[string][]steps.Run
		err     error
		want    string
	}{
		"one that asks itself":            {holders: []steps.Run{asks("h")}, want: "h"},
		"one that goes on":                {holders: []steps.Run{runs("h")}},
		"one that is gone":                {},
		"one that the caller may not":     {holders: []steps.Run{asks("h")}, err: jsonrpc.NewError(jsonrpc.CodeDenied, "Forbidden", "no")},
		"one whose step asks":             {holders: []steps.Run{workflow("h", "", "a")}, below: map[string][]steps.Run{"h": {asks("a")}}, want: "a"},
		"one whose step is not listed":    {holders: []steps.Run{workflow("h", "", "a")}},
		"one with a step that goes on":    {holders: []steps.Run{workflow("h", "", "a", "b")}, below: map[string][]steps.Run{"h": {asks("a"), runs("b")}}},
		"one whose steps both ask":        {holders: []steps.Run{workflow("h", "", "a", "b")}, below: map[string][]steps.Run{"h": {asks("a"), asks("b")}}, want: "a b"},
		"one whose step is behind it":     {holders: []steps.Run{workflow("h", "", "a", "b"), asks("a")}, below: map[string][]steps.Run{"h": {asks("a"), queued("b", "a")}}, want: "a"},
		"one whose step is behind more":   {holders: []steps.Run{workflow("h", "", "a"), asks("i")}, below: map[string][]steps.Run{"h": {queued("a", "i")}}, want: "i"},
		"one whose step is behind it too": {holders: []steps.Run{workflow("h", "", "a"), workflow("i", "", "b")}, below: map[string][]steps.Run{"h": {queued("a", "i")}, "i": {queued("b", "h")}}},
	} {
		lists := kernel(tc.below, nil)
		call := func(ctx context.Context, method string, params, result any) error {
			p, ok := params.(api.GetParams)
			if !ok {
				return lists(ctx, method, params, result)
			}
			if tc.err != nil {
				return tc.err
			}
			for _, h := range tc.holders {
				if h.Metadata.Name == p.Name {
					*result.(*steps.Run) = h
					return nil
				}
			}
			return jsonrpc.NewError(jsonrpc.CodeNotFound, "NotFound", "no Run "+p.Name)
		}
		got, err := steps.Behind(t.Context(), call, queued("r", "h"))
		if err != nil || strings.Join(got, " ") != tc.want {
			t.Errorf("behind %s: Behind = %q %v, want %q", name, got, err, tc.want)
		}
		// A step that waits so rests as one that asks does.
		lists = kernel(map[string][]steps.Run{"w": {queued("r", "h")}, "h": tc.below["h"], "i": tc.below["i"]}, nil)
		open, rests, err := steps.Open(t.Context(), call, workflow("w", "", "r"))
		if err != nil || len(open) != 1 || rests != (tc.want != "") || strings.Join(open[0].Behind, " ") != tc.want {
			t.Errorf("a step behind %s: Open = %+v %t %v, want it behind %q", name, open, rests, err, tc.want)
		}
	}
}

func TestARunBelowAnotherIsGivenOnceItEnded(t *testing.T) {
	t.Parallel()
	is := func(r steps.Run, version string, phase kinds.Phase) steps.Run {
		r.Metadata.ResourceVersion, r.Status.Phase = version, phase
		return r
	}
	done := func(name string) steps.Run { return named(name, kinds.RunStatus{Phase: kinds.PhaseSucceeded}) }
	secret := done("s")
	secret.Metadata.Labels = map[string]string{run.LabelResolvesFor: "w"}
	below, asked := map[string][]steps.Run{"w": {done("a"), secret}}, 0
	call := func(ctx context.Context, method string, params, result any) error {
		asked++
		return kernel(below, nil)(ctx, method, params, result)
	}
	var e steps.Ended
	given := func(r steps.Run) string {
		t.Helper()
		var names []string
		ended, err := e.Below(t.Context(), call, r)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range ended {
			names = append(names, r.Metadata.Name)
		}
		return strings.Join(names, " ")
	}
	w := workflow("w", "")
	if got := given(is(w, "1", kinds.PhaseRunning)); got != "a" {
		t.Errorf("ended = %q, want a alone", got)
	}
	was := asked
	if got := given(is(w, "1", kinds.PhaseRunning)); got != "" || asked != was {
		t.Errorf("ended = %q after %d more lists, want none while the Run is the same", got, asked-was)
	}
	below["w"] = append(below["w"], is(workflow("v", ""), "7", kinds.PhaseFailed))
	below["v"] = []steps.Run{done("b"), done("c")}
	if got := given(is(w, "2", kinds.PhaseFailed)); got != "b c v" {
		t.Errorf("ended = %q, want what a Workflow in it ran before it, and a no more", got)
	}
	below["w"] = append(below["w"], done("d"), done("x"))
	e.Skip("d")
	if got := given(is(w, "3", kinds.PhaseFailed)); got != "x" {
		t.Errorf("ended = %q, want x without d, which is skipped", got)
	}
	if got := given(done("a")); got != "" {
		t.Errorf("ended = %q, want none below a Run without steps", got)
	}
}

func TestAnErrorLosesNoRunThatEnded(t *testing.T) {
	t.Parallel()
	ended := func(r steps.Run) steps.Run { r.Status.Phase = kinds.PhaseFailed; return r }
	below := map[string][]steps.Run{"w": {ended(named("a", kinds.RunStatus{})), ended(workflow("v", ""))}, "v": {ended(named("b", kinds.RunStatus{}))}}
	fails := true
	call := func(ctx context.Context, method string, params, result any) error {
		if p, _ := params.(api.ListParams); fails && p.LabelSelector == run.LabelChildOf+"=v" {
			return errors.New("not now")
		}
		return kernel(below, nil)(ctx, method, params, result)
	}
	var e steps.Ended
	var got []string
	for _, fails = range []bool{true, false} {
		runs, err := e.Below(t.Context(), call, workflow("w", ""))
		if (err != nil) != fails {
			t.Errorf("Below = %v, want an error: %t", err, fails)
		}
		for _, r := range runs {
			got = append(got, r.Metadata.Name)
		}
	}
	if strings.Join(got, " ") != "a b v" {
		t.Errorf("ended = %q, want each once", got)
	}
}

func TestWhatFollowsFromARunIsWholeOnceItAndItsStepsAreSettled(t *testing.T) {
	t.Parallel()
	with := func(r steps.Run, label, value string) steps.Run {
		r.Metadata.Labels = map[string]string{label: value}
		return r
	}
	ended := func(r steps.Run) steps.Run { r.Status.Phase = kinds.PhaseSucceeded; return r }
	done := func(name string) steps.Run { return ended(named(name, kinds.RunStatus{})) }
	outputs := func(r steps.Run) steps.Run { return with(r, run.LabelSettle, run.SettleOutputs) }
	runs := named("a", kinds.RunStatus{Phase: kinds.PhaseRunning})
	denied := jsonrpc.NewError(jsonrpc.CodeDenied, "Forbidden", "no")
	for name, tc := range map[string]struct {
		run   steps.Run
		below []steps.Run
		err   error
		want  string
		all   bool
	}{
		"a Run without steps":              {run: done("r"), want: "of-r", all: true},
		"one that was not written yet":     {run: with(done("r"), run.LabelSettle, run.SettlePending)},
		"one whose step gave an output":    {run: ended(composition("r")), below: []steps.Run{done("a"), done("b")}, want: "of-r of-a", all: true},
		"one whose step is not taken in":   {run: ended(composition("r")), below: []steps.Run{outputs(done("a"))}},
		"one cancelled before its step":    {run: ended(composition("r")), below: []steps.Run{outputs(runs)}, want: "of-r", all: true},
		"Runs that the caller may not see": {run: done("r"), err: denied, all: true},
	} {
		call := func(_ context.Context, _ string, params, result any) error {
			p, _ := params.(api.ListParams)
			items := []steps.Run{}
			if by, ok := strings.CutPrefix(p.LabelSelector, run.LabelCausedBy+"="); ok && by != "b" {
				items = append(items, done("of-"+by))
			} else if p.LabelSelector == run.LabelChildOf+"=r" {
				items = tc.below
			}
			b, err := jcs.Marshal(map[string]any{"items": items, "resourceVersion": "1"})
			if err != nil || tc.err != nil {
				return errors.Join(err, tc.err)
			}
			return value.Unmarshal(b, result)
		}
		caused, all, err := steps.Caused(t.Context(), call, tc.run)
		var got []string
		for _, r := range caused {
			got = append(got, r.Metadata.Name)
		}
		if err != nil || strings.Join(got, " ") != tc.want || all != tc.all {
			t.Errorf("%s: Caused = %q %t %v, want %q %t", name, got, all, err, tc.want, tc.all)
		}
	}
}
