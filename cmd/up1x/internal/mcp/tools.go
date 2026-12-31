package mcp

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/up1x/up1x/cmd/up1x/internal/steps"
	"github.com/up1x/up1x/cmd/up1x/internal/why"
	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/value"
)

const (
	// settleTime is the settleTime of a server.
	settleTime = 10 * time.Second
	// pollInterval is how often it looks at them.
	pollInterval = 100 * time.Millisecond
	// maxLogText bounds, in bytes of JSON, the log that one call returns.
	maxLogText = 256 << 10
	// defaultLimit is how many objects a list returns without a limit, and
	// maxLimit the most that one may ask for.
	defaultLimit = 50
	maxLimit     = 500
)

// tool is a tool with the function that answers it.
type tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations map[string]any `json:"annotations"`

	call func(s *server, ctx context.Context, args map[string]any) (any, error)
}

func text(description string) map[string]any {
	return map[string]any{"type": "string", "description": description}
}

func inputs(required []string, properties map[string]any) map[string]any {
	return map[string]any{"type": "object", "additionalProperties": false, "required": required, "properties": properties}
}

func limitArg(description string) map[string]any {
	return map[string]any{"type": "integer", "minimum": 1, "maximum": maxLimit, "default": defaultLimit, "description": description}
}

var (
	readOnly = map[string]any{"readOnlyHint": true}
	// changes marks a tool that may do anything an action does.
	changes = map[string]any{"readOnlyHint": false, "destructiveHint": true, "idempotentHint": false}

	targetText = text("The object, as <kind>/<name>, such as command/hello.")
	dryRunFlag = map[string]any{"type": "boolean", "description": "Only return what would happen."}
)

