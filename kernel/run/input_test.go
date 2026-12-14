package run_test

import (
	"errors"
	"slices"
	"testing"
	"time"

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
	web := kerneltest.Object(t, e.ws.Catalog, "web.example.com/Service", "web", `{"image": "nginx"}`)
	req := e.request(t, web, action)
	req.Direct = false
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
	s, err := policy.SubjectOf(policy.Target{Object: rec.Object, Result: res, DeclaredBy: render.FieldManagerRootFiles}, "remove", nil)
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
		s, err := run.Summary(c, traits, nil)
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
	argv := s["inputs"].(map[string]any)["argv"].([]any)
	tr := s["traits"].(map[string]any)
	if len(argv) != 2 || tr["reversibility"] != "irreversible" || tr["privilege"] != "root" {
		t.Errorf("summary = %v", s)
	}
	if _, b := digestOf("rm", "-rf", "/"); a == b {
		t.Error("another argv kept the digest of the Input")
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
