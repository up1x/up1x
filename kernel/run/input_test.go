package run_test

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/policy"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

var t0 = time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)

// judge creates a Run of action on a Service and judges it by d, about
// the plan plan.
func judge(t *testing.T, e *env, action string, d policy.Decision, plan map[string]any) (run.Created, []store.Record) {
	t.Helper()
	return judgeAs(t, e, principal.User("budi"), action, d, plan)
}

// judgeAs is judge of a Run that by asks for.
func judgeAs(t *testing.T, e *env, by principal.Principal, action string, d policy.Decision, plan map[string]any) (run.Created, []store.Record) {
	t.Helper()
	web := kerneltest.Object(t, e.ws.Catalog, "web.example.com/Service", "web", `{"image": "nginx"}`)
	req := e.request(t, web, action)
	req.Direct, req.Principal, req.CreatedBy = false, by, by.String()
	c := e.mustCreate(t, req)
	var ins []store.Record
	err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		ins, err = run.Judge(t.Context(), tx, &c, d, plan, t0)
		return err
	})
	if err != nil {
		t.Fatalf("Judge: %v", err)
	}
	return c, ins
}

func (e *env) answer(t *testing.T, req run.AnswerRequest) (run.Input, error) {
	t.Helper()
	var out run.Input
	err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		out, err = run.Answer(t.Context(), tx, req)
		return err
	})
	return out, err
}

