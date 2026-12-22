package api_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
)

var m1 = api.Ref{APIVersion: machineAPI, Kind: "Machine", Name: "m1"}

// resize stores the Machine m1 with size, without a converge.
func (c *client) resize(size int64) {
	c.t.Helper()
	m := machine("m1")
	m.Spec["size"] = size
	c.must(api.MethodApply, api.ApplyParams{Objects: []object.Object{m}, SaveOnly: true}, &apply.Result{})
}

func (c *client) size() string {
	c.t.Helper()
	var o object.Object
	c.must(api.MethodGet, api.GetParams{Ref: m1}, &o)
	return fmt.Sprint(o.Spec["size"])
}

func TestHistoryNamesWhoWroteEachRevision(t *testing.T) {
	e := newEnv(t)
	e.applyWorkspace()
	e.connect("cli").resize(1)
	e.connect("cli", "CLAUDECODE").resize(2)
	c := e.connect("cli")
	var h api.History
	c.must(api.MethodGet, api.GetParams{Ref: m1, Subresource: api.SubHistory}, &h)
	want := []api.Revision{
		{Revision: 1, Principal: "user:" + e.owner, FieldManager: "cli"},
		{Revision: 2, Principal: "agent:" + e.owner, FieldManager: "cli"},
	}
	if diff := cmp.Diff(want, h.Revisions, cmpopts.IgnoreFields(api.Revision{}, "At")); diff != "" {
		t.Errorf("history (-want +got):\n%s", diff)
	}
	var r api.Revision
	c.must(api.MethodGet, api.GetParams{Ref: m1, Subresource: api.SubHistory, Revision: 1}, &r)
	if _, err := time.Parse(time.RFC3339Nano, r.At); err != nil || r.Revision != 1 || fmt.Sprint(r.Spec["size"]) != "1" {
		t.Errorf("revision 1 = %+v, %v, want its time and size 1", r, err)
	}
	for _, p := range []api.GetParams{
		{Ref: m1, Subresource: api.SubHistory, Revision: 3},
		{APIVersion: machineAPI, Kind: "Machine", Name: "nope", Subresource: api.SubHistory},
	} {
		if err := c.call(api.MethodGet, p, &r); code(err) != jsonrpc.CodeNotFound {
			t.Errorf("history %+v = %v, want NotFound", p, err)
		}
	}
}

func TestRevertConvergesUnlessItOnlySaves(t *testing.T) {
	e := newEnv(t)
	e.applyWorkspace()
	c := e.connect("cli")
	c.resize(1)
	c.resize(2)
	var res apply.Result
	c.must(api.MethodRevert, api.RevertParams{Ref: m1, Revision: 1, SaveOnly: true}, &res)
	if len(res.Runs) != 0 || c.size() != "1" {
		t.Errorf("a revert that only saves made the Runs %v and left size %v, want no Run and 1", res.Runs, c.size())
	}
	c.must(api.MethodRevert, api.RevertParams{Ref: m1, Revision: 2}, &res)
	if len(res.Runs) != 1 || c.size() != "2" {
		t.Fatalf("a revert made the Runs %v and left size %v, want one Run and 2", res.Runs, c.size())
	}
	e.await(res.Runs[0], kinds.PhaseSucceeded)
}

func TestARevertWaitsForAnApplyOfTheWorkspace(t *testing.T) {
	e := newEnv(t)
	e.applyWorkspace()
	c, other := e.connect("cli"), e.connect("cli")
	c.resize(1)
	c.resize(2)
	order := make(chan string, 2)
	install := e.server.Install
	e.server.Install = func(ctx context.Context, in *apply.Installed) error {
		// The apply is under way: a revert that did not wait would be done
		// well before it goes on.
		go func() {
			if err := other.call(api.MethodRevert, api.RevertParams{Ref: m1, Revision: 1, SaveOnly: true}, &apply.Result{}); err != nil {
				t.Errorf("revert: %v", err)
			}
			order <- "revert"
		}()
		time.Sleep(200 * time.Millisecond)
		order <- "apply"
		return install(ctx, in)
	}
	c.must(api.MethodApplyWorkspace, api.ApplyWorkspaceParams{}, &apply.WorkspaceResult{})
	if first, second := <-order, <-order; first != "apply" || second != "revert" {
		t.Errorf("order = %s, %s, want the revert after the apply", first, second)
	}
	if c.size() != "1" {
		t.Errorf("size = %v, want 1", c.size())
	}
}
