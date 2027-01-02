// Package why writes, for a person, why a Run asks for an approval.
package why

import (
	"strings"

	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/policy"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/value"
)

// Lines returns a line for each cause that plan, the plan of an approval, holds. One that
// a newer kernel wrote and that is not known here is there as it is, as JSON. The names in them come from
// objects, so whoever prints them makes them printable.
func Lines(plan map[string]any) []string {
	causes, ok := plan[run.PlanWhy].([]any)
	if !ok && plan[run.PlanWhy] != nil {
		causes = []any{plan[run.PlanWhy]}
	}
	var out []string
	for _, v := range causes {
		var c policy.Cause
		text := ""
		if err := value.UnmarshalValue(v, &c); err == nil {
			text = Text(c)
		}
		if text == "" {
			b, err := jcs.Marshal(v)
			if err != nil {
				b = []byte(err.Error())
			}
			text = string(b)
		}
		out = append(out, text)
	}
	return out
}

// Text returns c in words, after its target when it has one, or nothing for one that is not
// known here.
func Text(c policy.Cause) string {
	text := cause(c)
	if text != "" && c.Target != "" {
		text = c.Target + ": " + text
	}
	return text
}

// cause returns c in words, without its target.
func cause(c policy.Cause) string {
	switch c.ID {
	case policy.PromptIrreversible:
		if c.Assumed {
			return "nothing says that it can be undone"
		}
		return "it cannot be undone"
	case policy.PromptRoot:
		return "it runs as root"
	case policy.PromptProgram:
		return "it runs a program that comes from " + agents(c.Agents)
	case policy.PromptInputs:
		return agents(c.Agents) + " chose its inputs"
	case policy.PromptAgent:
		return agents(c.Agents) + " asks for it"
	case policy.CauseWriter:
		return agents(c.Agents) + " wrote its spec last"
	case policy.CausePolicy:
		text := "the Policy " + c.Policy + " asks first"
		if c.Message != "" {
			text += ": " + c.Message
		}
		return text
	case policy.CauseAllow:
		var by []string
		for _, w := range c.Contributions {
			if w.Field != "" && w.FieldManager == "" {
				// An Overlay gave it, which another one tells.
				continue
			}
			by = append(by, written(w))
		}
		if by == nil {
			by = []string{"something of it was written through the API"}
		}
		return "the Policy " + c.Policy + ", which would allow it, does not count: " + strings.Join(by, ", and ")
	}
	return ""
}

// agents names those of names, which may be of an agent that the store does not tell.
func agents(names []string) string {
	out := make([]string, len(names))
	for i, n := range names {
		if out[i] = n; n == policy.UnknownAgent {
			out[i] = "an agent"
		}
	}
	return strings.Join(out, " and ")
}

// written says how a write through the API shaped an object.
func written(c render.Contribution) string {
	switch {
	case c.DeclaredBy != "":
		return "the object was written through " + c.DeclaredBy
	case c.Field != "":
		return "its field " + c.Field + " was written through " + c.FieldManager
	case c.Overlay != "":
		return "the Overlay " + c.Overlay + ", written through the API, patches it"
	case c.Ref != nil && c.Via != nil:
		return "it refers to " + c.Ref.Kind + "/" + c.Ref.Name + ", and there " + written(*c.Via)
	case c.Ref != nil:
		return "it refers to " + c.Ref.Kind + "/" + c.Ref.Name + ", which was written through the API"
	}
	return "something of it was written through the API"
}
