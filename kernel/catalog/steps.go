package catalog

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/similar"
)

// stepsAction checks the steps of the action i of the Composition k and compiles each
// into a call, those of finally last. It returns nil when a step runs an action of a
// kind that is elsewhere.
func (in *installer) stepsAction(k *Kind, c *Composition, i int, fail func(string, string, ...any)) *ComposedAction {
	a := &k.Spec.Actions[i]
	ptr := fmt.Sprintf("/spec/actions/%d", i)
	missing := len(in.missing)
	inputs := k.Inputs(a.Name)
	if a.Inputs == nil && a.InputsFrom == nil {
		inputs = noInputs()
	}
	ca := in.compileSteps(k, c, writtenSteps{
		action: a, all: kinds.PlaceSteps(a.Steps, a.Finally), outputs: a.Outputs, inputs: inputs,
		stepsAt: ptr + "/steps", finallyAt: ptr + "/finally", outputsAt: ptr + "/outputs",
	}, fail)
	if ca == nil {
		return nil
	}
	in.stepOutputs(k, a, ca.Outputs, ptr+"/outputs", fail)
	if len(in.missing) > missing {
		return nil
	}
	return ca
}

// writtenSteps are the steps of an action, those of finally last, and its outputs, with the
// JSON Pointers of where their lists are written.
type writtenSteps struct {
	action                        *kinds.Action
	all                           []kinds.PlacedStep
	outputs                       map[string]any
	inputs                        *schema.Schema
	stepsAt, finallyAt, outputsAt string
	// fromSpec tells that the spec of an object holds them: they name each target by its
	// kind and name, do not read self, and may ask.
	fromSpec bool
}

// compileSteps compiles the steps w of an action of k, or returns nil when their outputs do
// not compile.
func (in *installer) compileSteps(k *Kind, c *Composition, w writtenSteps, fail func(string, string, ...any)) *ComposedAction {
	ca := &ComposedAction{}
	given, taken := map[string]expr.Step{}, map[string]bool{}
	env := func(later ...string) *expr.Env {
		vars := []expr.Var{expr.Inputs(w.inputs), expr.Steps(maps.Clone(given), later...), expr.Project()}
		if !w.fromSpec {
			vars = append(vars, expr.SelfWithDir(k.Schema))
		}
		return expr.New(expr.Options{}, false, vars...)
	}
	a, all := w.action, w.all
	for j, s := range all {
		sptr := w.stepsAt + s.Pointer
		if s.Finally {
			sptr = w.finallyAt + s.Pointer
		}
		cc := in.step(k, c, s.Step, sptr, w.fromSpec, fail)
		cc.ID, cc.Finally, cc.Pointer = s.ID, s.Finally, sptr
		if cc.Finally && s.Ask != nil {
			fail(sptr+"/ask", "a step of finally asks nobody, as the others may have been cancelled; it is not supported yet")
		}
		if err := object.CheckName(cc.ID); err != nil {
			fail(sptr+"/name", "name of a step: %v", err)
		} else if taken[cc.ID] {
			fail(sptr+"/name", "two steps of action %s are named %s; one without a name is named after its place, such as step-2", a.Name, cc.ID)
		}
		taken[cc.ID] = true
		var later []string
		for _, other := range all[j:] {
			if _, ok := given[other.Name]; !ok && other.Name != "" {
				later = append(later, other.Name)
			}
		}
		out := cc.compile(env(later...), sptr, fail)
		cc.after(all[:j], s.Item, later, sptr, fail)
		if !w.fromSpec {
			// What the target is for that object tells otherwise, as it is rendered.
			cc.checkRetry(a, sptr, fail)
		}
		if s.Name != "" {
			given[s.Name] = out
		}
		ca.Calls = append(ca.Calls, cc)
	}
	besides(ca.Calls)
	outputs, err := expr.CompileValues(env(), orEmpty(w.outputs))
	if err != nil {
		valueProblems(err, w.outputsAt, fail)
		return nil
	}
	ca.Outputs = outputs
	return ca
}