// tools are the tools that every workspace has.
var tools = []tool{
	{
		Name: "up1x_run",
		Description: "Run an action on an object. Returns the Run with its phase, its outputs or error once it ended, log, the end of what it printed, and steps, the Runs that it made, such as those of a Workflow. " +
			"It waits up to 10 seconds, and not for an approval; next says how to go on.",
		InputSchema: inputs([]string{"up1x_target"}, map[string]any{
			"up1x_target":  targetText,
			"action":       text("The action; without it, the default action of the kind."),
			"inputs":       map[string]any{"type": "object", "description": "The inputs of the action, as up1x_explain of the kind describes them."},
			"up1x_dry_run": dryRunFlag,
		}),
		Annotations: changes, call: withArgs("up1x_run", (*server).run),
	},
	{
		Name: "up1x_get",
		Description: "Read an object or a part of it. A Run comes with log, the end of what it printed, with steps, the Runs that it made, and, while it has not ended, with next, which says what to do. " +
			"The name of a Run may be the last 8 characters of its id.",
		InputSchema: inputs([]string{"up1x_target"}, map[string]any{
			"up1x_target": targetText,
			"subresource": map[string]any{
				"enum":        []string{api.SubStatus, api.SubRendered, api.SubRuns, api.SubLogs, api.SubInput},
				"description": "status, rendered (the effective spec), runs (the Runs on the object, or the steps of a Run) or, of a Run, logs (all of its log) or input.",
			},
			"after":    map[string]any{"type": "integer", "minimum": 0, "description": "For logs, the next of the answer before."},
			"limit":    limitArg("For runs, how many to return, oldest first."),
			"continue": text("For runs, the continue of the page before."),
			"wait": map[string]any{
				"type": "integer", "minimum": 0, "maximum": maxWait, "default": 0,
				"description": "For a Run, for how many seconds to wait until it ends or awaits a person.",
			},
		}),
		Annotations: readOnly, call: withArgs("up1x_get", (*server).get),
	},
	{
		Name:        "up1x_list",
		Description: "List the objects of a kind.",
		InputSchema: inputs([]string{"kind"}, map[string]any{
			"kind":          text("The kind, such as command, run or definition."),
			"labelSelector": text("key=value terms joined by commas."),
			"fieldSelector": text("metadata.name, metadata.namespace or status.phase, with = or !=, joined by commas."),
			"limit":         limitArg("How many to return."),
			"continue":      text("The continue of the page before."),
		}),
		Annotations: readOnly, call: withArgs("up1x_list", (*server).list),
	},
	{
		Name:        "up1x_explain",
		Description: "Describe a kind: the schemas of its spec and status, its actions with their inputs and traits, its lifecycle and events. With field, only the schema of that field.",
		InputSchema: inputs([]string{"kind"}, map[string]any{
			"kind":  text("The kind, such as command."),
			"field": text("The path of a field, such as spec.host."),
		}),
		Annotations: readOnly, call: withArgs("up1x_explain", (*server).explain),
	},
	{
		Name: "up1x_apply",
		Description: "Declare objects, in two steps. First call it with objects only: nothing is stored, and the answer has the diff and its diffId. " +
			"Then call it with the same objects and that diffId to store them and converge them. It is refused when anything changed in between. " +
			"The objects are your whole intent: a field you declared before and no longer send is removed. " +
			"Project, Policy, Role and RoleBinding are written in up1x.yaml only, and a field that another writer owns cannot be taken.",
		InputSchema: inputs([]string{"objects"}, map[string]any{
			"objects": map[string]any{
				"type": "array", "minItems": 1,
				"items": map[string]any{
					"type": "object", "required": []string{"apiVersion", "kind", "metadata"},
					"properties": map[string]any{
						"apiVersion": text("<group>/<version>, as up1x_explain of the kind gives it."),
						"kind":       text("The kind, such as Command."),
						"metadata": map[string]any{
							"type": "object", "required": []string{"name"},
							"properties": map[string]any{"name": map[string]any{"type": "string"}},
						},
						"spec": map[string]any{"type": "object"},
					},
				},
			},
			"diffId": text("The diffId of the diff of these objects. Without it, the call is a dry run."),
		}),
		Annotations: changes, call: withArgs("up1x_apply", (*server).apply),
	},
	{
		Name:        "up1x_delete",
		Description: "Delete an object through a Run of the delete of its kind. An object that up1x.yaml declares comes back with the next up1x apply.",
		InputSchema: inputs([]string{"up1x_target"}, map[string]any{"up1x_target": targetText, "up1x_dry_run": dryRunFlag}),
		Annotations: changes, call: withArgs("up1x_delete", (*server).delete),
	},
	{
		Name:        "up1x_cancel",
		Description: "Cancel a Run that has not ended, with its steps. What it did so far stays, but for what its steps under finally clean up, which still run. A second cancel ends it at once. Returns the Run as up1x_get does.",
		InputSchema: inputs([]string{"up1x_target"}, map[string]any{"up1x_target": text("The Run, as run/<id>.")}),
		Annotations: changes, call: withArgs("up1x_cancel", (*server).cancel),
	},
}

// withArgs adapts fn, the function of the tool named name, which takes its arguments as P.
// An argument that P does not have is refused.
func withArgs[P any](name string, fn func(*server, context.Context, P) (any, error)) func(*server, context.Context, map[string]any) (any, error) {
	var has []string
	for f := range reflect.TypeFor[P]().Fields() {
		arg, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		has = append(has, arg)
	}
	return func(s *server, ctx context.Context, args map[string]any) (any, error) {
		for _, arg := range slices.Sorted(maps.Keys(args)) {
			if !slices.Contains(has, arg) {
				return nil, jsonrpc.NewError(jsonrpc.CodeInvalidParams, "InvalidParams", fmt.Sprintf("%s has no argument %s; it takes %s", name, arg, strings.Join(has, ", ")))
			}
		}
		var p P
		if err := value.UnmarshalValue(args, &p); err != nil {
			return nil, jsonrpc.NewError(jsonrpc.CodeInvalidParams, "InvalidParams", err.Error())
		}
		return fn(s, ctx, p)
	}
}

