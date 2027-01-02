package check

import (
	"cmp"
	"encoding/json/v2"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/policy"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/yamlval"
)

// Codes of the checks of objects.
const (
	DataNearLimit           = "DataNearLimit"
	StopsWithKernel         = "StopsWithKernel"
	ConvergeAsks            = "ConvergeAsks"
	TraitsTooLight          = "TraitsTooLight"
	suggestionForDataLimits = "keep data this large in a database, and let a Package bring it"
)

// Target is an object that a Rule looks at: one that the files or the API
// declare, or a child that a Composition renders.
type Target struct {
	Catalog *catalog.Catalog
	Kind    *catalog.Kind
	Object  object.Object
	// Spec is its effective spec, or the declared one when it does not
	// render, as Result is then nil.
	Spec   map[string]any
	Result *render.Result
	// Position returns where the value at a JSON Pointer within the object
	// is written. For a child it is where its Composition is.
	Position func(ptr string) yamlval.Position

	w *Workspace
	// root is the name of the outermost Composition that renders it, or empty.
	root string
}

// Find returns the object that ref, written <kind>/<name>, names, or nil. It finds no
// child of a Composition.
func (t *Target) Find(ref string) *Target {
	key, ok := t.keyOf(ref)
	if !ok {
		return nil
	}
	i := slices.IndexFunc(t.w.Objects, func(o Object) bool { return o.Kind != nil && o.Object.Key() == key })
	if i < 0 {
		return nil
	}
	return t.w.target(&t.w.Objects[i])
}

// Step is an action on the object that Ref, written <kind>/<name>, names.
type Step struct{ Ref, Action string }

// Asks returns why the Run of the last of steps, which t makes for an event with nobody at a
// terminal, waits for an approval, and whether a Policy denies it. The steps before it are
// the orchestrators that lead to it, the outermost first. behalf is what the plugin of t
// writes as onBehalfOf. Neither is so when it runs at once, or when that cannot be told.
func (t *Target) Asks(behalf string, steps ...Step) (causes []policy.Cause, denied bool) {
	u := run.Unattended{By: t.Object.Key(), OnBehalfOf: behalf}
	for _, s := range steps {
		key, ok := t.keyOf(s.Ref)
		if !ok {
			return nil, false
		}
		u.Steps = append(u.Steps, run.UnattendedStep{Target: key, Action: s.Action})
	}
	if t.w.Asks == nil {
		return nil, false
	}
	return t.w.Asks(u)
}

func (t *Target) keyOf(ref string) (object.Key, bool) {
	kind, name, _ := strings.Cut(ref, "/")
	k, err := t.Catalog.Lookup(kind)
	if err != nil {
		return object.Key{}, false
	}
	return object.Key{APIVersion: k.APIVersion(), Kind: k.Names.Kind, Namespace: object.DefaultNamespace, Name: name}, true
}

// target returns o, whose kind is installed, for the rules.
func (w *Workspace) target(o *Object) *Target {
	return &Target{Catalog: w.Catalog, Kind: o.Kind, Object: o.Object, Spec: o.spec(), Result: o.Result, Position: o.at, w: w}
}

// Name returns the name of the object as a Finding writes it.
func (t *Target) Name() string { return describe(t.Object) }

// Rule finds what is likely wrong in an object of a kind that the kernel
// itself knows nothing of, or in a Role that names one.
type Rule func(t *Target) []Finding

// Limits of the data kinds: how many objects one may have, and how large the
// spec of one may be, as JSON. A check warns from nearLimit percent of them.
//
// shortcut: nothing refuses more than these yet; enforce them in an apply
// when data kinds are used at that size.
const (
	MaxDataObjects  = 1000
	MaxDataSpecSize = 64 << 10
	nearLimit       = 80
)

// data checks how large the data kinds are.
func (c *checker) data() {
	count := map[string]int{}
	for i := range c.w.Objects {
		o := &c.w.Objects[i]
		if o.Kind == nil || o.Kind.Spec == nil || !o.Kind.Spec.Owner.Data {
			continue
		}
		count[o.Kind.Name()]++
		b, err := json.Marshal(o.spec())
		if err == nil && len(b)*100 >= MaxDataSpecSize*nearLimit {
			c.warn(o.at("/spec"), DataNearLimit, o.name(),
				fmt.Sprintf("the spec of %s takes %d bytes; one of a data kind may take %d", o.name(), len(b), MaxDataSpecSize), suggestionForDataLimits)
		}
	}
	for _, k := range c.w.Catalog.Kinds() {
		if n := count[k.Name()]; n*100 >= MaxDataObjects*nearLimit {
			c.found = append(c.found, Finding{
				Level: LevelWarning, Code: DataNearLimit, Suggestion: suggestionForDataLimits,
				Message: fmt.Sprintf("there are %d objects of the data kind %s; it may have %d", n, k.Name(), MaxDataObjects),
			})
		}
	}
}

// lightTraits finds the traits of an action that say that it does less than its steps do.
func (c *checker) lightTraits() {
	for _, k := range c.w.Catalog.Kinds() {
		if k.Composition() == nil {
			continue
		}
		for i, a := range k.Spec.Actions {
			for _, t := range k.LightTraits(a.Name) {
				c.warn(k.Definition.Position(fmt.Sprintf("/spec/actions/%d/traits/%s", i, t.Name)), TraitsTooLight, describe(k.Definition.Object),
					fmt.Sprintf("the %s %s of %s changes nothing: its step %s has %s, and an action is as heavy as its steps", t.Name, t.Written, a.Name, t.Step, t.Given),
					"leave it out: up1x explain shows what the steps make of it")
			}
		}
	}
}