func (e *env) run(t *testing.T, name string) run.Created {
	t.Helper()
	var c run.Created
	err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		c, err = run.Get(t.Context(), tx, name)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (e *env) input(t *testing.T, name string) run.Input {
	t.Helper()
	var in run.Input
	err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		in, err = run.GetInput(t.Context(), tx, name)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return in
}

func approve(input string) run.AnswerRequest {
	return run.AnswerRequest{Input: input, By: principal.User("budi"), Surface: principal.CLI, Value: kinds.AnswerApprove, Owner: "budi", Now: t0}
}

var plan = map[string]any{"changes": []any{map[string]any{"target": "service/web", "op": "update", "summary": "new image"}}}

func ownerObligation(policies ...string) policy.Obligation {
	return policy.Obligation{Policies: policies, From: []string{"group:finance"}, Quorum: 2, SelfApprove: false, ExpiresIn: time.Hour, Prompt: "pay?"}
}

func TestIrreversibleRunWithoutPolicyAsksOneInput(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	set, err := policy.Load(e.ws.Catalog, policy.Sources{Project: e.ws.Project, Manifests: e.ws.Files.Manifests, Packages: e.ws.Packages}, expr.Options{})
	if err != nil {
		t.Fatal(err)
	}
	web := kerneltest.Object(t, e.ws.Catalog, "web.example.com/Service", "web", `{"image": "nginx"}`)
	rec, res := e.target(t, web, nil)
	s, err := policy.SubjectOf(policy.Target{Object: rec.Object, Result: res, Owners: store.Owners{Object: render.FieldManagerRootFiles}}, "remove", nil)
	if err != nil {
		t.Fatal(err)
	}
	d, err := set.Evaluate(s, policy.Request{Principal: principal.User("budi"), Surface: principal.CLI, Owner: "budi"})
	if err != nil {
		t.Fatal(err)
	}
	c, ins := judge(t, e, "remove", d, plan)
	if len(ins) != 1 || c.Status.Phase != kinds.PhaseAwaitingInput {
		t.Fatalf("phase %s, %d inputs", c.Status.Phase, len(ins))
	}
	in := e.input(t, ins[0].Object.Metadata.Name)
	if in.Record.Object.Metadata.Name != c.Record.Object.Metadata.Name+"-0" || in.Spec.Policies == nil || len(in.Spec.Policies) != 0 ||
		in.Spec.Prompt != policy.PromptIrreversible || in.Spec.ExpiresAt != t0.Add(24*time.Hour).Format(time.RFC3339Nano) {
		t.Errorf("input = %+v", in.Spec)
	}
	if got := e.run(t, c.Record.Object.Metadata.Name); len(got.Status.Obligations) != 1 || got.Status.Obligations[0].Input != in.Record.Object.Metadata.Name {
		t.Errorf("obligations = %+v", got.Status.Obligations)
	}
}

func TestMergedInputNamesBothPolicies(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, ins := judge(t, e, "deploy", policy.Decision{Obligations: []policy.Obligation{ownerObligation("a", "b")}}, plan)
	if in := e.input(t, ins[0].Object.Metadata.Name); !slices.Equal(in.Spec.Policies, []string{"a", "b"}) || in.Spec.Quorum != 2 {
		t.Errorf("input = %+v", in.Spec)
	}
}

func TestAgentAnswerIsRefusedAndLeavesTheInput(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, ins := judge(t, e, "deploy", policy.Decision{Obligations: []policy.Obligation{ownerObligation("a")}}, plan)
	name := ins[0].Object.Metadata.Name
	req := approve(name)
	req.By = principal.Agent("budi")
	_, err := e.answer(t, req)
	wantCode(t, err, run.CodeDenied, run.ReasonAgentAnswer)
	if in := e.input(t, name); in.Status.Phase != kinds.InputPending || len(in.Status.Answers) != 0 || in.Record.Object.Metadata.ResourceVersion != ins[0].Object.Metadata.ResourceVersion {
		t.Errorf("input changed: %+v", in)
	}
}

func TestOwnerApprovesForAnyGroupInLocalMode(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c, ins := judge(t, e, "deploy", policy.Decision{Obligations: []policy.Obligation{ownerObligation("a")}}, plan)
	in, err := e.answer(t, approve(ins[0].Object.Metadata.Name))
	if err != nil {
		t.Fatal(err)
	}
	if in.Status.Phase != kinds.InputSatisfied || len(in.Status.Answers) != 1 || !in.Status.Answers[0].SelfApproved {
		t.Errorf("input = %+v", in.Status)
	}
	got := e.run(t, c.Record.Object.Metadata.Name)
	if s := run.StateOf(got.Status); s.Phase != kinds.PhasePending || s.Condition != run.WaitingForLock || !got.Status.Obligations[0].Satisfied {
		t.Errorf("run = %+v", got.Status)
	}
}

// onServer is an answer of by, who is in groups, on a server.
func onServer(input string, by principal.Principal, value string, groups ...string) run.AnswerRequest {
	return run.AnswerRequest{Input: input, By: by, Surface: principal.CLI, Value: value, Now: t0, Shared: true, Groups: groups}
}

func TestAServerCountsWhoAnswers(t *testing.T) {
	t.Parallel()
	budi, siti, ani := principal.User("budi"), principal.User("siti"), principal.User("ani")
	type answer struct {
		by     principal.Principal
		value  string
		groups []string
		// refused is the reason of a refusal, or empty for one that counts.
		refused string
	}
	const yes, no = kinds.AnswerApprove, kinds.AnswerReject
	finance := []string{"finance"}
	for name, tt := range map[string]struct {
		asker      principal.Principal
		obligation policy.Obligation
		answers    []answer
		want       kinds.InputPhase
	}{
		"two people of the group": {budi, policy.Obligation{From: []string{"group:finance"}, Quorum: 2}, []answer{
			{siti, yes, finance, ""}, {ani, yes, finance, ""},
		}, kinds.InputSatisfied},
		"one person twice": {budi, policy.Obligation{From: []string{"group:finance"}, Quorum: 2}, []answer{
			{siti, yes, finance, ""}, {siti, yes, finance, run.ReasonAlreadyApproved},
		}, kinds.InputPending},
		"who asked, with others left": {budi, policy.Obligation{Quorum: 2}, []answer{
			{budi, yes, nil, run.ReasonSelfApproval}, {siti, yes, nil, ""}, {budi, yes, nil, run.ReasonSelfApproval},
		}, kinds.InputPending},
		"who asked, when they may": {budi, policy.Obligation{Quorum: 1, SelfApprove: true}, []answer{{budi, yes, nil, ""}}, kinds.InputSatisfied},
		"the user of the agent": {budi.AsAgent(), policy.Obligation{Quorum: 1}, []answer{
			{budi, yes, nil, run.ReasonSelfApproval},
		}, kinds.InputPending},
		"another than the user of the agent": {budi.AsAgent(), policy.Obligation{Quorum: 1}, []answer{{siti, yes, nil, ""}}, kinds.InputSatisfied},
		"someone outside of the group": {budi, policy.Obligation{From: []string{"group:finance", "user:ani"}, Quorum: 1}, []answer{
			{siti, yes, []string{"owner"}, run.ReasonNotAsked}, {siti, no, []string{"owner"}, run.ReasonNotAsked},
		}, kinds.InputPending},
		"someone named":              {budi, policy.Obligation{From: []string{"group:finance", "user:ani"}, Quorum: 1}, []answer{{ani, yes, nil, ""}}, kinds.InputSatisfied},
		"a reject after an approval": {budi, policy.Obligation{Quorum: 3}, []answer{{siti, yes, nil, ""}, {ani, no, nil, ""}}, kinds.InputRejected},
		"a reject of one's own Run":  {budi, policy.Obligation{Quorum: 1}, []answer{{budi, no, nil, ""}}, kinds.InputRejected},
		"an agent":                   {budi, policy.Obligation{Quorum: 1, SelfApprove: true}, []answer{{budi.AsAgent(), yes, nil, run.ReasonAgentAnswer}}, kinds.InputPending},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			tt.obligation.ExpiresIn = time.Hour
			c, ins := judgeAs(t, e, tt.asker, "deploy", policy.Decision{Obligations: []policy.Obligation{tt.obligation}}, plan)
			input, counted := ins[0].Object.Metadata.Name, 0
			for _, a := range tt.answers {
				_, err := e.answer(t, onServer(input, a.by, a.value, a.groups...))
				if a.refused == "" {
					if err != nil {
						t.Fatalf("%s of %s: %v", a.value, a.by, err)
					}
					counted++
				} else if !isReason(err, a.refused) {
					t.Fatalf("%s of %s = %v, want %s", a.value, a.by, err, a.refused)
				}
			}
			in := e.input(t, input)
			if in.Status.Phase != tt.want || len(in.Status.Answers) != counted {
				t.Errorf("input = %+v, want %s with %d answers", in.Status, tt.want, counted)
			}
			for _, a := range in.Status.Answers {
				if want := a.By == "user:budi"; a.SelfApproved != want {
					t.Errorf("answer %+v, want selfApproved %t", a, want)
				}
			}
			phase := map[kinds.InputPhase]kinds.Phase{kinds.InputPending: kinds.PhaseAwaitingInput, kinds.InputSatisfied: kinds.PhasePending, kinds.InputRejected: kinds.PhaseDenied}[tt.want]
			if got := e.run(t, c.Record.Object.Metadata.Name).Status.Phase; got != phase {
				t.Errorf("the Run is %s, want %s", got, phase)
			}
		})
	}
}

