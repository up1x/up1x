package cli

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"errors"
	"io"
	"net"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/render"
	kernelrun "github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/value"
)

// sessionOn returns a session whose kernel is the handler kernel, on a terminal or
// not, where a person types typed.
func sessionOn(t *testing.T, kernel jsonrpc.HandlerFunc, out *bytes.Buffer, terminal bool, typed string) *session {
	t.Helper()
	near, far := net.Pipe()
	server, client := jsonrpc.New(far, far, jsonrpc.Options{Handler: kernel}), jsonrpc.New(near, near, jsonrpc.Options{})
	go func() { _ = server.Serve(t.Context()) }()
	go func() { _ = client.Serve(t.Context()) }()
	t.Cleanup(func() { _, _ = near.Close(), far.Close() })
	on := func() bool { return terminal }
	return &session{
		env: &Env{
			Stdin: strings.NewReader(typed), Stdout: out, Stderr: out, Terminal: on, StdinTerminal: on,
			ReadHidden: func() ([]byte, error) { return []byte("hidden"), nil },
		},
		asked: map[string]bool{}, shown: map[string]bool{}, client: &daemon.Client{Conn: client},
	}
}

func TestTheYesToADeleteApprovesOnlyTheRunsOfItsTable(t *testing.T) {
	t.Parallel()
	light := kinds.Traits{Effect: kinds.EffectWrite, Reversibility: kinds.Reversible, Idempotent: new(true), DryRun: new(false), Privilege: kinds.PrivilegeUser, RunsPrograms: new(false)}
	root := light
	root.Privilege = kinds.PrivilegeRoot
	lasting := light
	lasting.Reversibility = kinds.Irreversible
	runs := light
	runs.RunsPrograms = new(true)
	want := confirmedRun{"uid-1", "remove", traitsText(light, false)}
	approval := kinds.InputSpec{Type: kinds.InputApproval, RunRef: "r"}
	for name, tc := range map[string]struct {
		confirmed map[string]confirmedRun
		uid       string
		action    string
		traits    kinds.Traits
		input     kinds.InputSpec
		labels    map[string]string
		value     string // the answer that it gets
		err       error
	}{
		"the Run of the table":        {map[string]confirmedRun{"r": want}, "uid-1", "remove", light, approval, nil, kinds.AnswerApprove, nil},
		"another object of the name":  {map[string]confirmedRun{"r": want}, "uid-2", "remove", light, approval, nil, "", errOtherDelete},
		"another action":              {map[string]confirmedRun{"r": want}, "uid-1", "wipe", light, approval, nil, "", errOtherDelete},
		"one that is for good now":    {map[string]confirmedRun{"r": want}, "uid-1", "remove", lasting, approval, nil, "", errOtherDelete},
		"one that runs as root now":   {map[string]confirmedRun{"r": want}, "uid-1", "remove", root, approval, nil, "", errOtherDelete},
		"one that runs a program now": {map[string]confirmedRun{"r": want}, "uid-1", "remove", runs, approval, nil, "", errOtherDelete},
		"an object that had no UID":   {map[string]confirmedRun{"r": {"", "remove", want.traits}}, "", "remove", light, approval, nil, "", errOtherDelete},
		"a Run that was not in it":    {map[string]confirmedRun{"other": want}, "uid-1", "remove", light, approval, nil, kinds.AnswerReject, nil},
		"a question of the plugin":    {map[string]confirmedRun{"r": want}, "uid-1", "remove", light, kinds.InputSpec{Type: "text", Prompt: "Name"}, map[string]string{kernelrun.LabelRequested: "true"}, "typed", nil},
		"the password of a privilege": {map[string]confirmedRun{"r": want}, "uid-1", "remove", light, kinds.InputSpec{Type: kinds.InputSecret, Purpose: kinds.PurposePrivilege}, nil, "hidden", nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var given []string
			kernel := jsonrpc.HandlerFunc(func(_ context.Context, method string, params jsontext.Value) (any, error) {
				if method == api.MethodAnswer {
					var p api.AnswerParams
					err := value.Unmarshal(params, &p)
					if !p.DryRun {
						given = append(given, p.Value)
					}
					return struct{}{}, err
				}
				var p api.GetParams
				if err := value.Unmarshal(params, &p); err != nil {
					return nil, err
				}
				if p.Subresource == api.SubInput {
					in := inputObject{Spec: tc.input, Status: kinds.InputStatus{Phase: kinds.InputPending}}
					in.Metadata.Name, in.Metadata.Labels = "i", tc.labels
					return []inputObject{in}, nil
				}
				r := runObject{Spec: kinds.RunSpec{Action: tc.action}, Status: kinds.RunStatus{Phase: kinds.PhaseAwaitingInput, Traits: tc.traits}}
				r.Spec.Target.UID = tc.uid
				return r, nil
			})
			var out bytes.Buffer
			s := sessionOn(t, kernel, &out, true, "typed\n")
			s.confirmed = tc.confirmed
			_, err := s.askInputs(t.Context(), "r")
			if !errors.Is(err, tc.err) || strings.Join(given, " ") != tc.value {
				t.Errorf("askInputs = %v after the answers %q, want %v and %q\n%s", err, given, tc.err, tc.value, out.String())
			}
		})
	}
}

