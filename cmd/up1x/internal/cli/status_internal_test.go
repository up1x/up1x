package cli

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/ids"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/render"
	kernelrun "github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/userconfig"
	"github.com/up1x/up1x/kernel/value"
)

func TestTheFinalPhasesAreThoseOfARunThatEnded(t *testing.T) {
	t.Parallel()
	for _, p := range []kinds.Phase{
		kinds.PhasePending, kinds.PhaseDenied, kinds.PhaseAwaitingInput, kinds.PhaseStale, kinds.PhaseExpired, kinds.PhaseRunning,
		kinds.PhaseSucceeded, kinds.PhaseFailed, kinds.PhaseCompensating, kinds.PhaseCompensated, kinds.PhaseCancelled, kinds.PhaseUnknown,
	} {
		if slices.Contains(finalPhases, p) != p.Final() {
			t.Errorf("status takes %s for final: %v, want %v", p, !p.Final(), p.Final())
		}
	}
}

// idAt returns an id that was made at.
func idAt(at time.Time) string {
	ms := fmt.Sprintf("%012x", at.UnixMilli())
	return ms[:8] + "-" + ms[8:] + ids.New()[13:]
}

// ranOn returns a Run of action on the Machine name that was made at and is in phase.
func ranOn(name, action string, phase kinds.Phase, at time.Time) runObject {
	return runObject{
		APIVersion: kinds.APIVersion, Kind: kinds.Run, Metadata: object.Meta{Name: idAt(at), UID: ids.New(), Labels: map[string]string{}},
		Spec:   kinds.RunSpec{Target: kinds.ObjectRef{APIVersion: "a.example.com/v1", Kind: "Machine", Name: name, UID: ids.New()}, Action: action, Principal: "user:dev"},
		Status: kinds.RunStatus{Phase: phase},
	}
}