func (s *server) listTools(ctx context.Context) (map[string]any, error) {
	all := tools
	if s.ActionTools {
		own, err := s.actionTools(ctx)
		if err != nil {
			return nil, err
		}
		all = slices.Concat(tools, own)
	}
	return map[string]any{"tools": all}, nil
}

// callTool answers tools/call. What goes wrong within a tool is told in its
// result, where the model sees it.
func (s *server) callTool(ctx context.Context, params map[string]any) (map[string]any, error) {
	name, _ := params["name"].(string)
	args, ok := params["arguments"].(map[string]any)
	if !ok && params["arguments"] != nil {
		return nil, invalid("arguments must be an object")
	}
	if args == nil {
		args = map[string]any{}
	}
	i := slices.IndexFunc(tools, func(t tool) bool { return t.Name == name })
	var t tool
	switch {
	case i >= 0:
		t = tools[i]
	case s.ActionTools:
		own, err := s.actions(ctx)
		if err != nil {
			return toolError(err), nil
		}
		if i = slices.IndexFunc(own, func(a action) bool { return a.tool == name }); i >= 0 {
			t.call = func(s *server, ctx context.Context, args map[string]any) (any, error) {
				return s.runAction(ctx, own[i], args)
			}
		}
	}
	if t.call == nil {
		return nil, invalid("unknown tool: " + name)
	}
	res, err := t.call(s, ctx, args)
	if err != nil {
		return toolError(err), nil
	}
	v, err := toValue(res)
	if err != nil {
		return toolError(err), nil
	}
	if _, ok := v.(map[string]any); !ok {
		v = map[string]any{"items": v}
	}
	body, err := encode(v)
	if err != nil {
		return toolError(err), nil
	}
	return toolResult(body, v), nil
}

func toolResult(body string, v any) map[string]any {
	return map[string]any{"content": []any{map[string]any{"type": "text", "text": body}}, "structuredContent": v}
}

// toolError returns the result of a tool that failed with err, with the code
// and the reason of the kernel.
func toolError(err error) map[string]any {
	e := map[string]any{"message": err.Error()}
	if je, ok := errors.AsType[*jsonrpc.Error](err); ok {
		e["code"], e["message"] = je.Code, je.Message
		if je.Data != nil {
			e["reason"], e["retryable"], e["details"] = je.Data.Reason, je.Data.Retryable, je.Data.Details
		}
	}
	body, eerr := encode(map[string]any{"error": e})
	if eerr != nil {
		delete(e, "details")
		body = err.Error()
	}
	res := toolResult(body, map[string]any{"error": e})
	res["isError"] = true
	return res
}

// target returns the object that ref, <kind>/<name>, names.
func (s *server) target(ctx context.Context, ref string) (api.Ref, error) {
	kind, name, ok := strings.Cut(ref, "/")
	if !ok || name == "" {
		return api.Ref{}, invalid(fmt.Sprintf("up1x_target is <kind>/<name>, not %q", ref))
	}
	k, err := s.Kind(ctx, kind)
	if err != nil {
		return api.Ref{}, err
	}
	out := api.Ref{APIVersion: k.APIVersion, Kind: k.Names.Kind, Name: name}
	if isRun(out) {
		out.Name, err = s.RunName(ctx, name)
	}
	return out, err
}

func isRun(r api.Ref) bool { return r.APIVersion == kinds.APIVersion && r.Kind == kinds.Run }

type runArgs struct {
	Target string         `json:"up1x_target"`
	Action string         `json:"action,omitzero"`
	Inputs map[string]any `json:"inputs,omitzero"`
	DryRun bool           `json:"up1x_dry_run,omitzero"`
}

func (s *server) run(ctx context.Context, a runArgs) (any, error) {
	ref, err := s.target(ctx, a.Target)
	if err != nil {
		return nil, err
	}
	return s.runOn(ctx, ref, a.Action, a.Inputs, a.DryRun)
}

