package api_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/store"
)

func TestAnAgentThroughMCPNeverForces(t *testing.T) {
	e := newEnv(t)
	e.applyWorkspace()
	e.connect("cli").saveMachines("m1")
	taken := machine("m1")
	taken.Spec = map[string]any{"size": int64(2)}
	agent := e.connect("mcp")
	err := agent.call(api.MethodApply, api.ApplyParams{Objects: []object.Object{taken}, Force: true}, &apply.Result{})
	if code(err) != jsonrpc.CodeDenied || reason(err) != apply.ReasonForceByAgent {
		t.Errorf("a forced apply through mcp = %v, want Denied %s", err, apply.ReasonForceByAgent)
	}
	if err := agent.call(api.MethodApply, api.ApplyParams{Objects: []object.Object{taken}}, &apply.Result{}); reason(err) != apply.ReasonFieldConflict {
		t.Errorf("an apply of a field of cli through mcp = %v, want %s", err, apply.ReasonFieldConflict)
	}
}

func TestAnApprovalIsNeverAnsweredThroughMCP(t *testing.T) {
	e := newEnv(t)
	e.applyWorkspace()
	agent := e.connect("mcp")
	agent.saveMachines("m1")
	var res api.RunResult
	agent.must(api.MethodRun, api.RunParams{Target: api.Ref{APIVersion: machineAPI, Kind: "Machine", Name: "m1"}, Action: "risky"}, &res)
	name := res.Run.Metadata.Name
	e.await(name, kinds.PhaseAwaitingInput)
	if err := agent.call(api.MethodAnswer, api.AnswerParams{Input: name + "-0", Value: kinds.AnswerApprove}, &object.Object{}); code(err) != jsonrpc.CodeDenied {
		t.Errorf("an answer through mcp = %v, want Denied", err)
	}
	if c := e.runOf(name); c.Status.Phase != kinds.PhaseAwaitingInput {
		t.Errorf("phase after the answer = %s, want AwaitingInput", c.Status.Phase)
	}
}

func TestAnApplyThatExpectsADiffIsRefusedOnceItWouldDiffer(t *testing.T) {
	e := newEnv(t)
	e.applyWorkspace()
	user, agent := e.connect("cli"), e.connect("mcp")
	objs := []object.Object{machine("m1"), machine("m2")}
	dry := func() string {
		t.Helper()
		var res apply.Result
		agent.must(api.MethodApply, api.ApplyParams{Objects: objs, DryRun: true}, &res)
		if res.Digest == "" {
			t.Fatal("a dry run has no digest")
		}
		return res.Digest
	}
	refused := func(what string, objs []object.Object, digest string) {
		t.Helper()
		err := agent.call(api.MethodApply, api.ApplyParams{Objects: objs, Expect: digest}, &apply.Result{})
		if code(err) != jsonrpc.CodeConflict || reason(err) != apply.ReasonDiffChanged {
			t.Errorf("%s = %v, want Conflict %s", what, err, apply.ReasonDiffChanged)
		}
	}
	digest := dry()
	if again := dry(); again != digest {
		t.Errorf("two dry runs of the same have the digests %s and %s", digest, again)
	}

	other := []object.Object{machine("m1"), machine("m2")}
	other[1].Spec = map[string]any{"size": int64(9)}
	refused("an apply of other objects", other, digest)

	// Another field of the object, by another field manager: the patch the
	// agent would make is the same, the object is not.
	m1 := machine("m1")
	m1.Metadata.Labels = map[string]string{"env": "prod"}
	m1.Spec = map[string]any{"test": map[string]any{}}
	user.must(api.MethodApply, api.ApplyParams{Objects: []object.Object{m1}, SaveOnly: true}, &apply.Result{})
	refused("an apply after the object changed", objs, digest)

	var res apply.Result
	digest = dry()
	agent.must(api.MethodApply, api.ApplyParams{Objects: objs, Expect: digest}, &res)
	if res.Digest != digest || len(res.Runs) != 2 {
		t.Errorf("apply = digest %s and %d runs, want %s and 2", res.Digest, len(res.Runs), digest)
	}
	for _, name := range res.Runs {
		e.await(name, kinds.PhaseSucceeded)
	}
}

func TestTheNameOfAnMCPClientIsAClaimInTheAuditOnly(t *testing.T) {
	e := newEnv(t)
	e.applyWorkspace()
	target := api.RunParams{Target: api.Ref{APIVersion: machineAPI, Kind: "Machine", Name: "m1"}, Action: "run"}
	agent, user := e.connect("mcp"), e.connect("cli")
	user.saveMachines("m1")
	ask := func(c *client, claim string) kinds.RunSpec {
		t.Helper()
		var res api.RunResult
		if err := c.conn.Call(jsonrpc.WithClient(t.Context(), claim), api.MethodRun, target, &res); err != nil {
			t.Fatal(err)
		}
		return e.await(res.Run.Metadata.Name, kinds.PhaseSucceeded).Spec
	}
	spec := ask(agent, "user:"+e.owner+"\n\x1b[2J")
	if spec.Client != "user:"+e.owner+"[2J" {
		t.Errorf("client = %q, want the claim without control characters", spec.Client)
	}
	if want := "agent:" + e.owner; spec.Principal != want || spec.CreatedBy != want || spec.Surface != "mcp" {
		t.Errorf("a client that claims to be the owner runs as %s, createdBy %s, through %s", spec.Principal, spec.CreatedBy, spec.Surface)
	}
	if long := ask(agent, strings.Repeat("é", 500)).Client; long != strings.Repeat("é", 128) {
		t.Errorf("a long claim is kept with %d characters, want 128", len([]rune(long)))
	}
	if c := ask(user, "editor").Client; c != "" {
		t.Errorf("a claim through cli is kept as %q, want none", c)
	}
	var buf strings.Builder
	if err := e.store.ExportAudit(t.Context(), &buf, store.AuditFilter{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), `"client":"user:`+e.owner+`[2J"`) {
		t.Error("no audit entry carries the claim")
	}
}

