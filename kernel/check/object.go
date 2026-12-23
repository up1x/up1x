package check

import (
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
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/yamlval"
)

// Codes of the checks of objects.
const (
	DataNearLimit           = "DataNearLimit"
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
	c.rules(&Target{Catalog: c.w.Catalog, Kind: o.Kind, Object: o.Object, Spec: o.spec(), Result: o.Result, Position: o.at})
}

// rules has the rules check t and the children that it renders.
func (c *checker) rules(t *Target) {
	for _, rule := range c.w.Rules {
		c.found = append(c.found, rule(t)...)
	}
	if t.Result == nil {
		return
	}
	for _, ch := range t.Result.Children {
		if ch.Result != nil {
			at := t.Position("")
			c.rules(&Target{
				Catalog: t.Catalog, Kind: ch.Result.Kind, Object: ch.Object, Spec: ch.Result.Spec, Result: ch.Result,
				Position: func(string) yamlval.Position { return at },
			})
		}
	}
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