func TestRunWaitsForEveryInput(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	d := policy.Decision{Obligations: []policy.Obligation{ownerObligation("a"), {From: []string{"group:owner"}, Quorum: 1, ExpiresIn: time.Hour}}}
	c, ins := judge(t, e, "deploy", d, plan)
	if _, err := e.answer(t, approve(ins[0].Object.Metadata.Name)); err != nil {
		t.Fatal(err)
	}
	if got := e.run(t, c.Record.Object.Metadata.Name); got.Status.Phase != kinds.PhaseAwaitingInput {
		t.Errorf("phase after one of two = %s", got.Status.Phase)
	}
	if _, err := e.answer(t, approve(ins[1].Object.Metadata.Name)); err != nil {
		t.Fatal(err)
	}
	if got := e.run(t, c.Record.Object.Metadata.Name); got.Status.Phase != kinds.PhasePending {
		t.Errorf("phase after both = %s", got.Status.Phase)
	}
}

func TestRejectDeniesTheRun(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c, ins := judge(t, e, "deploy", policy.Decision{Obligations: []policy.Obligation{ownerObligation("a")}}, plan)
	req := approve(ins[0].Object.Metadata.Name)
	req.Value = kinds.AnswerReject
	if _, err := e.answer(t, req); err != nil {
		t.Fatal(err)
	}
	got := e.run(t, c.Record.Object.Metadata.Name)
	if got.Status.Phase != kinds.PhaseDenied || got.Status.Error == nil || got.Status.Error.Reason != run.ReasonRejected || got.Status.FinishedAt == "" {
		t.Errorf("run = %+v", got.Status)
	}
}