// stepOutputs types the outputs of the action a of k by the templates outputs that give
// them, and with them the status.outputs of the objects that a converges. Those that the
// Definition types itself say what a may give.
func (in *installer) stepOutputs(k *Kind, a *kinds.Action, outputs *expr.Values, ptr string, fail func(string, string, ...any)) {
	converges := a.Name == k.Spec.Lifecycle.Converge
	var status *schema.Schema
	if converges {
		status = k.StatusOutputs
	}
	typed := outputs.Schema(status)
	// What the status marks is a secret for the steps that run the action too.
	props, _ := typed["properties"].(map[string]any)
	for name, p := range props {
		if m, ok := p.(map[string]any); ok && root(status).Property(name).Flag(KeywordSensitive) {
			m[KeywordSensitive] = true
		}
	}
	s, err := schema.Compile(typed)
	if err != nil {
		fail(ptr, "%v", err)
		return
	}
	k.info(a.Name).outputs = s
	switch {
	case !converges:
	case status == nil:
		k.StatusOutputs = s
	default:
		checkOutputs(status, s, outputs, ptr, fail)
	}
}

// checkOutputs checks the outputs that the templates vs at ptr give, as typed describes them,
// against status, the schema of the status.outputs that they become.
func checkOutputs(status, typed *schema.Schema, vs *expr.Values, ptr string, fail func(string, string, ...any)) {
	const what = "status.outputs"
	v, err := unread(status, vs)
	if err != nil {
		valueProblems(err, ptr, fail)
		return
	}
	ok := true
	checkKnown(status, v, vs, ptr, what, func(ptr, format string, args ...any) {
		ok = false
		fail(ptr, format, args...)
	})
	if ok {
		checkTypes(status.Root(), typed.Root(), ptr, what, fail)
	}
}

// step returns the call of the step s, written at ptr, of an action of k. Its target is
// not set when that is a problem, or of a kind that is elsewhere. With fromSpec, the spec of an
// object holds s.
func (in *installer) step(k *Kind, c *Composition, s *kinds.Step, ptr string, fromSpec bool, fail func(string, string, ...any)) *ComposedCall {
	cc := &ComposedCall{Action: s.Action, Step: s}
	if s.Target == "" || s.Action == "" {
		return cc // kinds.CheckSteps says so.
	}
	t, err := s.ParseTarget()
	switch {
	case fromSpec && (err != nil || t.Kind == ""):
		fail(ptr+"/target", "a target is written literally as <kind>/<name>, such as command/build, not %q", s.Target)
		return cc
	case fromSpec && expr.IsTemplate(s.Action):
		fail(ptr+"/action", "an action is written literally, without ${...}, not %q", s.Action)
		return cc
	case err != nil:
		fail(ptr+"/target", "%v", err)
		return cc
	case t.Child != "":
		if j := slices.IndexFunc(c.Children, func(ch *ChildTemplate) bool { return ch.ID == t.Child }); j >= 0 {
			cc.Child = c.Children[j]
			break
		}
		var ids []string
		for _, ch := range c.Children {
			ids = append(ids, ch.ID)
		}
		fail(ptr+"/target", "compose has no child %q%s", t.Child, choices(t.Child, ids))
		return cc
	case t.Field != "":
		cc.Slot = t.Field
		if err = in.fieldTarget(k, cc); err != nil && !in.elsewhere(err) {
			fail(ptr+"/target", "%v", err)
		}
	default:
		cc.TargetName = t.Name
		if cc.Target, err = in.c.Referred(t.Kind); err != nil && !in.elsewhere(err) {
			fail(ptr+"/target", "%v", err)
		}
	}
	if callee := cc.Callee(); callee != nil && callee.Action(s.Action) == nil {
		var names []string
		if callee.Spec != nil {
			for _, a := range callee.Spec.Actions {
				names = append(names, a.Name)
			}
		}
		fail(ptr+"/action", "%s has no action %q%s", callee.Name(), s.Action, choices(s.Action, names))
		cc.Child, cc.Target, cc.Interface = nil, nil, nil
	}
	return cc
}

