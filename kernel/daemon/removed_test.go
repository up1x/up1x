package daemon_test

import (
	jsonv2 "encoding/json/v2"
	"errors"
	"testing"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/store"
)

const without = "up1x: 1\nproject: { name: shop }\n"

// call calls the running kernel as the CLI does.
func (w *ws) call(method string, params, result any) error {
	w.t.Helper()
	c, err := w.connect("1.0.0")
	if err != nil {
		w.t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if err := c.Call(w.t.Context(), api.MethodHello, api.HelloParams{Surface: "cli"}, new(api.Hello)); err != nil {
		w.t.Fatal(err)
	}
	return c.Call(w.t.Context(), method, params, result)
}

// applyFiles applies the files through the running kernel.
func (w *ws) applyFiles() error {
	w.t.Helper()
	return w.call(api.MethodApplyWorkspace, api.ApplyWorkspaceParams{}, nil)
}

// stop stops the running kernel.
func (w *ws) stop(k *kernel) {
	w.t.Helper()
	if err := w.call(daemon.MethodShutdown, nil, nil); err != nil {
		w.t.Fatal(err)
	}
	if err := k.stopped(w.t); err != nil {
		w.t.Fatal(err)
	}
}

// inUse checks that err refuses to remove a Package in use, and returns its
// details.
func inUse(t *testing.T, err error) apply.InUseDetails {
	t.Helper()
	je, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok || je.Reason() != apply.ReasonPackageInUse {
		t.Fatalf("apply = %v, want %s", err, apply.ReasonPackageInUse)
	}
	var d apply.InUseDetails
	b, err := jsonv2.Marshal(je.Data.Details)
	if err == nil {
		err = jsonv2.Unmarshal(b, &d)
	}
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestAPackageTakenOutWhileNoKernelRunsIsRemovedAfterItsBuiltIns(t *testing.T) {
	w := newWS(t)
	converge := w.apply()[0]
	k := w.start(daemon.Options{})
	w.await("the converge of the built-in Host", func() bool { return w.runOf(converge).Status.Phase == kinds.PhaseSucceeded })
	w.stop(k)

	w.write("up1x.yaml", without)
	k = w.start(daemon.Options{})
	err := w.applyFiles()
	d := inUse(t, err)
	if len(d.Runs) != 1 {
		t.Fatalf("details = %+v, want the Run that deletes the built-in Host", d)
	}
	w.await("the delete to ask for its approval", func() bool { return len(w.runOf(d.Runs[0]).Status.Obligations) == 1 })
	w.stop(k)

	// The kernel after it takes the Run up once an apply asks for it again.
	k = w.start(daemon.Options{})
	err = w.applyFiles()
	if again := inUse(t, err); len(again.Runs) != 1 || again.Runs[0] != d.Runs[0] {
		t.Fatalf("Runs of the second apply = %v, want %v", again.Runs, d.Runs)
	}
	if err := w.call(api.MethodAnswer, api.AnswerParams{Input: w.runOf(d.Runs[0]).Status.Obligations[0].Input, Value: kinds.AnswerApprove}, nil); err != nil {
		t.Fatal(err)
	}
	w.await("the delete of the built-in Host", func() bool {
		c := w.runOf(d.Runs[0])
		return c.Status.Phase == kinds.PhaseSucceeded && !c.Unsettled()
	})
	if err := w.applyFiles(); err != nil {
		t.Fatalf("apply after the delete: %v", err)
	}
	w.stop(k)
	w.withStore(func(s *store.Store) {
		page, err := s.List(t.Context(), store.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		for _, rec := range page.Items {
			if o := rec.Object; o.Kind != kinds.Project && o.Kind != kinds.Run && o.Kind != kinds.Input {
				t.Errorf("%s %s is still there", o.Kind, o.Metadata.Name)
			}
		}
	})
}