func (s *server) runOn(ctx context.Context, ref api.Ref, action string, inputs map[string]any, dryRun bool) (any, error) {
	dir, err := s.CallerDir(ctx)
	if err != nil {
		return nil, err
	}
	var res api.RunResult
	if err := s.Call(ctx, api.MethodRun, api.RunParams{Target: ref, Action: action, Inputs: inputs, DryRun: dryRun, CallerDir: dir}, &res); err != nil {
		return nil, err
	}
	first := runInfo{Run: res.Run.Metadata.Name, Target: ref.Kind + "/" + ref.Name, Action: action, DryRun: dryRun}
	var status kinds.RunStatus
	if err := value.UnmarshalValue(res.Run.Status, &status); err == nil {
		first.Phase = status.Phase
	}
	runs := s.settle(ctx, []runInfo{first})
	if _, err := encode(runs[0]); err != nil {
		shorten(runs, func() any { return runs[0] })
	}
	return runs[0], nil
}

type getArgs struct {
	Target      string `json:"up1x_target"`
	Subresource string `json:"subresource,omitzero"`
	After       int64  `json:"after,omitzero"`
	Limit       int    `json:"limit,omitzero"`
	Continue    string `json:"continue,omitzero"`
	Wait        int    `json:"wait,omitzero"`
}

func (s *server) get(ctx context.Context, a getArgs) (any, error) {
	ref, err := s.target(ctx, a.Target)
	if err != nil {
		return nil, err
	}
	if a.Wait < 0 || a.Wait > maxWait {
		return nil, invalid(fmt.Sprintf("wait is from 0 to %d seconds", maxWait))
	}
	var st stand
	if a.Wait > 0 {
		if !isRun(ref) {
			return nil, invalid("only a Run is waited for, not " + a.Target)
		}
		if st, err = s.await(ctx, ref.Name, time.Now().Add(time.Duration(a.Wait)*time.Second)); err != nil {
			return nil, err
		}
	}
	p := api.GetParams{Ref: ref, Subresource: a.Subresource, After: a.After}
	switch a.Subresource {
	case api.SubLogs:
		return s.logs(ctx, p)
	case api.SubRuns:
		p.Subresource = ""
		var o object.Object
		if err := s.Call(ctx, api.MethodGet, p, &o); err != nil {
			return nil, err
		}
		labels := run.LabelTarget + "=" + o.Metadata.UID
		if isRun(ref) {
			labels = run.LabelChildOf + "=" + ref.Name
		}
		page, err := s.page(ctx, api.ListParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, LabelSelector: labels, Limit: a.Limit, Continue: a.Continue})
		if err == nil && isRun(ref) {
			// One that reads a Secret for its parent is no step.
			page.Items = slices.DeleteFunc(page.Items, func(o any) bool {
				_, ok := labelsOf(o)[run.LabelResolvesFor]
				return ok
			})
		}
		return page, err
	}
	v, err := s.read(ctx, p)
	if m, ok := v.(map[string]any); ok && isRun(ref) && a.Subresource == "" {
		s.addResult(ctx, m, st.held)
	}
	return v, err
}

// labelsOf returns the labels of o, an object as the API gives it.
func labelsOf(o any) map[string]any {
	obj, _ := o.(map[string]any)
	meta, _ := obj["metadata"].(map[string]any)
	labels, _ := meta["labels"].(map[string]any)
	return labels
}

// logs returns a part of the log of a Run, no longer than maxLogText.
func (s *server) logs(ctx context.Context, p api.GetParams) (any, error) {
	var logs api.Logs
	if err := s.Call(ctx, api.MethodGet, p, &logs); err != nil {
		return nil, err
	}
	size := 0
	for i, e := range logs.Entries {
		b, err := jcs.Marshal(e)
		if err != nil {
			return nil, err
		}
		if size += len(b); size <= maxLogText {
			continue
		}
		if i == 0 {
			// It would never fit, so it is cut rather than left for the next
			// call. A character is at most 6 bytes of JSON for each of its own.
			cut := strings.ToValidUTF8(e.Data[:min(len(e.Data), maxLogText/6)], "")
			logs.Entries[0].Data = fmt.Sprintf("%s\n[cut: %d more bytes; up1x logs shows them all]\n", cut, len(e.Data)-len(cut))
			i = 1
		}
		if i < len(logs.Entries) {
			logs.Entries, logs.Next, logs.Ended = logs.Entries[:i], logs.Entries[i-1].Seq, false
		}
		break
	}
	return logs, nil
}