// after sets After of the step cc, which is in the item item of its list and written at ptr
// after the steps earlier. later are the names of itself and of those after it.
func (cc *ComposedCall) after(earlier []kinds.PlacedStep, item int, later []string, ptr string, fail func(string, string, ...any)) {
	var names []string
	for _, e := range earlier {
		if e.Name != "" {
			names = append(names, e.Name)
		}
		before := cc.Step.Needs == nil && e.Finally == cc.Finally && e.Item == item-1
		if before || e.Name != "" && (slices.Contains(cc.Step.Needs, e.Name) || cc.reads("steps", e.Name)) {
			cc.After = append(cc.After, e.ID)
		}
	}
	for i, name := range cc.Step.Needs {
		at := fmt.Sprintf("%s/needs/%d", ptr, i)
		switch {
		case slices.Contains(names, name):
		case slices.Contains(later, name):
			fail(at, "the step %s is not written before this one, and a step waits only for those that are", name)
		default:
			fail(at, "no step is named %q%s", name, choices(name, names))
		}
	}
}

// besides sets Alongside of each of calls, whose After is set: those of its list that neither
// wait for it nor it for them, by way of others too.
func besides(calls []*ComposedCall) {
	above := map[string]map[string]bool{}
	for i, cc := range calls {
		up := map[string]bool{}
		for _, id := range cc.After {
			up[id] = true
			maps.Copy(up, above[id])
		}
		above[cc.ID] = up
		for _, other := range calls[:i] {
			if other.Finally == cc.Finally && !up[other.ID] {
				cc.Alongside = append(cc.Alongside, other.ID)
				other.Alongside = append(other.Alongside, cc.ID)
			}
		}
	}
}

// checkRetry refuses a retry of the step cc, written at ptr, of the action a, when what it
// runs is never idempotent. What only a Run tells is checked there.
func (cc *ComposedCall) checkRetry(a *kinds.Action, ptr string, fail func(string, string, ...any)) {
	callee := cc.Callee()
	if cc.Step.Retry == nil || callee == nil || !callee.traitsKnown(cc.Action, map[*kinds.Action]bool{}) {
		return
	}
	t := cc.leastTraits(map[*kinds.Action]bool{}).Filled(a.Traits.Complete())
	switch {
	case *t.Idempotent:
	case t.IdempotentAssumed:
		fail(ptr+"/retry", "nobody says that %s of %s is idempotent, and only such an action is retried; write idempotent: true in the traits of action %s if what the step does may run again", cc.Action, callee.Name(), a.Name)
	default:
		fail(ptr+"/retry", "%s of %s is not idempotent, and only such an action is retried", cc.Action, callee.Name())
	}
}

// fieldTarget sets the target of cc, whose Slot is a field of the spec of k: the kind of
// the object that the field refers to, or the Interface of the slot.
func (in *installer) fieldTarget(k *Kind, cc *ComposedCall) error {
	n := root(k.Schema).Property(cc.Slot)
	if !n.Known() || n.Never() {
		return fmt.Errorf("the spec has no field %q%s", cc.Slot, choices(cc.Slot, root(k.Schema).Properties()))
	}
	d, isSlot := slotOf(n)
	if d.many {
		return fmt.Errorf("slot %s holds many objects, and a step runs an action of one; a step for each is not supported yet", cc.Slot)
	}
	var err error
	if isSlot {
		cc.Interface, err = in.c.Interface(d.iface)
		return err
	}
	for _, v := range n.Keyword(KeywordRef) {
		m, _ := v.(map[string]any)
		if kind, ok := m["kind"].(string); ok {
			cc.Target, err = in.c.Kind(kind)
			return err
		}
	}
	return fmt.Errorf("field %s refers to no object; a target has x-up1x-ref: {kind: <group>/<Kind>} or {interface: <group>/v<N>}", cc.Slot)
}

// choices returns what an error about name, which is none of names, ends with: the one
// that was likely meant, or all of them.
func choices(name string, names []string) string {
	if len(names) == 0 {
		return ""
	}
	return cmp.Or(similar.Suggest(name, names), "; there is "+strings.Join(names, ", "))
}

