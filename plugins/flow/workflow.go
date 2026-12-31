package flow

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"cel.dev/cel-go/cel"

	"github.com/up1x/up1x/sdk"
)

// kindWorkflow is the kind whose objects run steps on other objects.
const kindWorkflow = "Workflow"

// maxStepTimeout is the longest timeout of a step, the most run/create
// takes.
const maxStepTimeout = 168 * time.Hour

// Types of the question of a step with ask.
const (
	askText   = "text"
	askChoice = "choice"
)

// workflow is the spec of a Workflow, with its expressions compiled.
type workflow struct {
	// steps are the steps in an order in which each comes after those it
	// depends on, and the order they are written in otherwise.
	steps   []*step
	outputs map[string]any
}

// step is one step of a Workflow.
type step struct {
	name            string
	ptr             string // the JSON Pointer of the step in the object
	target, action  string
	with            any         // the inputs, each template string as a tmpl
	when            cel.Program // nil: it runs, unless skip
	skip            bool        // when: false
	retries         int
	backoff         time.Duration
	timeout         time.Duration
	continueOnError bool
	ask             *ask
	deps            []string
}

// ask is the question of a step that asks a person.
type ask struct {
	typ     string
	prompt  any // a string, or a tmpl
	options []string
}

// compile compiles the spec of the Workflow o, and returns what is wrong
// with it.
func compile(o sdk.Object) (*workflow, []sdk.Problem) {
	env, err := newEnv()
	if err != nil {
		return nil, []sdk.Problem{{Field: "/spec", Message: err.Error()}}
	}
	c := &compiler{env: env}
	spec := o.Spec
	if spec["onFailure"] == "compensate" {
		c.add("/spec/onFailure", "compensate is not supported yet; write stop")
	}
	wf := &workflow{}
	var written []*step
	byName := map[string]*step{}
	var before []string // the names of the steps of the item before
	items, _ := spec["steps"].([]any)
	for i, it := range items {
		m, _ := it.(map[string]any)
		ptr := "/spec/steps/" + strconv.Itoa(i)
		group := []map[string]any{m}
		ptrs := []string{ptr}
		if par, ok := m["parallel"].([]any); ok {
			group, ptrs = nil, nil
			for j, p := range par {
				pm, _ := p.(map[string]any)
				group = append(group, pm)
				ptrs = append(ptrs, ptr+"/parallel/"+strconv.Itoa(j))
			}
		}
		var names []string
		for j, sm := range group {
			s := c.step(sm, ptrs[j], before, o.Name())
			if byName[s.name] != nil {
				c.add(ptrs[j]+"/name", "two steps are named %s", s.name)
			}
			byName[s.name] = s
			written = append(written, s)
			names = append(names, s.name)
		}
		before = names
	}
	outputs, _ := spec["outputs"].(map[string]any)
	refs := map[string]bool{}
	wf.outputs, _ = c.value(outputs, "/spec/outputs", refs).(map[string]any)
	for name := range refs {
		if byName[name] == nil {
			c.add("/spec/outputs", "no step is named %s", name)
		}
	}
	for _, s := range written {
		for _, d := range s.deps {
			if byName[d] == nil {
				c.add(s.ptr, "step %s reads or needs step %s, which there is not", s.name, d)
			}
		}
	}
	if len(c.problems) == 0 {
		var cycle []string
		wf.steps, cycle = order(written)
		if cycle != nil {
			c.add("/spec/steps", "the steps %s depend on each other in a cycle", strings.Join(cycle, ", "))
		}
	}
	ps := make([]sdk.Problem, len(c.problems))
	for i, p := range c.problems {
		ps[i] = sdk.Problem{Field: p.field, Message: p.msg}
	}
	return wf, ps
}