// machineRef names a Machine.
func machineRef(name string) render.ObjectRef {
	return render.ObjectRef{APIVersion: "machines.example.com/v1", Kind: "Machine", Name: name}
}

func TestADeleteOfOneObjectThatIsForGoodByThenIsNotMadeWithoutATerminal(t *testing.T) {
	t.Parallel()
	var expects []string
	kernel := func(_ context.Context, method string, params jsontext.Value) (any, error) {
		switch method {
		case api.MethodDiscover:
			return api.Discovery{Kinds: []api.KindInfo{{APIVersion: machineRef("").APIVersion, Names: kinds.Names{Kind: "Machine", Plural: "machines", Singular: "machine"}}}}, nil
		case api.MethodDelete:
			var p api.DeleteParams
			if err := value.Unmarshal(params, &p); err != nil {
				return nil, err
			}
			if !p.DryRun {
				// Another one has its name since the dry run.
				expects = append(expects, p.Expect)
				return nil, jsonrpc.NewError(jsonrpc.CodeConflict, apply.ReasonDiffChanged, "changed")
			}
			res := apply.Result{Digest: "first", Changes: []apply.Change{{
				Target: machineRef("m"), Op: apply.OpDelete, Prune: &apply.RunRef{Action: "remove", Traits: kinds.Traits{Reversibility: kinds.Reversible}},
			}}}
			if len(expects) > 0 {
				res.Digest, res.Changes[0].Prune.Traits.Reversibility = "second", kinds.Irreversible
			}
			return res, nil
		}
		return struct{}{}, nil
	}
	var out bytes.Buffer
	s := sessionOn(t, kernel, &out, false, "")
	err := cmdDelete(t.Context(), s, &flags{args: []string{"machine/m"}})
	if _, ok := errors.AsType[*usageError](err); !ok || strings.Join(expects, " ") != "first" || !strings.Contains(out.String(), "Machine   m      NO ") {
		t.Errorf("delete = %v after the deletes that expect %q, printed %q; want one try, then the table and 2", err, expects, out.String())
	}
}

func TestADeleteThatAskedOnceAsksAgainWhateverTheObjectIsByThen(t *testing.T) {
	t.Parallel()
	for typed, want := range map[string]struct {
		code    int
		expects string
	}{
		"y\nn\n": {ExitFailed, "first"},
		"y\ny\n": {ExitSucceeded, "first second"},
	} {
		var expects []string
		kernel := func(_ context.Context, method string, params jsontext.Value) (any, error) {
			switch method {
			case api.MethodDiscover:
				return api.Discovery{Kinds: []api.KindInfo{{APIVersion: machineRef("").APIVersion, Names: kinds.Names{Kind: "Machine", Plural: "machines", Singular: "machine"}}}}, nil
			case api.MethodDelete:
				var p api.DeleteParams
				if err := value.Unmarshal(params, &p); err != nil {
					return nil, err
				}
				if !p.DryRun {
					if expects = append(expects, p.Expect); p.Expect == "first" {
						return nil, jsonrpc.NewError(jsonrpc.CodeConflict, apply.ReasonDiffChanged, "changed")
					}
					return apply.Result{}, nil
				}
				res := apply.Result{Digest: "first", Changes: []apply.Change{{
					Target: machineRef("m"), Op: apply.OpDelete, Prune: &apply.RunRef{Action: "remove", Traits: kinds.Traits{Reversibility: kinds.Irreversible}},
				}}}
				if len(expects) > 0 {
					// The one that took its name can be brought back.
					res.Digest, res.Changes[0].Prune.Traits.Reversibility = "second", kinds.Reversible
				}
				return res, nil
			}
			return struct{}{}, nil
		}
		var out bytes.Buffer
		s := sessionOn(t, kernel, &out, true, "")
		s.env.Stdin = &lines{text: typed}
		code := report(s.env, cmdDelete(t.Context(), s, &flags{args: []string{"machine/m"}}))
		if code != want.code || strings.Join(expects, " ") != want.expects || strings.Count(out.String(), "[y/N]") != 2 || !strings.Contains(out.String(), "Machine   m      yes ") {
			t.Errorf("typed %q: delete = %d after the deletes that expect %q, printed %q; want %d after %q, and two questions", typed, code, expects, out.String(), want.code, want.expects)
		}
	}
}

