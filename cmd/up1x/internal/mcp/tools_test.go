package mcp

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/value"
)

const runID = "01a29395-46c2-7f02-9cdd-5e47b57d1729"

// fake returns a server whose kernel answers with answer, and that does not
// wait for Runs.
func fake(answer func(method string, params any) (any, error)) *server {
	kind := func(_ context.Context, text string) (*api.KindInfo, error) {
		if text == "run" {
			return &api.KindInfo{APIVersion: kinds.APIVersion, Names: kinds.Names{Kind: kinds.Run}}, nil
		}
		return &api.KindInfo{APIVersion: "a.example.com/v1", Names: kinds.Names{Kind: "Machine"}}, nil
	}
	return &server{
		ActionTools: true, Kind: kind, DescribedKind: kind,
		CallerDir: func(context.Context) (string, error) { return "/work/shop", nil },
		RunName:   func(_ context.Context, ref string) (string, error) { return ref, nil },
		Call: func(_ context.Context, method string, params, result any) error {
			v, err := answer(method, params)
			if err != nil {
				return err
			}
			b, err := jcs.Marshal(v)
			if err != nil {
				return err
			}
			if raw, ok := result.(*jsontext.Value); ok {
				*raw = b
				return nil
			}
			return value.Unmarshal(b, result)
		},
	}
}

