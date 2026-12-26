package check

import (
	"fmt"
	"strings"

	"github.com/up1x/up1x/kernel/yamlval"
)

// Codes of the checks of the files and the store.
const (
	NestedWorkspace  = "NestedWorkspace"
	UnquotedBoolean  = "UnquotedBoolean"
	LayerDropsLabels = "LayerDropsLabels"
	WaitsForDeletion = "WaitsForDeletion"
	OnlyInStore      = "OnlyInStore"
	NeedsRuntime     = "PolicyNeedsRuntimeValue"
	MissingReference = "MissingReference"
)

// files checks the files as such, and how they and the store differ.
func (c *checker) files() {
	for _, entry := range c.w.Nested {
		c.warn(yamlval.Position{File: entry}, NestedWorkspace, "",
			"this folder is a workspace of its own, so include patterns of the outer workspace never read it",
			"apply it on its own, or move its objects into files that include matches")
	}
	for _, w := range c.w.Words {
		c.warn(w.Pos, UnquotedBoolean, "",
			fmt.Sprintf("%s without quotes is the string %q here, but a boolean in tools that follow YAML 1.1", w.Text, w.Text),
			fmt.Sprintf("write %q, or true or false", w.Text))
	}
	active := "no layer is active now"
	if c.w.From != "" {
		active = c.w.From + " is active now"
	}
	for _, l := range c.w.Lost {
		with := "without a layer"
		if c.w.To != "" {
			with = "with the layer " + c.w.To
		}
		var what []string
		if len(l.Labels) > 0 {
			what = append(what, "loses the labels "+strings.Join(l.Labels, ", "))
		}
		if len(l.Policies) > 0 {
			what = append(what, "is no longer matched by the Policies "+strings.Join(l.Policies, ", "))
		}
		c.warn(l.Object.at(""), LayerDropsLabels, l.Object.name(),
			fmt.Sprintf("%s, %s %s", with, l.Object.name(), strings.Join(what, " and ")), "choose the layer that you apply with --layer; "+active)
	}
	for _, u := range c.w.Unjudged {
		c.warn(u.Object.at(""), NeedsRuntime, u.Object.name(),
			fmt.Sprintf("the Policy %s cannot judge %s of %s when %s starts: it depends on a value that is known only once the Run is under way, so the Run fails", u.Policy, u.Node, u.Object.name(), u.Action),
			"let the Policy read only values that are known before, or use a Workflow, which judges each step as it comes")
	}
	for _, m := range c.w.Missing {
		name := m.Kind + "/" + m.Name
		suggestion := "declare it in a file, or correct the name"
		if m.Like != "" {
			suggestion = "did you mean " + m.Kind + "/" + m.Like + "?"
		}
		c.warn(m.Position, MissingReference, m.Object.name(), m.Object.name()+" refers to "+name+", which does not exist", suggestion)
	}
	for _, obj := range c.w.OnlyInStore {
		name := describe(obj)
		c.warn(yamlval.Position{}, OnlyInStore, name, name+" is only in the store: no file of the workspace declares it",
			fmt.Sprintf("copy it into a file with up1x get %s/%s -o yaml", strings.ToLower(obj.Kind), obj.Metadata.Name))
	}
}
