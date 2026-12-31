package policy

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/value"
	"github.com/up1x/up1x/kernel/yamlval"
)

// The keys of an item of the short form.
var (
	// decisionKeys are the keys of which an item writes exactly one.
	decisionKeys = []string{"approve", "deny", "allow", "file", "package"}
	// matchKeys are the keys that select the Runs of an item.
	matchKeys = []string{"name", "effect", "reversibility", "kind", "action", "labels", "by", "via", "dryRun", "when"}
	// approveKeys are the keys of approve written as an object.
	approveKeys = []string{"from", "quorum", "expiresIn"}
)

// shortForm adds the Policies of the items of spec.policies of the Project.
func (l *loader) shortForm() {
	for i, item := range l.spec.Policies {
		at := func(ptr string) yamlval.Position {
			return l.src.Project.Position(fmt.Sprintf("/spec/policies/%d%s", i, ptr))
		}
		l.item(item, at)
	}
}

// item adds the Policies that one item of the short form stands for. at
// gives the position of a pointer within the item.
func (l *loader) item(item map[string]any, at func(string) yamlval.Position) {
	before := len(l.errs)
	var decision string
	for _, k := range slices.Sorted(maps.Keys(item)) {
		switch {
		case k == "on":
			l.errs.Add(at("/on"), "on is not a key of a policy; write a CEL condition under when")
		case slices.Contains(decisionKeys, k):
			if decision != "" {
				l.errs.Add(at("/"+k), fmt.Sprintf("an item writes exactly one of approve, deny, allow, file and package, not both %s and %s", decision, k))
			}
			decision = k
		case !slices.Contains(matchKeys, k):
			l.errs.Add(at("/"+k), fmt.Sprintf("unknown key %q", k))
		}
	}
	if decision == "" {
		l.errs.Add(at(""), "an item writes one of approve, deny, allow, file and package")
	}
	if len(l.errs) > before {
		return
	}
	switch decision {
	case "file", "package":
		if len(item) > 1 {
			l.errs.Add(at(""), "an item with "+decision+" writes nothing else")
			return
		}
		ref, ok := item[decision].(string)
		if !ok || ref == "" {
			l.errs.Add(at("/"+decision), decision+" is a string")
			return
		}
		if decision == "file" {
			l.file(ref, at("/file"))
		} else {
			l.proposal(ref, at("/package"))
		}
		return
	}
	name, spec, ok := l.expand(item, decision, at)
	if !ok {
		return
	}
	// The schema of the Policy kind checks the expanded spec, as it checks
	// a manifest.
	obj := object.Object{APIVersion: kinds.APIVersion, Kind: kinds.Policy, Metadata: object.Meta{Name: name}}
	if err := value.UnmarshalValue(toValue(spec), &obj.Spec); err != nil {
		l.errs.Add(at(""), err.Error())
		return
	}
	if err := kinds.Validate(obj); err != nil {
		l.errs.Add(at(""), err.Error())
		return
	}
	l.add(obj.Metadata, "", spec, func(ptr string) yamlval.Position {
		if ptr == "/spec/when" {
			return at("/when")
		}
		return at("")
	})
}

// expand returns the name and the full form of an item that writes
// decision: approve, deny or allow.
func (l *loader) expand(item map[string]any, decision string, at func(string) yamlval.Position) (string, kinds.PolicySpec, bool) {
	var spec kinds.PolicySpec
	ok := true
	fail := func(ptr, msg string) {
		l.errs.Add(at(ptr), msg)
		ok = false
	}
	name, _ := item["name"].(string)
	if err := object.CheckName(name); err != nil {
		fail("/name", "name: "+err.Error())
	}
	l.expandMatch(item, &spec, fail, at, &ok)
	l.expandDecision(item, decision, &spec, fail, at, &ok)
	return name, spec, ok
}

// expandMatch writes the match of the item of the short form item, and its
// condition, into spec.
func (l *loader) expandMatch(item map[string]any, spec *kinds.PolicySpec, fail func(ptr, msg string), at func(string) yamlval.Position, ok *bool) {
	effects, good := strings1(item, "effect", at, l)
	*ok = *ok && good
	reversibilities, good := strings1(item, "reversibility", at, l)
	*ok = *ok && good
	if effects != nil || reversibilities != nil {
		spec.Match.Traits = &kinds.TraitsMatch{Effect: listOf[kinds.Effect](effects), Reversibility: listOf[kinds.Reversibility](reversibilities)}
	}
	kindsList, good := strings1(item, "kind", at, l)
	*ok = *ok && good
	for _, k := range kindsList {
		kd, err := l.cat.Kind(k)
		if err != nil {
			fail("/kind", err.Error())
			continue
		}
		spec.Match.Kinds = append(spec.Match.Kinds, kd.Name())
	}
	actions, good := strings1(item, "action", at, l)
	*ok = *ok && good
	spec.Match.Actions = actions
	by, good := strings1(item, "by", at, l)
	*ok = *ok && good
	spec.Match.Principals = qualify(by)
	via, good := strings1(item, "via", at, l)
	*ok = *ok && good
	spec.Match.Surfaces = listOf[kinds.Surface](via)
	if v, has := item["labels"]; has {
		m, isMap := v.(map[string]any)
		if !isMap {
			fail("/labels", "labels maps keys to values")
		}
		for k, lv := range m {
			s, isString := lv.(string)
			if !isString {
				fail("/labels/"+k, "a label value is a string")
				continue
			}
			if spec.Match.Labels == nil {
				spec.Match.Labels = map[string]string{}
			}
			spec.Match.Labels[k] = s
		}
	}
	if v, has := item["dryRun"]; has {
		b, isBool := v.(bool)
		if !isBool {
			fail("/dryRun", "dryRun is true or false")
		}
		spec.Match.DryRun = &b
	}
	if v, has := item["when"]; has {
		s, isString := v.(string)
		if !isString || s == "" {
			fail("/when", "when is a CEL condition")
		}
		spec.When = s
	}
}