// read returns an object, or a subresource of it.
func (s *server) read(ctx context.Context, p api.GetParams) (any, error) {
	var raw jsontext.Value
	if err := s.Call(ctx, api.MethodGet, p, &raw); err != nil {
		return nil, err
	}
	v, err := value.Decode(raw)
	if err != nil {
		return nil, err
	}
	if p.Subresource == api.SubRendered || p.Subresource == api.SubStatus {
		return v, nil
	}
	return markObject(v), nil
}

type listArgs struct {
	Kind          string `json:"kind"`
	LabelSelector string `json:"labelSelector,omitzero"`
	FieldSelector string `json:"fieldSelector,omitzero"`
	Limit         int    `json:"limit,omitzero"`
	Continue      string `json:"continue,omitzero"`
}

func (s *server) list(ctx context.Context, a listArgs) (any, error) {
	k, err := s.Kind(ctx, a.Kind)
	if err != nil {
		return nil, err
	}
	return s.page(ctx, api.ListParams{
		APIVersion: k.APIVersion, Kind: k.Names.Kind, LabelSelector: a.LabelSelector, FieldSelector: a.FieldSelector,
		Limit: a.Limit, Continue: a.Continue,
	})
}

type listPage struct {
	Items           []any  `json:"items"`
	ResourceVersion string `json:"resourceVersion"`
	Continue        string `json:"continue,omitzero"`
}

// page returns a page of the list that p asks for.
func (s *server) page(ctx context.Context, p api.ListParams) (page listPage, err error) {
	if p.Limit == 0 {
		p.Limit = defaultLimit
	}
	if p.Limit < 0 || p.Limit > maxLimit {
		return page, invalid(fmt.Sprintf("limit is from 1 to %d", maxLimit))
	}
	if err := s.Call(ctx, api.MethodList, p, &page); err != nil {
		return page, err
	}
	for i, o := range page.Items {
		page.Items[i] = markObject(o)
	}
	return page, nil
}

type explainArgs struct {
	Kind  string `json:"kind"`
	Field string `json:"field,omitzero"`
}

func (s *server) explain(ctx context.Context, a explainArgs) (any, error) {
	k, err := s.Kind(ctx, a.Kind)
	if err != nil {
		return nil, err
	}
	var raw jsontext.Value
	if err := s.Call(ctx, api.MethodExplain, api.ExplainParams{APIVersion: k.APIVersion, Kind: k.Names.Kind, Field: a.Field}, &raw); err != nil {
		return nil, err
	}
	v, err := value.Decode(raw)
	if err != nil || k.Origin == string(kinds.OriginKernel) {
		return v, err
	}
	return markSchema(v), nil
}

type applyArgs struct {
	Objects []object.Object `json:"objects"`
	DiffID  string          `json:"diffId,omitzero"`
}

// apply returns the diff of the objects and its id, or, given the id, applies
// them. The id is the digest of the dry run, which the kernel compares within
// the transaction that stores the objects; nothing is kept in between.
func (s *server) apply(ctx context.Context, a applyArgs) (any, error) {
	if len(a.Objects) == 0 {
		return nil, invalid("objects is empty")
	}
	var res apply.Result
	p := api.ApplyParams{Objects: a.Objects, DryRun: a.DiffID == "", Expect: a.DiffID}
	if err := s.Call(ctx, api.MethodApply, p, &res); err != nil {
		return nil, err
	}
	if p.DryRun {
		return map[string]any{
			"dryRun": true, "diffId": res.Digest, "changes": res.Changes,
			"next": "Nothing is stored yet. To apply this, call up1x_apply again with the same objects and this diffId.",
		}, nil
	}
	return s.changed(ctx, &res), nil
}