func TestOnlyTheLastRunOfEachActionThatFailedIsToldForSevenDays(t *testing.T) {
	t.Parallel()
	now := time.Now()
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	dry := ranOn("dry", "go", kinds.PhaseFailed, ago(time.Minute))
	dry.Spec.DryRun = true
	dryLater := ranOn("fixed-dry", "go", kinds.PhaseSucceeded, ago(time.Minute))
	dryLater.Spec.DryRun = true
	step := ranOn("step", "go", kinds.PhaseFailed, ago(time.Minute))
	step.Metadata.Labels[kernelrun.LabelChildOf] = ids.New()
	converge := ranOn("converge", "up", kinds.PhaseFailed, ago(time.Minute))
	converge.Metadata.Labels[kernelrun.LabelLifecycle] = kernelrun.LifecycleConverge
	runs := []runObject{
		// The oldest first, as they were made.
		ranOn("older", "go", kinds.PhaseFailed, ago(8*24*time.Hour)),
		ranOn("old", "go", kinds.PhaseFailed, ago(6*24*time.Hour)),
		ranOn("fixed", "go", kinds.PhaseFailed, ago(5*time.Hour)), ranOn("fixed", "go", kinds.PhaseSucceeded, ago(4*time.Hour)),
		ranOn("fixed-dry", "go", kinds.PhaseFailed, ago(4*time.Hour)),
		ranOn("broke", "go", kinds.PhaseSucceeded, ago(5*time.Hour)), ranOn("broke", "go", kinds.PhaseFailed, ago(3*time.Hour)),
		ranOn("broke", "other", kinds.PhaseSucceeded, ago(time.Hour)),
		ranOn("again", "go", kinds.PhaseFailed, ago(2*time.Hour)), ranOn("again", "go", kinds.PhaseRunning, ago(time.Hour)),
		ranOn("expired", "go", kinds.PhaseExpired, ago(50*time.Minute)), ranOn("stale", "go", kinds.PhaseStale, ago(40*time.Minute)),
		ranOn("cancelled", "go", kinds.PhaseCancelled, ago(30*time.Minute)), ranOn("denied", "go", kinds.PhaseDenied, ago(20*time.Minute)),
		dry, dryLater, step, converge,
	}
	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "store.db"), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	err = st.Tx(t.Context(), func(tx *store.Tx) error {
		for _, r := range runs {
			var o object.Object
			if err := convert(r, &o); err != nil {
				return err
			}
			if _, err := tx.Create(t.Context(), store.Record{Object: o}, nil); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, limit := range []int{500, 1} {
		var reads int
		got, err := lastFailed(t.Context(), func(ctx context.Context, method string, params, result any) error {
			reads++
			p, _ := params.(api.ListParams)
			p.Limit = limit
			b, err := jcs.Marshal(p)
			if err != nil {
				return err
			}
			out, err := (&api.Server{Store: st}).Handle(ctx, api.Caller{}, method, b)
			if err != nil {
				return err
			}
			if b, err = jcs.Marshal(out); err != nil {
				return err
			}
			return value.Unmarshal(b, result)
		})
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, r := range got {
			names = append(names, r.Spec.Target.Name)
		}
		if want := []string{"stale", "expired", "again", "broke", "fixed-dry", "old"}; !slices.Equal(names, want) {
			t.Errorf("in pages of %d these failed: %q, want %q", limit, names, want)
		}
		// A step and a converge are not read, nor is anything behind the first that is too old.
		if want := map[int]int{500: 1, 1: len(runs) - 2}[limit]; reads != want {
			t.Errorf("in pages of %d it read %d pages, want %d", limit, reads, want)
		}
	}
	refused := func(context.Context, string, any, any) error {
		return jsonrpc.NewError(jsonrpc.CodeDenied, "Forbidden", "no")
	}
	if got, err := lastFailed(t.Context(), refused); got != nil || err != nil {
		t.Errorf("without the right to list Runs = %v, %v, want none", got, err)
	}
}

func TestStatusBeginsWithWhatNeedsAPersonAndNothingControlsTheTerminal(t *testing.T) {
	t.Parallel()
	const evil = "port \x1b[2J\r\n  ✓ is taken"
	ready := func(status, reason, message string) map[string]any {
		return map[string]any{"type": "Ready", "status": status, "reason": reason, "message": message}
	}
	now := time.Now()
	failed := ranOn("m1", "go", kinds.PhaseFailed, now)
	failed.Spec.OnBehalfOf, failed.Status.Error = "Trigger.events.up1x.dev/nightly", &kinds.RunError{Reason: "Bad", Message: evil}
	asks, runs, queued := ranOn("m2", "go", kinds.PhaseAwaitingInput, now), ranOn("m3", "run", kinds.PhaseRunning, now), ranOn("m4", "go", kinds.PhasePending, now)
	step, hidden := ranOn("m5", "go", kinds.PhaseRunning, now), ids.New()
	step.Spec.ParentRun = runs.Metadata.Name
	input := func(run, typ string) inputObject { return inputObject{Spec: kinds.InputSpec{RunRef: run, Type: typ}} }
	asleep := service("asleep", nil, ready("False", render.ReasonSuspended, ""))
	st := standing{
		project: "shop", kinds: []api.KindInfo{{Names: kinds.Names{Kind: "Service", Plural: "services"}}},
		objs: []object.Object{
			service("fine", nil, ready("True", "Running", "")), service("none", nil),
			service("bad", nil, ready("False", "Exited", evil)), service("late", nil, ready("Unknown", "Checking", "")), asleep,
		},
		runs: []runObject{asks, runs, queued, step}, failed: []runObject{failed},
		inputs: []inputObject{input(asks.Metadata.Name, kinds.InputApproval), input(asks.Metadata.Name, kinds.InputChoice), input(hidden, kinds.InputApproval)},
	}
	want := `shop  server team, kernel running

  ? waits for you
      machine/m2 go           user:dev, 0s ago           up1x approve ` + shortID(asks.Metadata.Name) + `
      run/` + shortID(hidden) + `             up1x approve ` + shortID(hidden) + `
  ✗ failed last time
      machine/m1 go           trigger/nightly, 0s ago    up1x logs ` + shortID(failed.Metadata.Name) + `
      port �[2J    ✓ is taken (Bad)
  ✗ not ready
      service/bad             port �[2J    ✓ is taken
      service/late            Checking
  ● running
      machine/m3              user:dev, 0s ago
      machine/m4 go           user:dev, 0s ago           is pending
  - stopped
      service/asleep

  services   fine  none  bad  late  asleep
`
	ascii := strings.NewReplacer("\n  ? ", "\n  ", "\n  ✗ ", "\n  ", "\n  ● ", "\n  ", "\n  - ", "\n  ", "�", "?").Replace(want)
	for locale, want := range map[string]string{"en_US.UTF-8": want, "C": ascii} {
		var out bytes.Buffer
		s := &session{env: &Env{Stdout: &out, Stderr: &out, Environ: []string{"LC_ALL=" + locale}}, remote: &userconfig.Context{Name: "team"}}
		s.printStanding(t.Context(), st)
		if got := regexp.MustCompile(`\b[1-9]s ago`).ReplaceAllString(out.String(), "0s ago"); got != want {
			t.Errorf("status with the locale %s =\n%s\nwant\n%s", locale, got, want)
		}
	}
}

func TestWhyAWorkspaceIsNotLoadedNeverControlsTheTerminal(t *testing.T) {
	t.Parallel()
	const why = "the workspace is not loaded: \x1b[2J\x1b[31mPolicy\r x\nrun up1x apply\u202e"
	for _, styled := range []bool{false, true} {
		var out bytes.Buffer
		// With a server, no record of trust is looked up.
		s := &session{env: &Env{Stdout: &out, Stderr: &out}, remote: &userconfig.Context{}, styled: styled}
		err := &jsonrpc.Error{Code: jsonrpc.CodeWaiting, Message: why, Data: &jsonrpc.ErrorData{Reason: api.ReasonNotLoaded}}
		text, werr := s.whyNotLoaded(err)
		if werr != nil {
			t.Fatal(werr)
		}
		s.printStanding(t.Context(), standing{notSetUp: text})
		if got := out.String(); strings.ContainsAny(got, "\x1b\r\u202e") || strings.Count(got, "\n") != 2 || !strings.Contains(got, "\nrun up1x apply") {
			t.Errorf("status printed %q, want the two lines without control characters", got)
		}
	}
}