// lines gives one line of text at each read, as a terminal does.
type lines struct{ text string }

func (l *lines) Read(p []byte) (int, error) {
	line, rest, ok := strings.Cut(l.text, "\n")
	if !ok {
		return 0, io.EOF
	}
	l.text = rest
	return copy(p, line+"\n"), nil
}

func TestADeleteWhoseRunIsAnotherOneStopsAndShowsWhatIsLeft(t *testing.T) {
	t.Parallel()
	run := func(name string) *apply.RunRef {
		return &apply.RunRef{Name: name, Action: "remove", Traits: kinds.Traits{Reversibility: kinds.Irreversible}}
	}
	changes := []apply.Change{{Target: machineRef("web"), Op: apply.OpDelete, Prune: run("r-web")}, {Target: machineRef("data"), Op: apply.OpDelete, Prune: run("r-data")}, {Target: machineRef("logs"), Op: apply.OpDelete, Prune: run("r-logs")}}
	plan := &deletePlan{res: apply.Result{Changes: changes}, uids: map[render.ObjectRef]string{machineRef("web"): "u-web", machineRef("data"): "u-data", machineRef("logs"): "u-logs"}}
	kernel := func(_ context.Context, method string, params jsontext.Value) (any, error) {
		switch method {
		case api.MethodAnswer:
			t.Errorf("api/answer %s, want no answer", params)
		case api.MethodDelete:
			var p api.DeleteParams
			if err := value.Unmarshal(params, &p); err != nil || !p.DryRun || len(p.Targets) != 2 {
				t.Errorf("api/delete %s (%v), want a dry run of the two that are left", params, err)
			}
			return apply.Result{Changes: changes[1:]}, nil
		case api.MethodGet:
			var p api.GetParams
			if err := value.Unmarshal(params, &p); err != nil {
				return nil, err
			}
			switch {
			case p.Subresource == api.SubInput:
				in := inputObject{Spec: kinds.InputSpec{Type: kinds.InputApproval}, Status: kinds.InputStatus{Phase: kinds.InputPending}}
				in.Metadata.Name = "i"
				return []inputObject{in}, nil
			case p.Subresource != "":
				return api.Rendered{}, nil
			case p.Kind == kinds.Run:
				r := runObject{Spec: kinds.RunSpec{Action: "remove"}, Status: kinds.RunStatus{Phase: kinds.PhaseSucceeded, Traits: run("").Traits}}
				// The Run on data is one on another object of its name.
				if r.Spec.Target.UID = "u-web"; p.Name != "r-web" {
					r.Spec.Target.UID, r.Status.Phase = "u-other", kinds.PhaseAwaitingInput
				}
				return r, nil
			case p.Name == "web":
				return nil, jsonrpc.NewError(jsonrpc.CodeNotFound, "NotFound", "gone")
			}
			return object.Object{Kind: p.Kind, Metadata: object.Meta{Name: p.Name}}, nil
		}
		return struct{}{}, nil
	}
	var out bytes.Buffer
	s := sessionOn(t, kernel, &out, true, "y\ny\n")
	err := s.awaitDelete(t.Context(), plan.res, plan, &flags{})
	if ee, ok := errors.AsType[*exitError](err); !ok || ee.code != ExitAwaiting {
		t.Errorf("the delete ends with %v, want the code 4", err)
	}
	const table = "KIND      NAME   REVERSIBLE   EFFECT\nMachine   data   NO           Run its action remove.\nMachine   logs   NO           Run its action remove.\n"
	if got := out.String(); !strings.HasSuffix(got, table) || strings.Contains(got, "[y/N]") {
		t.Errorf("it printed %q, want no question, and at the end %q", got, table)
	}
}

func TestDoctorDoesNotWarnOfWhatIsStopped(t *testing.T) {
	t.Parallel()
	var got []string
	st := daemon.Status{LoginShell: true, NotReady: []daemon.NotReady{{Object: "Service/web", Reason: "Suspended"}, {Object: "Service/db", Reason: "Unhealthy"}}}
	statusWarnings(&session{env: &Env{}}, st, func(format string, args ...any) { got = append(got, sprintf(format, args...)) })
	if len(got) != 1 || !strings.Contains(got[0], "Service/db") {
		t.Errorf("doctor warns of %q, want Service/db alone", got)
	}
}