func TestARunThatEndedLeavesNoInputToAnswer(t *testing.T) {
	t.Parallel()
	soon := policy.Obligation{Policies: []string{"b"}, Quorum: 1, ExpiresIn: time.Minute}
	for name, end := range map[string]func(e *env, inputs []store.Record) error{
		"one is rejected": func(e *env, ins []store.Record) error {
			req := approve(ins[1].Object.Metadata.Name)
			req.Value = kinds.AnswerReject
			_, err := e.answer(t, req)
			return err
		},
		"one expires": func(e *env, _ []store.Record) error {
			return e.store.Tx(t.Context(), func(tx *store.Tx) error {
				_, err := run.ExpireInputs(t.Context(), tx, t0.Add(2*time.Minute))
				return err
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			c, ins := judge(t, e, "deploy", policy.Decision{Obligations: []policy.Obligation{ownerObligation("a"), soon}}, plan)
			if err := end(e, ins); err != nil {
				t.Fatal(err)
			}
			left := ins[0].Object.Metadata.Name
			if in := e.input(t, left); in.Status.Phase != kinds.InputStale {
				t.Errorf("the other Input is %s, want Stale", in.Status.Phase)
			}
			for _, v := range []string{kinds.AnswerApprove, kinds.AnswerReject} {
				req := approve(left)
				req.Value = v
				_, err := e.answer(t, req)
				wantCode(t, err, run.CodeConflict, run.ReasonNotAnswerable)
			}
			if got := e.run(t, c.Record.Object.Metadata.Name).Status.Phase; !got.Final() {
				t.Errorf("the Run is %s, want it ended", got)
			}
		})
	}
}

func TestAnAnswerNeedsARunThatWaitsForIt(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c, ins := judge(t, e, "deploy", policy.Decision{Obligations: []policy.Obligation{ownerObligation("a")}}, plan)
	// A store of before kept an Input Pending though its Run had ended.
	if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		cur, err := run.Get(t.Context(), tx, c.Record.Object.Metadata.Name)
		if err != nil {
			return err
		}
		if err := cur.Advance(run.Cancel, "", "", t0); err != nil {
			return err
		}
		return cur.Save(t.Context(), tx)
	}); err != nil {
		t.Fatal(err)
	}
	_, err := e.answer(t, approve(ins[0].Object.Metadata.Name))
	wantCode(t, err, run.CodeConflict, run.ReasonNotAnswerable)
	if in := e.input(t, ins[0].Object.Metadata.Name); len(in.Status.Answers) != 0 {
		t.Errorf("answers = %+v, want none", in.Status.Answers)
	}
}