// call calls a tool, and returns its answer as JSON and whether it failed.
func (s *server) callForTest(t *testing.T, name string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := s.callTool(t.Context(), map[string]any{"name": name, "arguments": args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	body, _ := at(res["content"].([]any)[0], "text").(string)
	return body, res["isError"] == true
}

func at(v any, name string) any {
	m, _ := v.(map[string]any)
	return m[name]
}

func runWith(status map[string]any) object.Object {
	return object.Object{
		APIVersion: kinds.APIVersion, Kind: kinds.Run, Metadata: object.Meta{Name: runID},
		Spec: map[string]any{
			"target": map[string]any{"apiVersion": "a.example.com/v1", "kind": "Machine", "name": "m1", "uid": "u"},
			"action": "go", "principal": "agent:a", "createdBy": "agent:a", "surface": "mcp", "depth": 0,
		},
		Status: status,
	}
}

// makes is a kernel that makes the Run runID for each write, which get then
// reads.
func makes(get func() (any, error)) func(string, any) (any, error) {
	return func(method string, _ any) (any, error) {
		switch method {
		case api.MethodRun:
			return api.RunResult{Run: runWith(map[string]any{"phase": "Pending"})}, nil
		case api.MethodApply, api.MethodDelete:
			return apply.Result{ApplyID: "the-apply", Runs: []string{runID}, Changes: []apply.Change{{
				Target: render.ObjectRef{APIVersion: "a.example.com/v1", Kind: "Machine", Name: "m1"}, Op: apply.OpUpdate,
				Diff: []apply.PatchOp{{Op: "add", Path: "/x", Value: strings.Repeat("d", 600<<10)}},
			}}}, nil
		}
		return get()
	}
}

var writes = map[string]map[string]any{
	"up1x_run":    {"up1x_target": "machine/m1", "action": "go"},
	"up1x_delete": {"up1x_target": "machine/m1"},
	"up1x_apply": {"diffId": "sha256:x", "objects": []any{
		map[string]any{"apiVersion": "a.example.com/v1", "kind": "Machine", "metadata": map[string]any{"name": "m1"}},
	}},
}

func TestAWriteWhoseRunCannotBeReadStillNamesIt(t *testing.T) {
	t.Parallel()
	s := fake(makes(func() (any, error) { return nil, jsonrpc.ErrClosed }))
	for tool, args := range writes {
		body, failed := s.callForTest(t, tool, args)
		if failed || !strings.Contains(body, `"run":"`+runID+`"`) || !strings.Contains(body, "do not make it again") {
			t.Errorf("%s = failed %t %.300s, want the Run and a note", tool, failed, body)
		}
		if tool == "up1x_run" && !strings.Contains(body, `"phase":"Pending"`) {
			t.Errorf("up1x_run = %s, want the last phase known", body)
		}
	}
}

func TestAWriteWhoseAnswerIsTooLongStillNamesItsRuns(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("o", maxAnswer)
	for what, status := range map[string]map[string]any{
		"outputs": {"phase": "Succeeded", "outputs": map[string]any{"text": long}},
		"error":   {"phase": "Failed", "error": map[string]any{"reason": "Bad", "message": long, "details": map[string]any{"text": long}}},
	} {
		s := fake(makes(func() (any, error) { return runWith(status), nil }))
		for tool, args := range writes {
			body, failed := s.callForTest(t, tool, args)
			if failed || !strings.Contains(body, `"run":"`+runID+`"`) || !strings.Contains(body, `"phase":"`+status["phase"].(string)+`"`) {
				t.Errorf("%s with long %s = failed %t %.300s, want the Run and its phase", tool, what, failed, body)
			}
			if tool != "up1x_run" && (!strings.Contains(body, `"applyId":"the-apply"`) || !strings.Contains(body, `"note":"This is stored.`)) {
				t.Errorf("%s with long %s = %.300s, want the applyId and a note", tool, what, body)
			}
		}
	}
}

func TestACallStopsWaitingForARunThatGoesOn(t *testing.T) {
	t.Parallel()
	for phase, want := range map[kinds.Phase]struct {
		next  string
		waits bool
	}{
		kinds.PhaseRunning: {"The Run goes on.", true}, kinds.PhasePending: {"The Run goes on.", true},
		kinds.PhaseUnknown: {"up1x approve " + runID, false}, kinds.PhaseAwaitingInput: {"up1x approve " + runID, false},
		kinds.PhaseSucceeded: {"", false},
	} {
		reads := 0
		made := makes(func() (any, error) {
			reads++
			return runWith(map[string]any{"phase": string(phase)}), nil
		})
		s := fake(func(method string, params any) (any, error) {
			if p, ok := params.(api.GetParams); ok && p.Subresource == api.SubLogs {
				return api.Logs{Entries: []api.LogEntry{}, Ended: true}, nil
			}
			if p, ok := params.(api.GetParams); ok && p.Subresource == api.SubInput {
				return []object.Object{{Spec: map[string]any{"plan": map[string]any{"why": []any{map[string]any{"id": "approval.root"}}}}, Status: map[string]any{"phase": "Pending"}}}, nil
			}
			return made(method, params)
		})
		s.settleTime = 3 * pollInterval / 2
		start := time.Now()
		body, failed := s.callForTest(t, "up1x_run", writes["up1x_run"])
		if failed || !strings.Contains(body, `"phase":"`+string(phase)+`"`) || !strings.Contains(body, want.next) || strings.Contains(body, `"next"`) != (want.next != "") {
			t.Errorf("a Run that is %s = %s, want next %q", phase, body, want.next)
		}
		if strings.Contains(body, `"why":["it runs as root"]`) != (phase == kinds.PhaseAwaitingInput) {
			t.Errorf("a Run that is %s = %s, want why only while it waits for an approval", phase, body)
		}
		if (reads > 1) != want.waits || time.Since(start) > 5*time.Second {
			t.Errorf("a Run that is %s was read %d times in %s, want waiting %t", phase, reads, time.Since(start), want.waits)
		}
	}
}

func TestARunThatWaitsForAnotherSaysWhichOne(t *testing.T) {
	t.Parallel()
	const why = "waits for run/0193b2c4-8a2f-7c3d-9f2b-5a8e3f9c2e7b, which runs on the same object"
	s := fake(makes(func() (any, error) {
		return runWith(map[string]any{"phase": "Pending", "conditions": []any{map[string]any{"type": "WaitingForLock", "status": "True", "message": why}}}), nil
	}))
	s.settleTime = 0
	if body, failed := s.callForTest(t, "up1x_run", writes["up1x_run"]); failed || !strings.Contains(body, `"next":"The Run `+why+`. Read it again with up1x_get run/`+runID) {
		t.Errorf("up1x_run = %s, want next to name the other Run", body)
	}
}

func TestALongLogComesInPartsThatGoOn(t *testing.T) {
	t.Parallel()
	all := []api.LogEntry{
		{Seq: 1, Stream: "stdout", Data: strings.Repeat("\x1b", 2<<20)},
		{Seq: 2, Stream: "stdout", Data: strings.Repeat("b", 200<<10)},
		{Seq: 3, Stream: "stdout", Data: strings.Repeat("c", 200<<10)},
		{Seq: 4, Stream: "stdout", Data: "d"},
	}
	s := fake(func(_ string, params any) (any, error) {
		after := params.(api.GetParams).After
		return api.Logs{Entries: all[after:], Next: 4, Ended: true}, nil
	})
	var got []int64
	after := int64(0)
	for range 10 {
		body, failed := s.callForTest(t, "up1x_get", map[string]any{"up1x_target": "run/" + runID, "subresource": "logs", "after": after})
		if failed {
			t.Fatalf("logs after %d: %.200s", after, body)
		}
		var logs api.Logs
		if err := value.Unmarshal([]byte(body), &logs); err != nil {
			t.Fatal(err)
		}
		for _, e := range logs.Entries {
			got = append(got, e.Seq)
		}
		if after == 0 && (len(logs.Entries) != 1 || !strings.Contains(logs.Entries[0].Data, "more bytes; up1x logs shows them all") || logs.Ended) {
			t.Errorf("the first part has %d entries, ended %t", len(logs.Entries), logs.Ended)
		}
		if after = logs.Next; logs.Ended {
			break
		}
		if want := logs.Entries[len(logs.Entries)-1].Seq; after != want {
			t.Errorf("next = %d, want %d", after, want)
		}
	}
	if !slices.Equal(got, []int64{1, 2, 3, 4}) {
		t.Errorf("entries read = %v, want each once", got)
	}
}

func TestTheRunsOfAnObjectComeInPages(t *testing.T) {
	t.Parallel()
	var asked []api.ListParams
	s := fake(func(method string, params any) (any, error) {
		if method == api.MethodGet {
			return object.Object{APIVersion: "a.example.com/v1", Kind: "Machine", Metadata: object.Meta{Name: "m1", UID: "uid-1"}}, nil
		}
		asked = append(asked, params.(api.ListParams))
		return api.List{Items: []object.Object{runWith(nil)}, Continue: "more"}, nil
	})
	args := map[string]any{"up1x_target": "machine/m1", "subresource": "runs"}
	body, failed := s.callForTest(t, "up1x_get", args)
	if failed || !strings.Contains(body, `"continue":"more"`) {
		t.Errorf("runs = %s, want a page to go on from", body)
	}
	args["limit"], args["continue"] = 2, "more"
	s.callForTest(t, "up1x_get", args)
	want := api.ListParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, LabelSelector: "up1x.dev/target=uid-1", Reverse: true, Limit: defaultRuns}
	next := want
	next.Limit, next.Continue = 2, "more"
	if diff := cmp.Diff([]api.ListParams{want, next}, asked); diff != "" {
		t.Errorf("lists asked for (-want +got):\n%s", diff)
	}
	for _, limit := range []int{maxLimit + 1, -1} {
		args["limit"] = limit
		if body, failed := s.callForTest(t, "up1x_get", args); !failed || !strings.Contains(body, "limit is from 1 to 500") {
			t.Errorf("runs with the limit %d = %s, want it refused", limit, body)
		}
		if body, failed := s.callForTest(t, "up1x_list", map[string]any{"kind": "machine", "limit": limit}); !failed {
			t.Errorf("up1x_list with the limit %d = %s, want it refused", limit, body)
		}
	}
}

// twins is a kernel with the kind Machine in two groups, one that deletes
// with an action the other runs, and a kind it cannot explain.
func twins(explained *[]string, ran *api.Ref) func(string, any) (any, error) {
	machine := func(group string, lc kinds.Lifecycle) api.KindInfo {
		return api.KindInfo{APIVersion: group + "/v1", Names: kinds.Names{Kind: "Machine"}, Actions: []string{"go", "drop"}, Lifecycle: lc}
	}
	kindList := []api.KindInfo{
		machine("a.example.com", kinds.Lifecycle{Delete: "drop"}), machine("b.example.com", kinds.Lifecycle{}),
		{APIVersion: "c.example.com/v1", Names: kinds.Names{Kind: "Broken"}, Actions: []string{"go"}},
		{APIVersion: "c.example.com/v1", Names: kinds.Names{Kind: "Up1x"}, Actions: []string{"run"}},
	}
	return func(method string, params any) (any, error) {
		switch p := params.(type) {
		case api.ExplainParams:
			*explained = append(*explained, p.Kind)
			if p.Kind == "Broken" {
				return nil, errors.New("broken")
			}
			return api.Explanation{Actions: []api.ActionInfo{{Name: "go"}, {Name: "drop"}, {Name: "run"}}}, nil
		case api.RunParams:
			*ran = p.Target
			return api.RunResult{Run: runWith(nil)}, nil
		}
		if method == api.MethodDiscover {
			return api.Discovery{Kinds: kindList}, nil
		}
		return runWith(map[string]any{"phase": "Succeeded"}), nil
	}
}

func TestToolsOfKindsWithOneNameReachTheirOwnKind(t *testing.T) {
	t.Parallel()
	var explained []string
	var ran api.Ref
	s := fake(twins(&explained, &ran))
	res, err := s.listTools(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range res["tools"].([]tool)[len(tools):] {
		names = append(names, tl.Name)
	}
	// Only one of the two runs drop, so its name is free.
	want := []string{"a_example_com_machine_go", "b_example_com_machine_go", "machine_drop", "c_example_com_up1x_run"}
	if diff := cmp.Diff(want, names); diff != "" {
		t.Errorf("tools (-want +got):\n%s", diff)
	}
	explained = nil
	for name, apiVersion := range map[string]string{
		"a_example_com_machine_go": "a.example.com/v1", "b_example_com_machine_go": "b.example.com/v1", "machine_drop": "b.example.com/v1",
		"broken_go": "c.example.com/v1",
	} {
		if body, failed := s.callForTest(t, name, map[string]any{"up1x_target": "m1"}); failed || ran.APIVersion != apiVersion || ran.Name != "m1" {
			t.Errorf("%s ran on %+v (%s), want a kind of %s", name, ran, body, apiVersion)
		}
	}
	if len(explained) != 0 {
		t.Errorf("calls explained %v, want none", explained)
	}
}

func TestAnAnswerThatIsTooLongIsAnErrorThatSaysSo(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", maxAnswer)
	if _, err := encode(long[:maxAnswer-2]); err != nil {
		t.Errorf("encode of %d bytes = %v", maxAnswer, err)
	}
	if _, err := encode(long[:maxAnswer-1]); err == nil || !strings.Contains(err.Error(), strconv.Itoa(maxAnswer+1)) {
		t.Errorf("encode of %d bytes = %v, want it refused", maxAnswer+1, err)
	}
	s := fake(func(string, any) (any, error) {
		return object.Object{APIVersion: "a.example.com/v1", Kind: "Machine", Metadata: object.Meta{Name: "m1"}, Spec: map[string]any{"text": long}}, nil
	})
	if body, failed := s.callForTest(t, "up1x_get", map[string]any{"up1x_target": "machine/m1"}); !failed || !strings.Contains(body, "ask for less") {
		t.Errorf("a long object = %.200s, want an error that says so", body)
	}
	res := toolError(&jsonrpc.Error{Code: jsonrpc.CodeConflict, Message: "no", Data: &jsonrpc.ErrorData{Reason: "Big", Details: long}})
	b, err := jcs.Marshal(res)
	if err != nil || len(b) > 1000 || !strings.Contains(string(b), `"reason":"Big"`) || res["isError"] != true {
		t.Errorf("an error with long details = %.300s %v, want it without them", b, err)
	}
}

func TestTheToolOfAnActionSaysWhereTheInputsThatItsObjectDeclaresGo(t *testing.T) {
	t.Parallel()
	k := api.KindInfo{APIVersion: "a.example.com/v1", Names: kinds.Names{Kind: "Machine"}}
	for from, want := range map[string]string{"": "", "spec.inputs": "Give each input that spec.inputs of the object declares, a JSON Schema, as an argument of this tool, beside up1x_target."} {
		got := actionTool("machine_go", k, api.ActionInfo{Name: "go", InputsFrom: from}).Description
		if strings.Contains(got, "beside up1x_target") != (want != "") || !strings.Contains(got, want) {
			t.Errorf("the description with the inputs from %q is %q, want %q in it", from, got, want)
		}
	}
}
