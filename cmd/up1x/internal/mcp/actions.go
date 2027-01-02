package mcp

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/kinds"
)

// Arguments of the tool of an action besides the inputs of the action.
const (
	argTarget = "up1x_target"
	argDryRun = "up1x_dry_run"
)

// action is an action that has a tool.
type action struct {
	tool string
	kind api.KindInfo
	name string
}

// actions returns the actions that can be run of the kinds from Packages, in
// the order of their kinds, with the names of their tools.
func (s *server) actions(ctx context.Context) ([]action, error) {
	var d api.Discovery
	if err := s.Call(ctx, api.MethodDiscover, nil, &d); err != nil {
		return nil, err
	}
	if err := d.Installed(); err != nil {
		return nil, err
	}
	taken := map[string]int{}
	for _, t := range tools {
		taken[t.Name]++
	}
	var out []action
	for _, k := range d.Kinds {
		for _, name := range k.Actions {
			if k.Abstract || name == k.Lifecycle.Delete || name == k.Lifecycle.Adopt {
				continue
			}
			a := action{tool: strings.ToLower(k.Names.Kind) + "_" + name, kind: k, name: name}
			taken[a.tool]++
			out = append(out, a)
		}
	}
	// Two kinds may have the same name in different groups, and one may be
	// named as a tool of every workspace is; those tools have the group in
	// their names, where _ stands for its dots, as no group has one.
	for i, a := range out {
		if taken[a.tool] > 1 {
			group, _, _ := strings.Cut(a.kind.APIVersion, "/")
			out[i].tool = strings.ReplaceAll(group, ".", "_") + "_" + a.tool
		}
	}
	return out, nil
}

// actionTools returns the tools of the actions. A kind that the kernel cannot
// explain has none, so that the tools of the others stay.
func (s *server) actionTools(ctx context.Context) ([]tool, error) {
	all, err := s.actions(ctx)
	if err != nil {
		return nil, err
	}
	var out []tool
	var kind string
	var infos []api.ActionInfo
	for _, a := range all {
		if at := a.kind.APIVersion + "/" + a.kind.Names.Kind; at != kind {
			var e api.Explanation
			if err := s.Call(ctx, api.MethodExplain, api.ExplainParams{APIVersion: a.kind.APIVersion, Kind: a.kind.Names.Kind}, &e); err != nil && ctx.Err() != nil {
				return nil, err
			}
			kind, infos = at, e.Actions
		}
		if i := slices.IndexFunc(infos, func(info api.ActionInfo) bool { return info.Name == a.name }); i >= 0 {
			out = append(out, actionTool(a.tool, a.kind, infos[i]))
		}
	}
	return out, nil
}

// runAction answers the tool of the action a.
func (s *server) runAction(ctx context.Context, a action, args map[string]any) (any, error) {
	target, _ := args[argTarget].(string)
	dryRun, isBool := args[argDryRun].(bool)
	if target == "" || !isBool && args[argDryRun] != nil {
		return nil, invalid(argTarget + " is the name of the object, and " + argDryRun + " true or false")
	}
	in := maps.Clone(args)
	delete(in, argTarget)
	delete(in, argDryRun)
	return s.runOn(ctx, api.Ref{APIVersion: a.kind.APIVersion, Kind: a.kind.Names.Kind, Name: target}, a.name, in, dryRun)
}

// actionTool returns the tool name of the action a of the kind k. The
// description is made of what the Definition declares; what its author wrote
// freely follows as data.
func actionTool(name string, k api.KindInfo, a api.ActionInfo) tool {
	t := a.Traits.Complete()
	desc := fmt.Sprintf("Run the action %s on an object of the kind %s of %s. Traits at their heaviest: effect %s, %s, idempotent %t, privilege %s, runs programs %t. It does not wait for an approval.",
		a.Name, k.Names.Kind, k.APIVersion, t.Effect, t.Reversibility, *t.Idempotent, t.Privilege, *t.RunsPrograms)
	if a.Description != "" {
		desc += " " + packageText(a.Description)
	}
	schema, _ := markSchema(a.Inputs).(map[string]any)
	if schema == nil {
		schema = map[string]any{}
	}
	schema["type"] = "object"
	if a.InputsFrom != "" {
		desc += " Give each input that " + a.InputsFrom + " of the object declares, a JSON Schema, as an argument of this tool, beside " + argTarget + "."
	}
	props, _ := schema["properties"].(map[string]any)
	props = maps.Clone(props)
	if props == nil {
		props = map[string]any{}
	}
	props[argTarget] = text("The name of the " + k.Names.Kind + ".")
	props[argDryRun] = dryRunFlag
	schema["properties"] = props
	required, _ := schema["required"].([]any)
	schema["required"] = append([]any{argTarget}, required...)
	return tool{
		Name: name, Description: desc, InputSchema: schema,
		Annotations: map[string]any{
			"readOnlyHint":    t.Effect != kinds.EffectWrite,
			"destructiveHint": t.Effect == kinds.EffectWrite && t.Reversibility != kinds.Reversible,
			"idempotentHint":  *t.Idempotent,
		},
	}
}