func TestConcurrentAnswersOneWins(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, ins := judge(t, e, "deploy", policy.Decision{Obligations: []policy.Obligation{ownerObligation("a")}}, plan)
	req := approve(ins[0].Object.Metadata.Name)
	req.ResourceVersion = ins[0].Object.Metadata.ResourceVersion
	if _, err := e.answer(t, req); err != nil {
		t.Fatal(err)
	}
	_, err := e.answer(t, req)
	wantCode(t, err, run.CodeConflict, run.ReasonNotAnswerable)
	req.ResourceVersion = ""
	_, err = e.answer(t, req)
	wantCode(t, err, run.CodeConflict, run.ReasonNotAnswerable)
}

func TestExpiredInputExpiresTheRun(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c, ins := judge(t, e, "deploy", policy.Decision{Obligations: []policy.Obligation{ownerObligation("a")}}, plan)
	expire := func(now time.Time) int {
		var n int
		if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
			var err error
			n, err = run.ExpireInputs(t.Context(), tx, now)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := expire(t0.Add(time.Hour)); n != 0 {
		t.Errorf("expired %d at expiresAt", n)
	}
	if n := expire(t0.Add(time.Hour + time.Second)); n != 1 {
		t.Errorf("expired %d after expiresAt", n)
	}
	if in := e.input(t, ins[0].Object.Metadata.Name); in.Status.Phase != kinds.InputExpired {
		t.Errorf("input = %s", in.Status.Phase)
	}
	if got := e.run(t, c.Record.Object.Metadata.Name); got.Status.Phase != kinds.PhaseExpired {
		t.Errorf("run = %s", got.Status.Phase)
	}
}

func TestOnlyTheFirstInputToExpireOfARunIsExpired(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	later, first := ownerObligation("a"), ownerObligation("b")
	later.ExpiresIn, first.ExpiresIn = 2*time.Hour, time.Hour
	c, ins := judge(t, e, "deploy", policy.Decision{Obligations: []policy.Obligation{later, first}}, plan)
	n := 0
	if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		n, err = run.ExpireInputs(t.Context(), tx, t0.Add(3*time.Hour))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("expired %d, want 1", n)
	}
	for i, want := range []kinds.InputPhase{kinds.InputStale, kinds.InputExpired} {
		if got := e.input(t, ins[i].Object.Metadata.Name).Status.Phase; got != want {
			t.Errorf("input %d = %s, want %s", i, got, want)
		}
	}
	got := e.run(t, c.Record.Object.Metadata.Name)
	if got.Status.Phase != kinds.PhaseExpired || !strings.Contains(got.Status.Error.Message, ins[1].Object.Metadata.Name) {
		t.Errorf("run = %s %+v, want Expired by the second input", got.Status.Phase, got.Status.Error)
	}
}

func TestChangedDigestMakesRunAndInputsStale(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c, ins := judge(t, e, "deploy", policy.Decision{Obligations: []policy.Obligation{ownerObligation("a")}}, plan)
	var stale bool
	err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		stale, err = run.CheckDigest(t.Context(), tx, &c, c.Status.Digest, t0)
		if err != nil || stale {
			return err
		}
		stale, err = run.CheckDigest(t.Context(), tx, &c, "sha256:other", t0)
		return err
	})
	if err != nil || !stale {
		t.Fatalf("CheckDigest = %v, %v", stale, err)
	}
	if got := e.run(t, c.Record.Object.Metadata.Name); got.Status.Phase != kinds.PhaseStale {
		t.Errorf("run = %s", got.Status.Phase)
	}
	if in := e.input(t, ins[0].Object.Metadata.Name); in.Status.Phase != kinds.InputStale {
		t.Errorf("input = %s", in.Status.Phase)
	}
	_, err = e.answer(t, approve(ins[0].Object.Metadata.Name))
	wantCode(t, err, run.CodeConflict, run.ReasonNotAnswerable)
}