func TestExplainDescribesAKindAndAField(t *testing.T) {
	e := newEnv(t)
	e.applyWorkspace()
	c := e.connect("mcp")
	var x api.Explanation
	var d api.Discovery
	c.must(api.MethodDiscover, nil, &d)
	if !slices.ContainsFunc(d.Kinds, func(k api.KindInfo) bool { return k.Names.Kind == "Machine" && k.Lifecycle.Delete == "remove" }) {
		t.Error("api/discover does not give the lifecycle of Machine")
	}
	c.must(api.MethodExplain, api.ExplainParams{APIVersion: machineAPI, Kind: "Machine"}, &x)
	if x.Package != "machines" || x.Lifecycle.Converge != "apply" || x.Lifecycle.Delete != "remove" || len(x.Actions) != len(actionNames) || x.Schema == nil || x.Schema.Spec["type"] != "object" {
		t.Fatalf("explain Machine = %+v", x)
	}
	for _, a := range x.Actions {
		if a.Name == "risky" && (a.Traits.Reversibility != kinds.Irreversible || *a.Traits.Idempotent || a.Inputs["type"] != "object") {
			t.Errorf("risky = %+v, want its complete traits and inputs", a)
		}
	}
	field := func(apiVersion, kind, path string) map[string]any {
		t.Helper()
		var x api.Explanation
		c.must(api.MethodExplain, api.ExplainParams{APIVersion: apiVersion, Kind: kind, Field: path}, &x)
		if x.Schema != nil || x.Actions != nil {
			t.Errorf("explain %s %s gives the whole kind too", kind, path)
		}
		return x.FieldSchema
	}
	if f := field(machineAPI, "Machine", "spec.size"); f["type"] != "integer" {
		t.Errorf("spec.size = %v", f)
	}
	if f := field(machineAPI, "Machine", "spec"); f["properties"] == nil {
		t.Errorf("spec = %v", f)
	}
	if f := field(kinds.APIVersion, kinds.Run, "spec.target.name"); f["type"] != "string" {
		t.Errorf("spec.target.name of a Run = %v", f)
	}
	// Through $defs, and through the elements of an array.
	if f := field(kinds.APIVersion, kinds.Definition, "spec.actions.name"); f["type"] != "string" {
		t.Errorf("spec.actions.name of a Definition = %v", f)
	}
	// In the branches of a schema.
	if f := field(kinds.APIVersion, kinds.Secret, "spec.source.ref"); f["type"] != "string" {
		t.Errorf("spec.source.ref of a Secret = %v", f)
	}
	if f := field(kinds.APIVersion, kinds.Project, "spec.privilege.cache"); f["oneOf"] == nil {
		t.Errorf("spec.privilege.cache of a Project = %v", f)
	}
	if f := field(machineAPI, "Machine", "spec.steps.target"); f["type"] != "string" {
		t.Errorf("spec.steps.target = %v, want it from one of the branches of the elements", f)
	}
	if cases, _ := field(machineAPI, "Machine", "spec.steps.id")["anyOf"].([]any); len(cases) != 2 {
		t.Errorf("spec.steps.id = %v, want both ways the branches describe it", cases)
	}
	// Through $ref, allOf, items and prefixItems, with what each one says.
	str, integer := map[string]any{"type": "string"}, map[string]any{"type": "integer"}
	inner := map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{"id": str}}
	for path, want := range map[string]map[string]any{
		"spec.part": {
			"type": "object", "description": "ours", "required": []any{"name"}, "properties": map[string]any{"name": str},
			"allOf": []any{
				map[string]any{"required": []any{"size"}, "properties": map[string]any{"size": integer}},
				map[string]any{"properties": map[string]any{"inner": inner}},
			},
		},
		"spec.part.name": str, "spec.part.size": integer, "spec.part.inner": inner, "spec.part.inner.id": str,
		"spec.parts":      {"type": "array", "items": map[string]any{"$ref": "#/$defs/part"}},
		"spec.parts.name": str, "spec.pair.left": str, "spec.pair.right": {"type": "boolean"},
	} {
		if diff := cmp.Diff(want, field(machineAPI, "Machine", path)); diff != "" {
			t.Errorf("%s (-want +got):\n%s", path, diff)
		}
	}
	for _, p := range []api.ExplainParams{
		{APIVersion: machineAPI, Kind: "Machine", Field: "spec.part.inner.nope"},
		{APIVersion: machineAPI, Kind: "Machine", Field: "spec.parts.size"},
		{APIVersion: machineAPI, Kind: "Machine", Field: "spec.pair.nope"},
		{APIVersion: kinds.APIVersion, Kind: kinds.Project, Field: "spec.privilege.nope"},
		{APIVersion: machineAPI, Kind: "Machine", Field: "spec.steps.nope"},
		{APIVersion: machineAPI, Kind: "Nope"},
		{APIVersion: machineAPI, Kind: "Machine", Field: "spec.nope"},
		{APIVersion: machineAPI, Kind: "Machine", Field: "nope"},
		{APIVersion: kinds.APIVersion, Kind: kinds.Secret, Field: "status"},
	} {
		if err := c.call(api.MethodExplain, p, &x); code(err) != jsonrpc.CodeNotFound {
			t.Errorf("explain %+v = %v, want NotFound", p, err)
		}
	}
}