// compile compiles the expressions of the step that cc calls, written at ptr, over env and
// checks them against the action. It returns what later steps read of the step.
func (cc *ComposedCall) compile(env *expr.Env, ptr string, fail func(string, string, ...any)) expr.Step {
	s := cc.Step
	if when, ok := s.When.(string); ok {
		p, err := env.Compile(when)
		switch {
		case err != nil && expr.IsTemplate(when):
			fail(ptr+"/when", "when is an expression, written without ${...}")
		case err != nil:
			fail(ptr+"/when", "when: %v", err)
		case !p.ReturnsBool():
			fail(ptr+"/when", "when gives %s, not a bool", p.OutputType())
		default:
			cc.When = p
		}
	}
	if s.Ask != nil {
		with, err := expr.CompileValues(env, map[string]any{"prompt": s.Ask.Prompt})
		if err != nil {
			valueProblems(err, ptr+"/ask", fail)
		} else if v, err := unread(PromptSchema(), with); err != nil {
			valueProblems(err, ptr+"/ask", fail)
		} else {
			checkKnown(PromptSchema(), v, with, ptr+"/ask", "the question", fail)
		}
		cc.With = with
		return expr.Step{Outputs: answerSchema()}
	}
	with, err := expr.CompileValues(env, orEmpty(s.With))
	if err != nil {
		valueProblems(err, ptr+"/with", fail)
	}
	cc.With = with
	callee := cc.Callee()
	if callee == nil {
		return expr.Step{}
	}
	if with != nil {
		cc.checkInputs(cc.withAt(ptr), fail)
	}
	// What fills a slot tells how long its action may take.
	if s.Timeout != "" && cc.Interface == nil {
		// Its form is checked with the manifest.
		if d, err := kinds.ParseDuration(s.Timeout); err == nil {
			if err := callee.CheckTimeout(s.Action, d.Milliseconds()); err != nil {
				fail(ptr+"/timeout", "%v", err)
			}
		}
	}
	out := expr.Step{Outputs: callee.Outputs(s.Action), Typed: map[string]*schema.Schema{}, Lacks: map[string]string{}}
	for output, input := range callee.TypedOutputs(s.Action) {
		v, ok := s.With[input]
		if !ok {
			out.Lacks[output] = fmt.Sprintf("the step gives %s once its with says of which type it is, such as %s: string", output, input)
			continue
		}
		out.Typed[output] = nil
		if hasTemplate(v) {
			continue
		}
		if out.Typed[output], err = OutputType(v); err != nil {
			fail(ptr+"/with/"+escapeToken(input), "%s is not the type of output %s, the name of a JSON type or a JSON Schema: %v", input, output, err)
		}
	}
	return out
}

// OutputType compiles v, the type that a caller writes in an input for an output that
// KeywordTypeFrom marks: the name of a JSON type, or a JSON Schema.
func OutputType(v any) (*schema.Schema, error) {
	if name, ok := v.(string); ok {
		v = map[string]any{"type": name}
	}
	return schema.Compile(v)
}

// answerSchema describes the outputs of a step that asks.
var answerSchema = sync.OnceValue(func() *schema.Schema { return mustCompile("value") })

// PromptSchema describes the With of a step that asks.
var PromptSchema = sync.OnceValue(func() *schema.Schema { return mustCompile("prompt") })

// noInputs describes the inputs of an action that takes none.
var noInputs = sync.OnceValue(func() *schema.Schema { return mustCompile() })

// mustCompile returns the schema of an object whose members, names alone, are text.
func mustCompile(names ...string) *schema.Schema {
	props := map[string]any{}
	for _, name := range names {
		props[name] = map[string]any{"type": "string"}
	}
	s, err := schema.Compile(map[string]any{"type": "object", "properties": props, "additionalProperties": false})
	if err != nil {
		panic(err)
	}
	return s
}

// hasTemplate reports whether a string inside v is a template.
func hasTemplate(v any) bool {
	found := false
	walk(schema.Node{}, v, "", func(_ schema.Node, v any, _ string) bool {
		s, _ := v.(string)
		found = found || expr.IsTemplate(s)
		return !found
	})
	return found
}

func orEmpty(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}