func TestSummaryOfIntentBindsTheArgv(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	web := kerneltest.Object(t, e.ws.Catalog, "web.example.com/Service", "web", `{"image": "nginx"}`)
	c := e.mustCreate(t, e.request(t, web, "deploy"))
	traits := kinds.Traits{Effect: kinds.EffectWrite, Reversibility: kinds.Irreversible}
	digestOf := func(argv ...any) (map[string]any, string) {
		c.Spec.Inputs = map[string]any{"argv": argv}
		s, err := run.Summary(c, map[string]any{"image": "nginx"}, traits, nil)
		if err != nil {
			t.Fatal(err)
		}
		d, err := run.InputDigest(c.Status.Digest, s)
		if err != nil {
			t.Fatal(err)
		}
		return s, d
	}
	s, a := digestOf("df", "-h")
	if s["note"] != run.NoPreview || s["action"] != "deploy" {
		t.Errorf("summary = %v", s)
	}
	if spec, _ := s["spec"].(map[string]any); spec["image"] != "nginx" {
		t.Errorf("summary = %v, want the spec of the target", s)
	}
	argv := s["inputs"].(map[string]any)["argv"].([]any)
	tr := s["traits"].(map[string]any)
	if len(argv) != 2 || tr["reversibility"] != "irreversible" || tr["privilege"] != "root" {
		t.Errorf("summary = %v", s)
	}
	if _, b := digestOf("rm", "-rf", "/"); a == b {
		t.Error("another argv kept the digest of the Input")
	}
}

func TestAnInputHoldsTheStartOfALongSpecAndTheDigestOfAllOfIt(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	long := strings.Repeat("é", 200<<10)
	many := map[string]any{}
	for i := range 40000 {
		many[strconv.Itoa(i)] = "x"
	}
	for name, tt := range map[string]struct {
		spec map[string]any
		want func(shown any) bool
	}{
		"a long text": {map[string]any{"script": long + "a", "argv": []any{"echo"}}, func(shown any) bool {
			spec, _ := shown.(map[string]any)
			text, _ := spec["script"].(string)
			return strings.HasPrefix(text, "éé") && len(text) > 100<<10 && utf8.ValidString(text) && strings.HasSuffix(text, " more bytes are left out here") && cmp.Equal(spec["argv"], []any{"echo"})
		}},
		"many short texts": {map[string]any{"env": many}, func(shown any) bool {
			s, _ := shown.(string)
			return strings.Contains(s, "too much to show")
		}},
	} {
		plan := map[string]any{"spec": tt.spec, "action": "deploy", "nodes": []any{map[string]any{"name": "db", "spec": map[string]any{"script": long}}, map[string]any{"name": "web"}}}
		before, err := json.Marshal(plan, json.Deterministic(true))
		if err != nil {
			t.Fatal(err)
		}
		c, ins := judge(t, e, "deploy", policy.Decision{Obligations: []policy.Obligation{ownerObligation("a")}}, plan)
		in := e.input(t, ins[0].Object.Metadata.Name)
		if want, err := run.InputDigest(c.Status.Digest, plan); err != nil || in.Spec.Digest != want {
			t.Errorf("%s: the digest is %s, %v; want %s, of all of the plan", name, in.Spec.Digest, err, want)
		}
		b, err := json.Marshal(in.Spec.Plan)
		if err != nil || len(b) > 300<<10 {
			t.Errorf("%s: the plan of the Input takes %d bytes, %v; want it cut", name, len(b), err)
		}
		if !tt.want(in.Spec.Plan["spec"]) {
			t.Errorf("%s: the Input shows %.200v", name, in.Spec.Plan["spec"])
		}
		node, _ := in.Spec.Plan["nodes"].([]any)[0].(map[string]any)["spec"].(map[string]any)
		if text, _ := node["script"].(string); !strings.HasSuffix(text, "left out here") {
			t.Errorf("%s: a node shows %.100v, want it cut too", name, node)
		}
		if after, _ := json.Marshal(plan, json.Deterministic(true)); !bytes.Equal(before, after) {
			t.Errorf("%s: the plan given changed", name)
		}
	}
}

