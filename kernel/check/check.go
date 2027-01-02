// Package check finds what is valid in the files of a workspace but likely
// not what their author wants: a Policy that lets more run than it seems
// to, a program that stops with the kernel, an object that no file declares.
// It works on what an apply would store and changes nothing. spec/check.md
// lists what it finds.
package check

import (
	"cmp"
	"slices"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/policy"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/yamlval"
)

// Level says what a Finding asks for.
type Level string

// Levels of a Finding.
const (
	// LevelError is a problem that has to be solved.
	LevelError Level = "error"
	// LevelWarning is something to look at.
	LevelWarning Level = "warning"
)

// Finding is one thing that a check found.
type Finding struct {
	Level Level `json:"level"`
	// Code names the check, such as ProcessBackend.
	Code    string `json:"code"`
	Message string `json:"message"`
	// Suggestion says what to do instead.
	Suggestion string `json:"suggestion,omitzero"`
	// File, Line and Column are where the finding is written. They are zero
	// for one about an object that no file of the workspace declares.
	File   string `json:"file,omitzero"`
	Line   int    `json:"line,omitzero"`
	Column int    `json:"column,omitzero"`
	// Object is the object the finding is about, as <Kind>/<name>.
	Object string `json:"object,omitzero"`
	// Related are other objects that it holds for too, sorted, which have no finding of
	// their own for it: with StopsWithKernel, those that refer to the object, such as the
	// Triggers of a Source, and the outermost Composition of any of these that is a child.
	Related []string `json:"related,omitzero"`
}

// At returns f with the position pos.
func (f Finding) At(pos yamlval.Position) Finding {
	f.File, f.Line, f.Column = pos.File, pos.Line, pos.Column
	return f
}

// Object is an object that the checks look at.
type Object struct {
	Object object.Object
	// Kind is its kind, or nil when it is not installed.
	Kind *catalog.Kind
	// Result is its rendering, or nil for one that does not render, whose
	// declared spec the checks then read.
	Result *render.Result
	// Owners are the field managers that own its parts.
	Owners store.Owners
	// Position returns where the value at a JSON Pointer within it is
	// written, or is nil when no file of the workspace declares it.
	Position func(ptr string) yamlval.Position
}

// at returns where the value at ptr within o is written.
func (o *Object) at(ptr string) yamlval.Position {
	if o.Position == nil {
		return yamlval.Position{}
	}
	return o.Position(ptr)
}

func (o *Object) name() string { return describe(o.Object) }

func describe(obj object.Object) string { return obj.Kind + "/" + obj.Metadata.Name }

// Lost is what an object loses with a change of the active layer.
type Lost struct {
	Object Object
	// Labels are the labels it loses, and Policies those that no longer
	// select it.
	Labels, Policies []string
}

// Unjudged is a node of the tree of a Composition that a Policy cannot
// judge before the Run starts.
type Unjudged struct {
	Object Object
	run.Unjudged
}

// Missing is an object that another one refers to, or calls, and that no file
// declares and the store does not have.
type Missing struct {
	// Object is the one that refers to it, and Position where that is written.
	Object   Object
	Position yamlval.Position
	Kind     string
	Name     string
	// Like is the name of the object of the kind that is likely meant, or empty.
	Like string
}

// Workspace is what the checks read of a workspace, as an apply of its
// files would leave it.
type Workspace struct {
	Catalog  *catalog.Catalog
	Policies *policy.Set
	// Owner is the name of the owner in local mode.
	Owner string
	// Serve reports a server, which judges the Roles and counts from, quorum
	// and selfApprove in full.
	Serve bool
	// Objects are the objects of the store but for those that the kernel
	// writes and the children of Compositions.
	Objects []Object
	// OnlyInStore are the objects that no file declares, among Objects or
	// not.
	OnlyInStore []object.Object
	// AlwaysOn reports a kernel that runs also when no command needs it: that of a server
	// or of a kernel service.
	AlwaysOn bool
	// Asks returns why a Run that nobody asked for at a terminal waits for an approval, and
	// whether it is denied. Neither is so when it runs at once, or when that cannot be told.
	// Nil tells nothing.
	Asks func(run.Unattended) (causes []policy.Cause, denied bool)
	// Nested are the entry files of the workspaces in its folders.
	Nested []string
	// Words are the plain words of its files that YAML 1.1 reads as
	// booleans.
	Words []yamlval.Word
	// From and To name the active layer and the one that the apply makes
	// active, empty for none, and Lost what the objects lose with it.
	From, To string
	Lost     []Lost
	// Unjudged are the nodes that no Policy can judge before the Run.
	Unjudged []Unjudged
	// Missing is what the objects refer to that does not exist.
	Missing []Missing
	// Rules check the objects of kinds that Packages bring.
	Rules []Rule
	// Expr are the options of expressions.
	Expr expr.Options
}

// Run returns what the checks find in w, sorted.
func Run(w *Workspace) []Finding {
	c := &checker{w: w, stopWith: map[string][]string{}}
	c.policies()
	c.data()
	c.steps()
	c.lightTraits()
	for i := range w.Objects {
		c.object(&w.Objects[i])
	}
	c.files()
	for i := range c.found {
		if f := &c.found[i]; f.Code == StopsWithKernel {
			f.Related = slices.Compact(slices.Sorted(slices.Values(c.stopWith[f.Object])))
		}
	}
	Sort(c.found)
	return c.found
}

// Sort sorts the findings by file and position, those without a file last.
func Sort(fs []Finding) {
	slices.SortStableFunc(fs, func(a, b Finding) int {
		if (a.File == "") != (b.File == "") {
			if a.File == "" {
				return 1
			}
			return -1
		}
		return cmp.Or(cmp.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line), cmp.Compare(a.Column, b.Column),
			cmp.Compare(a.Code, b.Code), cmp.Compare(a.Object, b.Object), cmp.Compare(a.Message, b.Message))
	})
}

type checker struct {
	w     *Workspace
	found []Finding
	// stopWith holds what Related has for StopsWithKernel, by the name of the object.
	stopWith map[string][]string
}

func (c *checker) warn(pos yamlval.Position, code, obj, msg, suggestion string) {
	c.found = append(c.found, Finding{Level: LevelWarning, Code: code, Message: msg, Suggestion: suggestion, Object: obj}.At(pos))
}
