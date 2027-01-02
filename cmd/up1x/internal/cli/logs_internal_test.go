package cli

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	kernelrun "github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/value"
)

func TestAnIDThatIsOfTwoRunsIsNeverTheNameOfAnObject(t *testing.T) {
	t.Parallel()
	const id = "abc12345"
	s := sessionOn(t, func(_ context.Context, method string, params jsontext.Value) (any, error) {
		var p api.ListParams
		switch {
		case method == api.MethodDiscover:
			return api.Discovery{Kinds: []api.KindInfo{{APIVersion: "exec.up1x.dev/v1alpha1", Package: "exec", DefaultAction: "run", Names: kinds.Names{Kind: "Command", Plural: "commands", Singular: "command"}}}}, nil
		case method != api.MethodList:
			t.Errorf("the command calls %s %s", method, params)
			return map[string]any{}, nil
		}
		if err := value.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		names := []string{id}
		if p.Kind == kinds.Run {
			names = []string{"01a2b0d9-2424-7b3b-b295-0000" + id, "01a2b0d9-2424-7b3b-b296-0000" + id}
		}
		items := []object.Object{}
		for _, name := range names {
			items = append(items, object.Object{APIVersion: p.APIVersion, Kind: p.Kind, Metadata: object.Meta{Name: name, UID: "u-1"}})
		}
		return map[string]any{"items": items}, nil
	}, new(bytes.Buffer), false, "")
	for name, cmd := range map[string]command{"logs": cmdLogs, "cancel": cmdCancel} {
		err := cmd(t.Context(), s, &flags{args: []string{id}})
		if _, ok := errors.AsType[*usageError](err); !ok || !strings.Contains(err.Error(), "matches 2 ids") {
			t.Errorf("%s %s = %v, want that two Runs have that id", name, id, err)
		}
	}
}

func TestLogsFollowsARunNoLongerThanItRunsWhileAStepOfItAwaitsAnAnswer(t *testing.T) {
	t.Parallel()
	const whole, inner, step = "01a2b0d9-2424-7b3b-b295-881fe9b241ef", "01a2b0d9-2424-7b3b-b295-881fe9b241f0", "01a2b0d9-2424-7b3b-b295-881fe9b241f1"
	below := map[string]string{whole: inner, inner: step}
	runs := func(name string, reads int) runObject {
		r := runObject{Metadata: object.Meta{Name: name}, Status: kinds.RunStatus{Phase: kinds.PhaseRunning, Orchestrator: name != step}}
		switch {
		case name == step:
			// Nobody answers what became of it.
			r.Status.Phase = kinds.PhaseAwaitingInput
		case name == whole && reads > 3:
			r.Status.Phase = kinds.PhaseFailed
		}
		return r
	}
	reads := 0
	var out bytes.Buffer
	s := sessionOn(t, func(_ context.Context, method string, params jsontext.Value) (any, error) {
		if method == api.MethodList {
			var p api.ListParams
			if err := value.Unmarshal(params, &p); err != nil {
				return nil, err
			}
			items := []runObject{}
			if name := below[strings.TrimPrefix(p.LabelSelector, kernelrun.LabelChildOf+"=")]; name != "" {
				items = append(items, runs(name, reads))
			}
			return map[string]any{"items": items}, nil
		}
		var p api.GetParams
		if err := value.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		if p.Subresource == api.SubLogs {
			logs := api.Logs{Next: 1, Ended: runs(p.Name, reads).Status.Phase.Final()}
			if p.After == 0 && p.Name == step {
				logs.Entries = []api.LogEntry{{Data: "what the step wrote\n"}}
			}
			return logs, nil
		}
		if p.Name == whole {
			reads++
		}
		return runs(p.Name, reads), nil
	}, &out, false, "")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := cmdLogs(ctx, s, &flags{args: []string{whole}, follow: true}); err != nil {
		t.Errorf("logs --follow = %v, want it to end with the Run", err)
	}
	if got := out.String(); strings.Count(got, "what the step wrote\n") != 1 {
		t.Errorf("logs --follow printed %q, want what the step wrote, once", got)
	}
}