type deleteArgs struct {
	Target string `json:"up1x_target"`
	DryRun bool   `json:"up1x_dry_run,omitzero"`
}

func (s *server) delete(ctx context.Context, a deleteArgs) (any, error) {
	ref, err := s.target(ctx, a.Target)
	if err != nil {
		return nil, err
	}
	var res apply.Result
	p := api.DeleteParams{Targets: []render.ObjectRef{{APIVersion: ref.APIVersion, Kind: ref.Kind, Name: ref.Name}}, DryRun: a.DryRun}
	if err := s.Call(ctx, api.MethodDelete, p, &res); err != nil {
		return nil, err
	}
	if a.DryRun {
		return map[string]any{"dryRun": true, "changes": res.Changes}, nil
	}
	return s.changed(ctx, &res), nil
}

// changed returns what an apply or a delete did, with its Runs. All of it is
// stored by now, so it never fails: an agent that saw an error would do it
// again.
func (s *server) changed(ctx context.Context, res *apply.Result) any {
	runs := make([]runInfo, len(res.Runs))
	for i, name := range res.Runs {
		runs[i] = runInfo{Run: name}
	}
	out := map[string]any{"applyId": res.ApplyID, "changes": res.Changes, "runs": s.settle(ctx, runs)}
	if _, err := encode(out); err != nil {
		delete(out, "changes")
		out["note"] = "This is stored. Its changes are too long to show; read the objects with up1x_get."
		shorten(runs, func() any { return out })
	}
	return out
}

// runInfo is how a Run stands.
type runInfo struct {
	Run string `json:"run"`
	// Step is the name of the step that the Run is.
	Step   string `json:"step,omitzero"`
	Target string `json:"target,omitzero"`
	Action string `json:"action,omitzero"`
	// Phase is the last one known, and empty when none is.
	Phase   kinds.Phase     `json:"phase,omitzero"`
	DryRun  bool            `json:"dryRun,omitzero"`
	Plan    map[string]any  `json:"plan,omitzero"`
	Outputs map[string]any  `json:"outputs,omitzero"`
	Error   *kinds.RunError `json:"error,omitzero"`
	// Log is the end of what the Run printed, as text.
	Log string `json:"log,omitzero"`
	// Steps are the Runs that the Run made, in that order, each with Error and Log only
	// when it failed.
	Steps []runInfo `json:"steps,omitzero"`
	// Why says why the Run asks for an approval, for the person who gives it.
	Why []string `json:"why,omitzero"`
	// Next is what to do about a Run that has not ended, or whose answer is
	// not whole.
	Next string `json:"next,omitzero"`
}

// shorten takes from runs what may be long, and their logs and steps too when answer, which
// holds the runs, is still too long without that.
// shortcut: thousands of Runs are still too long for one answer, split them
// when an apply ever makes as many.
func shorten(runs []runInfo, answer func() any) {
	cutErrors(runs)
	for i := range runs {
		r := &runs[i]
		r.Plan, r.Outputs, r.Why = nil, nil, nil
		if r.Next == "" {
			r.Next = "The Run is made; its outputs are too long to show."
		}
	}
	if _, err := encode(answer()); err == nil {
		return
	}
	for i := range runs {
		if r := &runs[i]; r.Log != "" || len(r.Steps) > 0 {
			r.dropResult()
		}
	}
}