// steps finds the kinds of which nobody wrote whether what converges them, by its steps, can
// be undone, so that an apply asks for an approval each time that it converges one.
func (c *checker) steps() {
	for _, k := range c.w.Catalog.Kinds() {
		if k.Composition() == nil {
			continue
		}
		converge := k.Spec.Lifecycle.Converge
		step := k.OpenStep(converge)
		if step == "" {
			continue
		}
		i := slices.IndexFunc(k.Spec.Actions, func(a kinds.Action) bool { return a.Name == converge })
		c.warn(k.Definition.Position(fmt.Sprintf("/spec/actions/%d", i)), ConvergeAsks, describe(k.Definition.Object),
			fmt.Sprintf("each apply that changes a %s asks for an approval: nobody wrote whether what the step %s of %s does can be undone", k.Names.Kind, step, converge),
			"write reversibility in the traits of the action that has the step, such as traits: { reversibility: reversible }")
	}
}

// spec returns the effective spec of o, or the declared one when it does not
// render.
func (o *Object) spec() map[string]any {
	if o.Result != nil {
		return o.Result.Spec
	}
	return o.Object.Spec
}

// object checks o, and the objects it renders when it is a Composition.
func (c *checker) object(o *Object) {
	if o.Object.APIVersion == kinds.APIVersion {
		if o.Object.Kind == kinds.Role || o.Object.Kind == kinds.RoleBinding {
			c.role(o)
		}
		return
	}
	if o.Kind == nil {
		return
	}
	c.templates(o)
	c.rules(c.w.target(o), false)
}

// rules has the rules check t and the children that it renders. converged reports that a
// Run on a Composition above t converges it, and so writes all that is in it.
func (c *checker) rules(t *Target, converged bool) {
	c.stops(t)
	for _, rule := range c.w.Rules {
		c.found = append(c.found, rule(t)...)
	}
	if t.Result == nil {
		return
	}
	converged = converged || t.Kind.ConvergesChildren()
	for _, ch := range t.Result.Children {
		// Without such a Run nothing writes one that reads a value not known yet.
		written := converged || ch.Result != nil && !expr.ContainsUnknown(ch.Result.Spec)
		if ch.Result != nil && written {
			at := t.Position("")
			c.rules(&Target{
				Catalog: t.Catalog, Kind: ch.Result.Kind, Object: ch.Object, Spec: ch.Result.Spec, Result: ch.Result,
				Position: func(string) yamlval.Position { return at }, w: t.w, root: cmp.Or(t.root, t.Name()),
			}, converged)
		}
	}
}

// stops finds an event source, or what else its plugin runs outside of a Run for an object,
// that works only as long as a command keeps the kernel running. One that reads another
// one says nothing that this does not say, and is noted as related to it.
func (c *checker) stops(t *Target) {
	serves := func(k *catalog.Kind) bool { return run.SourcePlugin(k) != "" }
	if c.w.AlwaysOn || t.Spec["suspend"] == true || !serves(t.Kind) {
		return
	}
	var sources []string
	if t.Result != nil {
		for _, r := range t.Result.References {
			if k, err := c.w.Catalog.ForObject(r.Object.APIVersion, r.Object.Kind); err == nil && serves(k) {
				sources = append(sources, r.Object.Kind+"/"+r.Object.Name)
			}
		}
	}
	for _, name := range sources {
		c.stopWith[name] = append(c.stopWith[name], cmp.Or(t.root, t.Name()))
	}
	if len(sources) > 0 {
		return
	}
	if t.root != "" {
		c.stopWith[t.Name()] = append(c.stopWith[t.Name()], t.root)
	}
	c.warn(t.Position(""), StopsWithKernel, t.Name(), t.Name()+" works only while the kernel runs, which stops 10 minutes after the last command",
		"keep it running with up1x kernel install-service")
}

// withoutZone matches a call of a function of a timestamp that is given no
// zone.
//
// shortcut: it also matches getHours() and getMinutes() of a duration, which need
// none; compile the templates of a spec with their types when that is seen.
var withoutZone = regexp.MustCompile(`\.(getFullYear|getMonth|getDate|getDayOf(?:Month|Week|Year)|getHours|getMinutes)\(\s*\)`)

// templates checks the ${...} in the declared spec of o.
func (c *checker) templates(o *Object) {
	EachString(o.Object.Spec, "/spec", func(ptr, s string) {
		for _, e := range expr.Expressions(s) {
			if m := withoutZone.FindStringSubmatch(e); m != nil {
				c.warn(o.at(ptr), TimeWithoutZone, o.name(), m[1]+"() without a zone reads the time in UTC, not in the time zone of the Project", suggestionForZone)
				return
			}
		}
	})
}

// EachString calls fn for each string in v, with its JSON Pointer from ptr on,
// in the order of the members' names.
func EachString(v any, ptr string, fn func(ptr, s string)) {
	switch val := v.(type) {
	case string:
		fn(ptr, val)
	case []any:
		for i, e := range val {
			EachString(e, ptr+"/"+strconv.Itoa(i), fn)
		}
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(val)) {
			EachString(val[k], ptr+"/"+strings.ReplaceAll(strings.ReplaceAll(k, "~", "~0"), "/", "~1"), fn)
		}
	}
}