func TestAnInputShowsAsMuchOfASpecAsFits(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, size := range []int{200 << 10, 257 << 10, 300 << 10, 5 << 20} {
		plan := map[string]any{"spec": map[string]any{"script": strings.Repeat("x", size)}}
		_, ins := judge(t, e, "deploy", policy.Decision{Obligations: []policy.Obligation{ownerObligation("a")}}, plan)
		shown := e.input(t, ins[0].Object.Metadata.Name).Spec.Plan
		text, _ := shown["spec"].(map[string]any)["script"].(string)
		cut := size > 256<<10
		if (shown["specCut"] == true) != cut || !cut && len(text) != size || cut && (len(text) < 255<<10 || len(text) > 256<<10) {
			t.Errorf("a script of %d bytes shows %d, cut %v", size, len(text), shown["specCut"])
		}
	}
}

func TestPlanMustFitItsSchema(t *testing.T) {
	t.Parallel()
	if err := run.CheckPlan(plan); err != nil {
		t.Fatalf("a good plan: %v", err)
	}
	bad := map[string]any{"changes": []any{map[string]any{"target": "service/web", "op": "explode"}}}
	if err := run.CheckPlan(bad); !isReason(err, run.ReasonInvalidPlan) {
		t.Errorf("CheckPlan(bad op) = %v", err)
	}
	if err := run.CheckPlan(map[string]any{"steps": []any{}}); !isReason(err, run.ReasonInvalidPlan) {
		t.Errorf("CheckPlan(no changes) = %v", err)
	}
	withRef := map[string]any{"changes": []any{}, "planRef": map[string]any{"data": "cGxhbg=="}}
	if err := run.CheckPlan(withRef); err != nil {
		t.Errorf("CheckPlan(planRef) = %v", err)
	}
	for name, p := range map[string]map[string]any{
		"planRef without data":  {"changes": []any{}, "planRef": map[string]any{}},
		"planRef not an object": {"changes": []any{}, "planRef": "blob"},
		"blob without data":     {"changes": []any{}, "blobs": []any{map[string]any{"sensitive": true}}},
	} {
		if err := run.CheckPlan(p); !isReason(err, run.ReasonInvalidPlan) {
			t.Errorf("CheckPlan(%s) = %v", name, err)
		}
	}
}

func isReason(err error, reason string) bool {
	re, ok := errors.AsType[*run.Error](err)
	return ok && re.Reason == reason
}

func TestJudgeDeniesOrLetsTheRunWaitForItsLease(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c, ins := judge(t, e, "deploy", policy.Decision{Denied: true, DeniedBy: "freeze", Message: "frozen"}, nil)
	if c.Status.Phase != kinds.PhaseDenied || len(ins) != 0 || c.Status.Error.Message != "denied by Policy freeze: frozen" {
		t.Errorf("denied run = %+v", c.Status)
	}
	c, _ = judge(t, e, "deploy", policy.Decision{}, nil)
	if s := run.StateOf(c.Status); s.Phase != kinds.PhasePending || s.Condition != run.WaitingForLock {
		t.Errorf("allowed run = %+v", s)
	}
}

func TestInputCarriesThePlanItBindsTo(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c, ins := judge(t, e, "deploy", policy.Decision{Obligations: []policy.Obligation{ownerObligation("a")}}, plan)
	in := e.input(t, ins[0].Object.Metadata.Name)
	if in.Spec.Plan["changes"] == nil {
		t.Fatalf("plan = %v", in.Spec.Plan)
	}
	want, err := run.InputDigest(c.Status.Digest, in.Spec.Plan)
	if err != nil || in.Spec.Digest != want {
		t.Errorf("digest = %s, want %s (%v)", in.Spec.Digest, want, err)
	}
	other := map[string]any{"changes": []any{}}
	if d, _ := run.InputDigest(c.Status.Digest, other); d == in.Spec.Digest {
		t.Error("another plan kept the digest of the Input")
	}
}