// settle fills in how runs stand, once each has ended or waits for a person,
// or after the settleTime, with the ends of their logs and their steps. They are made
// already, so one that cannot be read stays as it was last known, and says so.
func (s *server) settle(ctx context.Context, runs []runInfo) []runInfo {
	deadline := time.Now().Add(s.settleTime)
	stands := make([]stand, len(runs))
	for i := range runs {
		r := &runs[i]
		st, err := s.await(ctx, r.Run, deadline)
		if o := st.run; o.Metadata.Name != "" {
			*r = runInfo{
				Run: r.Run, Step: o.Metadata.Labels[run.LabelStep], Target: o.Spec.Target.Kind + "/" + o.Spec.Target.Name, Action: o.Spec.Action, Phase: o.Status.Phase,
				DryRun: o.Spec.DryRun, Plan: o.Status.Plan, Outputs: o.Status.Outputs, Error: o.Status.Error, Next: st.next, Why: st.why,
			}
		}
		if err != nil {
			r.Next = "The Run is made, do not make it again. How it stands could not be read (" + err.Error() + "); read it with up1x_get run/" + r.Run + "."
			continue
		}
		stands[i] = st
	}
	ctx, cancel := context.WithTimeout(ctx, readTime)
	defer cancel()
	for i := range runs {
		if st := stands[i]; st.run.Metadata.Name != "" {
			s.tell(ctx, &runs[i], st.run, st.held)
		}
	}
	trim(runs)
	return runs
}

// why returns why the Run named run asks for an approval, as far as that can be read: it
// only helps the agent tell the person.
func (s *server) why(ctx context.Context, run string) []string {
	var ins []object.Object
	p := api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: run, Subresource: api.SubInput}
	if err := s.Call(ctx, api.MethodGet, p, &ins); err != nil {
		return nil
	}
	for _, in := range ins {
		plan, _ := in.Spec["plan"].(map[string]any)
		if in.Status["phase"] == string(kinds.InputPending) && plan != nil {
			return why.Lines(plan)
		}
	}
	return nil
}

// next says what to do about r, a Run that has not ended, and why it or its steps ask for an
// approval. open are its steps that have not ended, and stuck whether they all wait for a
// person, as steps.Open gives them. It reports whether nothing of r goes on until a person
// answers.
func (s *server) next(ctx context.Context, r steps.Run, open []steps.Run, stuck bool) (next string, why []string, rests bool, err error) {
	name := r.Metadata.Name
	again := " Read it again with up1x_get run/" + name
	const cannot = " You cannot approve it."
	if p := r.Status.Phase; p == kinds.PhaseAwaitingInput || p == kinds.PhaseUnknown {
		if p == kinds.PhaseAwaitingInput {
			why = s.why(ctx, name)
		}
		return "A person answers this in their own terminal: up1x approve " + name + "." + cannot + again + ".", why, true, nil
	}
	rests = stuck
	if r.Behind, err = steps.Behind(ctx, s.Call, r); err != nil {
		return "", nil, false, err
	}
	// behind tells whose answers step, a Run called title, waits for.
	behind := func(title string, step steps.Run) {
		next += title + " waits for run/" + run.WaitsForRun(step.Status) + ", which awaits an answer. "
		for _, asks := range step.Behind {
			next += "A person gives it in their own terminal: up1x approve " + asks + ". "
			why = append(why, s.why(ctx, asks)...)
		}
	}
	if len(r.Behind) > 0 {
		behind("The Run", r)
		rests = true
	}
	goes := cmp.Or(run.WaitsFor(r.Status), "goes on")
	if r.Status.Cancelling {
		goes = "is cancelled, and ends once the step that runs stopped and its finally steps, if any, ran"
	}
	for _, step := range open {
		title := steps.Title(step)
		if step.Status.Phase == kinds.PhaseAwaitingInput {
			next += "A person answers its step " + title + " in their own terminal: up1x approve " + step.Metadata.Name + ". "
			why = append(why, s.why(ctx, step.Metadata.Name)...)
		} else if len(step.Behind) > 0 {
			behind("Its step "+title, step)
		} else if w := run.WaitsFor(step.Status); w != "" {
			goes = "goes on, and its step " + title + " " + w
		}
	}
	if !rests {
		again += fmt.Sprintf(" and wait %d", maxWait)
	}
	again += "."
	if next != "" {
		return strings.TrimSpace(next) + cannot + again, why, rests, nil
	}
	return "The Run " + goes + "." + again, nil, false, nil
}