// expandDecision writes the decision of the item of the short form item
// into spec.
func (l *loader) expandDecision(item map[string]any, decision string, spec *kinds.PolicySpec, fail func(ptr, msg string), at func(string) yamlval.Position, ok *bool) {
	switch decision {
	case "allow":
		if item["allow"] != true {
			fail("/allow", "allow is written allow: true")
		}
		spec.Decision = kinds.DecisionAllow
	case "deny":
		msg, isString := item["deny"].(string)
		if !isString || msg == "" {
			fail("/deny", "deny is the message that tells why")
		}
		spec.Decision = kinds.DecisionDeny
		spec.Message = msg
	case "approve":
		in, good := l.approve(item["approve"], at)
		*ok = *ok && good
		spec.Decision = kinds.DecisionRequire
		spec.Require = &kinds.Require{Input: in}
	}
}

// approve returns the Input of approve: a group or user, a list of them,
// or {from, quorum, expiresIn}.
func (l *loader) approve(v any, at func(string) yamlval.Position) (kinds.RequireInput, bool) {
	in := kinds.RequireInput{Type: kinds.InputApproval}
	m, isMap := v.(map[string]any)
	if !isMap {
		from, ok := stringOrList(v)
		if !ok || len(from) == 0 {
			l.errs.Add(at("/approve"), "approve is a group or user, a list of them, or {from, quorum, expiresIn}")
			return in, false
		}
		in.From = qualify(from)
		return in, true
	}
	ok := true
	for k := range m {
		if !slices.Contains(approveKeys, k) {
			l.errs.Add(at("/approve/"+k), fmt.Sprintf("unknown key %q; approve writes from, quorum and expiresIn", k))
			ok = false
		}
	}
	from, good := stringOrList(m["from"])
	if !good || len(from) == 0 {
		l.errs.Add(at("/approve/from"), "from is a group or user, or a list of them")
		ok = false
	}
	in.From = qualify(from)
	if q, has := m["quorum"]; has {
		n, err := intOf(q)
		if err != nil || n < 1 {
			l.errs.Add(at("/approve/quorum"), "quorum is a whole number of at least 1")
			ok = false
		}
		in.Quorum = n
	}
	if e, has := m["expiresIn"]; has {
		s, isString := e.(string)
		if !isString {
			l.errs.Add(at("/approve/expiresIn"), "expiresIn is a duration, such as 2h")
			ok = false
		}
		in.ExpiresIn = s
	}
	return in, ok
}

// strings1 returns the value of key in item, one string or a list of them.
func strings1(item map[string]any, key string, at func(string) yamlval.Position, l *loader) ([]string, bool) {
	v, has := item[key]
	if !has {
		return nil, true
	}
	out, ok := stringOrList(v)
	if !ok || len(out) == 0 {
		l.errs.Add(at("/"+key), key+" is one value or a list of them")
		return nil, false
	}
	return out, true
}

// stringOrList returns v as a list of strings, from a string or a list of
// strings.
func stringOrList(v any) ([]string, bool) {
	switch v := v.(type) {
	case string:
		return []string{v}, v != ""
	case []any:
		out := make([]string, 0, len(v))
		for _, e := range v {
			s, ok := e.(string)
			if !ok || s == "" {
				return nil, false
			}
			out = append(out, s)
		}
		return out, true
	}
	return nil, false
}

// listOf returns names as values of T, and nil for none.
func listOf[T ~string](names []string) []T {
	var out []T
	for _, n := range names {
		out = append(out, T(n))
	}
	return out
}

// qualify reads each name without a prefix as a group.
func qualify(names []string) []string {
	if names == nil {
		// Written in full, the Policy has the same digest.
		return nil
	}
	out := make([]string, len(names))
	for i, n := range names {
		if !strings.Contains(n, ":") {
			n = "group:" + n
		}
		out[i] = n
	}
	return out
}

// intOf returns the whole number v.
func intOf(v any) (int, error) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, fmt.Errorf("not a number")
	}
	i, err := n.Int64()
	return int(i), err
}

// toValue returns v in the value model.
func toValue(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	out, err := value.Decode(b)
	if err != nil {
		return nil
	}
	return out
}