// step compiles the step m at ptr, written after the steps named before,
// of the Workflow named self.
func (c *compiler) step(m map[string]any, ptr string, before []string, self string) *step {
	s := &step{ptr: ptr}
	s.name, _ = m["name"].(string)
	s.target, _ = m["target"].(string)
	s.action, _ = m["action"].(string)
	s.continueOnError, _ = m["continueOnError"].(bool)
	refs := map[string]bool{}
	_, hasAsk := m["ask"]
	switch {
	case hasAsk && (s.target != "" || s.action != ""):
		c.add(ptr, "step %s asks or runs an action, not both", s.name)
	case hasAsk:
		s.ask = c.ask(m["ask"], ptr+"/ask", refs)
	case s.target == "" || s.action == "":
		c.add(ptr, "step %s runs an action on a target, or asks with ask", s.name)
	default:
		c.literal(s.target, ptr+"/target")
		c.literal(s.action, ptr+"/action")
		if kind, name, ok := strings.Cut(s.target, "/"); !ok || kind == "" || name == "" || strings.Contains(name, "/") {
			c.add(ptr+"/target", "a target is written <kind>/<name>, such as command/build, not %q", s.target)
		} else if kind == "workflow" && name == self {
			c.add(ptr+"/target", "a Workflow never runs itself")
		}
	}
	if _, ok := m["forEach"]; ok {
		c.add(ptr+"/forEach", "forEach is not supported yet")
	}
	s.with = c.value(m["with"], ptr+"/with", refs)
	switch w := m["when"].(type) {
	case bool:
		s.skip = !w
	case string:
		s.when = c.expr(w, ptr+"/when", refs)
	}
	if r, ok := m["retry"].(map[string]any); ok {
		if s.ask != nil {
			c.add(ptr+"/retry", "a step that asks is not retried")
		}
		s.retries = number(r["max"])
		if b, ok := r["backoff"]; ok {
			s.backoff = c.duration(b, ptr+"/retry/backoff")
		}
	}
	if t, ok := m["timeout"]; ok {
		s.timeout = c.duration(t, ptr+"/timeout")
		if s.timeout%time.Millisecond != 0 || s.timeout > maxStepTimeout {
			c.add(ptr+"/timeout", "a timeout is whole milliseconds, at most %s", maxStepTimeout)
		}
	}
	if needs, ok := m["needs"].([]any); ok {
		before = nil
		for _, n := range needs {
			name, _ := n.(string)
			before = append(before, name)
		}
	}
	for _, d := range before {
		refs[d] = true
	}
	if refs[s.name] {
		c.add(ptr, "step %s depends on itself", s.name)
	}
	for d := range refs {
		s.deps = append(s.deps, d)
	}
	slices.Sort(s.deps)
	return s
}

// ask compiles the question v of a step at ptr.
func (c *compiler) ask(v any, ptr string, refs map[string]bool) *ask {
	m, _ := v.(map[string]any)
	a := &ask{}
	a.typ, _ = m["type"].(string)
	switch a.typ {
	case askText, askChoice:
	case "approval":
		c.add(ptr+"/type", "an approval is never asked with ask: write a Policy that requires it of the step, with via: orchestrator")
	default:
		c.add(ptr+"/type", "ask is of type text or choice, not %q", a.typ)
	}
	for _, o := range asSlice(m["options"]) {
		s, _ := o.(string)
		a.options = append(a.options, s)
	}
	if a.typ == askChoice && len(a.options) == 0 {
		c.add(ptr+"/options", "a choice lists its options")
	}
	if a.typ == askText && len(a.options) > 0 {
		c.add(ptr+"/options", "only a choice has options")
	}
	a.prompt = c.value(m["prompt"], ptr+"/prompt", refs)
	return a
}

// literal adds a problem at field when s holds an expression: what a step
// runs is known before the Workflow runs.
func (c *compiler) literal(s, field string) {
	if strings.Contains(s, "${") {
		c.add(field, "%q is written literally, without ${...}", s)
	}
}

// duration reads v as a duration greater than zero.
func (c *compiler) duration(v any, field string) time.Duration {
	s, _ := v.(string)
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		c.add(field, "%q is not a duration such as 30s or 10m", s)
		return 0
	}
	return d
}

// order returns steps in an order in which each comes after the steps it
// depends on, keeping the written order where it can, or the steps that
// depend on each other in a cycle.
func order(steps []*step) ([]*step, []string) {
	placed := map[string]bool{}
	waits := func(d string) bool { return !placed[d] }
	var out []*step
	for len(out) < len(steps) {
		progress := false
		for _, s := range steps {
			if placed[s.name] || slices.ContainsFunc(s.deps, waits) {
				continue
			}
			placed[s.name] = true
			out = append(out, s)
			progress = true
			break
		}
		if !progress {
			var cycle []string
			for _, s := range steps {
				if !placed[s.name] {
					cycle = append(cycle, s.name)
				}
			}
			return nil, cycle
		}
	}
	return out, nil
}

// calls names the actions the Workflow o may run, one per step that runs an
// action, for the kernel to judge before it runs.
func calls(o sdk.Object) []sdk.StaticCall {
	wf, ps := compile(o)
	if len(ps) > 0 {
		return nil
	}
	var out []sdk.StaticCall
	for _, s := range wf.steps {
		if s.ask == nil {
			out = append(out, sdk.StaticCall{Target: s.target, Action: s.action, Retry: s.retries > 0, TimeoutMs: s.timeout.Milliseconds(), Field: s.ptr})
		}
	}
	return out
}

func number(v any) int {
	switch x := v.(type) {
	case interface{ Int64() (int64, error) }:
		n, _ := x.Int64()
		return int(n)
	case float64:
		return int(x)
	}
	return 0
}

func asSlice(v any) []any { s, _ := v.([]any); return s }
