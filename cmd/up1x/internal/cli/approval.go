package cli

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/up1x/up1x/cmd/up1x/internal/why"
	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/kinds"
	kernelrun "github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/value"
)

// showApproval writes, once, what the approvals of the Run named name are about,
// which is the same for each of them, such as in.
func (s *session) showApproval(ctx context.Context, name string, in inputObject) error {
	if s.shown[name] {
		return nil
	}
	s.shown[name] = true
	var r runObject
	if err := s.call(ctx, api.MethodGet, api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: name}, &r); err != nil {
		return err
	}
	printApproval(tableLine(s), name, r, in.Spec.Plan)
	return nil
}

// printApproval writes with line what an approval of the Run r, named name, is about:
// who asks for which action, why it is asked for, what will run, with which inputs, and its effective
// traits. plan is the plan of the plugin or the summary of intent. UIDs and digests,
// which tell a person nothing, are left out.
func printApproval(line lineFunc, name string, r runObject, plan map[string]any) {
	line("%s: %s of %s/%s, asked by %s", shortID(name), r.Spec.Action, r.Spec.Target.Kind, r.Spec.Target.Name, r.Spec.Principal)
	for _, l := range why.Lines(plan) {
		line("  why: %s", l)
	}
	if spec := plan["spec"]; spec != nil {
		printValue(line, "  ", "spec:", spec)
		if plan["specCut"] == true {
			line("    %s", msg(msgSpecCut, strings.ToLower(r.Spec.Target.Kind)+"/"+r.Spec.Target.Name))
		}
	}
	nodes, _ := plan["nodes"].([]any)
	for _, n := range nodes {
		n, _ := n.(map[string]any)
		if n["name"] == "." || n["policies"] == nil {
			continue
		}
		line("  %v of %v:", n["action"], n["target"])
		if n["spec"] != nil {
			printValue(line, "    ", "spec:", n["spec"])
		}
		if kind, name, ok := strings.Cut(fmt.Sprint(n["target"]), "/"); ok && n["specCut"] == true {
			line("      %s, once it is there", msg(msgSpecCut, strings.ToLower(kind)+"/"+name))
		}
		if n["inputs"] != nil {
			printValue(line, "    ", "inputs:", n["inputs"])
		}
		if n["inputsCut"] == true {
			line("      %s", msg(msgInputsCut))
		}
		var t kinds.Traits
		if err := value.UnmarshalValue(n["traits"], &t); err == nil {
			line("    traits: %s", traitsText(t, false))
		}
	}
	if dir := r.Spec.CallerDir; dir != "" {
		line("  runs from: %s", jsonText(dir))
	}
	// What is left is the plan of the plugin.
	for _, k := range slices.Sorted(maps.Keys(plan)) {
		if !slices.Contains([]string{"target", "action", "spec", "nodes", "inputs", "traits", "refs", "note", kernelrun.PlanWhy, "planRef", "blobs", "specCut", "inputsCut", "callerDir"}, k) {
			printValue(line, "  ", k+":", plan[k])
		}
	}
	if len(r.Spec.Inputs) > 0 {
		printValue(line, "  ", "inputs:", r.Spec.Inputs)
	}
	line("  traits: %s", traitsText(r.Status.Traits, false))
	if note, _ := plan["note"].(string); note != "" {
		line("  note: %s", note)
	}
}

// printValue writes v after label with line: each field on a line of its
// own, and a text of many lines as it is, behind a bar, so that no line of it passes
// for a field.
func printValue(line lineFunc, indent, label string, v any) {
	attrs, unknown := expr.Unknown(v)
	switch val := v.(type) {
	case string:
		if !strings.Contains(val, "\n") {
			break
		}
		line("%s%s", indent, label)
		for l := range strings.Lines(val) {
			line("%s  | %s", indent, strings.TrimSuffix(l, "\n"))
		}
		return
	case map[string]any:
		if unknown {
			line("%s%s known only once the Run is under way, from %s", indent, label, strings.Join(attrs, ", "))
			return
		}
		if len(val) == 0 {
			break
		}
		line("%s%s", indent, label)
		for _, k := range slices.Sorted(maps.Keys(val)) {
			printValue(line, indent+"  ", k+":", val[k])
		}
		return
	case []any:
		if !slices.ContainsFunc(val, needsLines) {
			break
		}
		line("%s%s", indent, label)
		for _, e := range val {
			printValue(line, indent+"  ", "-", e)
		}
		return
	}
	line("%s%s %s", indent, label, jsonText(v))
}

// needsLines reports whether printValue writes v, an element of an array, on more than
// one line.
func needsLines(v any) bool {
	switch v := v.(type) {
	case string:
		return strings.Contains(v, "\n")
	case map[string]any, []any:
		return true
	}
	return false
}
