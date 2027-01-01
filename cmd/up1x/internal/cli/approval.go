package cli

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/up1x/up1x/cmd/up1x/internal/steps"
	"github.com/up1x/up1x/cmd/up1x/internal/why"
	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/ids"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/render"
	kernelrun "github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/sudoers"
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

// askApproval shows what the approval in of the Run named name is about and asks for it. It
// returns approve, reject, or errLater, whichever command asks.
func (s *session) askApproval(ctx context.Context, name string, in inputObject) (string, error) {
	if err := s.showApproval(ctx, name, in); err != nil {
		return "", err
	}
	return s.askFor(ctx, msg(msgApproveQuestion, shortID(name)), func(line string) (string, bool) {
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "y", "yes":
			return kinds.AnswerApprove, true
		case "n", "no":
			return kinds.AnswerReject, true
		}
		return "", false
	})
}

// leave keeps the command from asking for the answers to pending, which the person left for
// later.
func (s *session) leave(pending []inputObject) {
	if s.postponed == nil {
		s.postponed = map[string]bool{}
	}
	for _, in := range pending {
		s.postponed[in.Spec.RunRef] = true
		s.asked[in.Metadata.Name] = true
	}
}

// rejects reports whether the answer p rejects the Input in, which denies its Run.
func rejects(in inputObject, p api.AnswerParams) bool {
	return p.Reject || in.Spec.Type == kinds.InputApproval && p.Value == kinds.AnswerReject
}

// tellRejected tells what follows from the rejection of the Input in of the Run named name,
// where the end of that Run does not show it, and how to go on. What the caller may not read
// is left out.
func (s *session) tellRejected(ctx context.Context, name string, in inputObject) {
	r, err := s.run(ctx, name)
	if err != nil {
		return
	}
	if t := r.Spec.Target; r.Spec.ParentRun == "" && r.Metadata.Labels[kernelrun.LabelLifecycle] == render.LifecycleDelete &&
		r.Spec.CausedBy != nil && r.Spec.CausedBy.Apply != nil {
		say(s.env.Stdout, "%s\n", msg(msgPruneStays, sudoers.Printable(t.Kind+"/"+t.Name)))
		return
	}
	// A step is run again with the whole that it is of.
	top, err := s.topOf(ctx, r)
	if err != nil {
		return
	}
	switch id := ids.Short(top.Metadata.Name, nil); {
	case !steps.Has(top):
	case top.Metadata.Name != name:
		say(s.env.Stdout, "%s\n", msg(msgStepRejected, titleOf(top), id))
	case requested(in):
		say(s.env.Stdout, "%s\n", msg(msgAskRejected, id))
	}
}

// printApproval writes with line what an approval of the Run r, named name, is about:
// who asks for which action, why it is asked for, what will run, with which inputs, and its effective
// traits. plan is the plan of the plugin or the summary of intent. UIDs and digests,
// which tell a person nothing, are left out.
func printApproval(line lineFunc, name string, r runObject, plan map[string]any) {
	step := ""
	if n := r.Metadata.Labels[kernelrun.LabelStep]; n != "" {
		step = n + ": "
	}
	line("%s: %s%s of %s/%s, asked by %s", shortID(name), step, r.Spec.Action, r.Spec.Target.Kind, r.Spec.Target.Name, r.Spec.Principal)
	for _, l := range why.Lines(plan) {
		line("  why: %s", l)
	}
	if spec := plan["spec"]; !isEmpty(spec) {
		printValue(line, "  ", "spec:", spec)
		if plan["specCut"] == true {
			line("    %s", msg(msgSpecCut, strings.ToLower(r.Spec.Target.Kind)+"/"+r.Spec.Target.Name))
		}
	}
	nodes, _ := plan["nodes"].([]any)
	for _, n := range nodes {
		n, _ := n.(map[string]any)
		if n["name"] == "." || n["policies"] == nil && n["step"] == nil {
			continue
		}
		line("  %s%v of %v:", stepHead(n), n["action"], n["target"])
		printTurn(line, n)
		if !isEmpty(n["spec"]) {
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

// printTurn writes with line when the step of the node n runs, if it is one: on which
// condition, beside which others, and how often again.
func printTurn(line lineFunc, n map[string]any) {
	if when, _ := n["when"].(string); when != "" {
		printValue(line, "    ", "when:", when)
	}
	if others, _ := n["alongside"].([]any); len(others) > 0 {
		printValue(line, "    ", "may run at the same time as:", others)
	}
	if n["retries"] != nil {
		line("    when it fails, it runs again, %v times at most", n["retries"])
	}
}

// stepHead returns what the line of the node n begins with when that is a step: its path, and
// whether it runs once the others ended.
func stepHead(n map[string]any) string {
	switch {
	case n["step"] == nil:
		return ""
	case n["finally"] == true:
		return fmt.Sprintf("finally %v: ", n["name"])
	}
	return fmt.Sprintf("step %v: ", n["name"])
}

// isEmpty reports whether v is no value, or a map of nothing.
func isEmpty(v any) bool {
	m, isMap := v.(map[string]any)
	return v == nil || isMap && len(m) == 0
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
