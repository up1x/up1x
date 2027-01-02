package cli

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/up1x/up1x/cmd/up1x/internal/outcome"
	"github.com/up1x/up1x/cmd/up1x/internal/why"
	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/kinds"
	kernelrun "github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/sudoers"
	"github.com/up1x/up1x/kernel/value"
)

const (
	// labelWidth is the width of the labels of an approval, and leastStep the least one of the
	// names of its steps, which so begin what they say in the same column.
	labelWidth, leastStep = 9, 7
	// approvalWidth is how far from its sign the id of a Run that needs an approval stands.
	approvalWidth = 44
)

// textLine is a line of what an approval says. One that is atMargin is between the quotes of a
// word of a command, where an indent would be a part of the word.
type textLine struct {
	text     string
	atMargin bool
}

// plainLine returns the lines of a text of one.
func plainLine(text string) []textLine { return []textLine{{text: text}} }

// behind returns lines with label before the first one, and the others further in than it.
func behind(label string, lines []textLine) []textLine {
	out := slices.Clone(lines)
	out[0].text = label + " " + out[0].text
	return slices.Concat(out[:1], further(out[1:]))
}

// further returns lines with an indent.
func further(lines []textLine) []textLine {
	out := slices.Clone(lines)
	for i := range out {
		if !out[i].atMargin {
			out[i].text = "  " + out[i].text
		}
	}
	return out
}

// tellBlock prints lines behind head, and below its end.
func (s *session) tellBlock(head string, lines []textLine) {
	for _, l := range lines {
		text := s.env.signs(sudoers.Printable(l.text))
		if !l.atMargin {
			text = head + text
			head = strings.Repeat(" ", utf8.RuneCountInString(head))
		}
		say(s.env.Stdout, "%s\n", text)
	}
}

// tellAbout prints lines behind the label of a part of an approval.
func (s *session) tellAbout(label string, lines []textLine) {
	if len(lines) > 0 {
		s.tellBlock("  "+pad(label, labelWidth)+"  ", lines)
	}
}

// printApproval prints what an approval of the Run r, named name, is about: which action, why
// it is asked for, who asks, with which inputs, and what runs, where and as whom. plan is the
// plan of the plugin or the summary of intent. UIDs and digests, which tell a person nothing,
// are left out. What else is in plan and is not known here is printed as it is.
// shapes returns what describes an object and the inputs of an action of it.
func (s *session) printApproval(name string, r runObject, plan map[string]any, shapes func(ref api.Ref, action string) shape) {
	title := s.env.signs(msg(msgNeedsApproval, stepTitle(r)))
	say(s.env.Stdout, "%s %s  %s\n", s.sign(signWaits), pad(title, approvalWidth), shortID(name))
	for _, l := range why.Lines(plan) {
		s.tellAbout("because", plainLine(l))
	}
	s.tellAbout("asked by", plainLine(r.Spec.Principal))
	target := r.Spec.Target
	about := shapes(api.Ref{APIVersion: target.APIVersion, Kind: target.Kind, Name: target.Name}, r.Spec.Action)
	s.tellAbout("inputs", fieldLines(about.inputs, r.Spec.Inputs, about.args()))
	if dir := r.Spec.CallerDir; dir != "" {
		s.tellAbout("runs from", plainLine(jsonText(dir)))
	}
	known := []string{"target", "action", "inputs", "traits", "refs", kernelrun.PlanWhy, "planRef", "blobs", "inputsCut", "callerDir", "spec", "specCut"}
	nodes, isList := plan["nodes"].([]any)
	if isList {
		known = append(known, "nodes")
	}
	listed := s.tellNodes(name, r, plan, r.Spec.Inputs[about.args()] != nil && target.Kind == "Host", nodes, shapes)
	if spec := plan["spec"]; !isEmpty(spec) && (plan["specCut"] == true || !covers(listed, spec)) {
		lines := specLines(about.spec, spec)
		if plan["specCut"] == true {
			lines = append(lines, plainLine(msg(msgSpecCut, outcome.Target(target.Kind, target.Name)))...)
		}
		s.tellAbout("spec", lines)
	}
	if note, ok := plan["note"].(string); ok {
		known = append(known, "note")
		if note != "" {
			s.tellAbout("note", plainLine(note))
		}
	}
	// What is left is the plan of the plugin.
	for _, k := range slices.Sorted(maps.Keys(plan)) {
		if !slices.Contains(known, k) {
			s.tellBlock("  ", valueLines(schema.Node{}, k, plan[k]))
		}
	}
}

// shape is what describes the spec of an object and the inputs of an action of it, each nothing
// when that is not known.
type shape struct{ spec, inputs schema.Node }

// args returns the name of the input that is the arguments of a command, or "".
func (x shape) args() string {
	for _, name := range x.inputs.Properties() {
		if x.inputs.Property(name).Flag(catalog.KeywordArgs) {
			return name
		}
	}
	return ""
}

// planNode is a node of the tree of a plan as an approval lists it.
type planNode struct {
	name string
	// lines are what it runs, place tells on which Host when they do not, and traits how.
	lines         []textLine
	place, traits string
	// host is where it runs, when that is known, and unseen is set when its lines do not show the
	// program that it runs.
	host   string
	unseen bool
}

// how returns where p runs, unless its lines tell, and how.
func (p planNode) how() string {
	if p.place == "" || p.traits == "" {
		return p.place + p.traits
	}
	return p.place + ", " + strings.Replace(p.traits, "as the user of "+p.host, "as its user", 1)
}

// tellNodes prints where and as whom the Run r runs, and then what each of nodes, those of its
// tree, does. What is the same for all of them stands before them. It returns the inputs of the
// steps that it printed. The Run is named name, plan is that of the approval, and seen says that its inputs have
// the program that it runs.
func (s *session) tellNodes(name string, r runObject, plan map[string]any, seen bool, nodes []any, shapes func(ref api.Ref, action string) shape) (inputs []any) {
	var list []planNode
	width := leastStep
	for _, v := range nodes {
		n, ok := v.(map[string]any)
		if !ok {
			list = append(list, planNode{lines: plainLine(jsonText(v))})
			continue
		}
		p := s.nodeOf(n, msg(msgInputsCut, shortID(name), outcome.Target(r.Spec.Target.Kind, r.Spec.Target.Name)), shapes)
		if n["name"] == "." {
			// It is the Run itself, of which the plan tells the same.
			if p.lines = restOf(n); len(p.lines) == 0 {
				continue
			}
		}
		if n["inputs"] != nil {
			inputs = append(inputs, n["inputs"])
		}
		if w := utf8.RuneCountInString(p.name); w <= mostName {
			width = max(width, w)
		}
		list = append(list, p)
	}
	host := hostOf(r.Spec.Target.Kind, r.Spec.Target.Name, plan["spec"])
	if host == "" && (plan["note"] != nil || plan["changes"] != nil) {
		// A plugin runs it, here.
		host = localHost
	}
	whole := s.traitWords(r.Status.Traits, host, !seen && runsUnseen(r.Status.Traits, plan["spec"]))
	same := len(list) > 0 && !slices.ContainsFunc(list, func(p planNode) bool {
		return p.place != list[0].place || p.traits != list[0].traits
	})
	if len(list) > 0 {
		// The Run is as its steps are, unless they differ: then each of them tells.
		if host = ""; same {
			host = list[0].host
		}
		whole = s.traitWords(r.Status.Traits, host, same && list[0].unseen)
		if same = same && whole == list[0].traits; same && list[0].place != "" {
			whole = list[0].how()
		}
	}
	s.tellAbout("runs", plainLine(whole))
	for _, p := range list {
		if how := p.how(); !same && how != "" {
			p.lines = append(p.lines, plainLine(how)...)
		}
		s.tellBlock("    "+pad(s.env.signs(sudoers.Printable(p.name)), width)+"  ", p.lines)
	}
	return inputs
}

// nodeOf returns what an approval says of the node n: a program on a Host as the command that
// runs it, and anything else by its target and action, then when it runs, and what else there
// is of it. cut says how to read inputs that are not whole.
func (s *session) nodeOf(n map[string]any, cut string, shapes func(ref api.Ref, action string) shape) planNode {
	p := planNode{name: textOf(n["name"])}
	action := textOf(n["action"])
	kind, name, _ := strings.Cut(textOf(n["target"]), "/")
	p.host = hostOf(kind, name, n["spec"])
	about := shapes(api.Ref{Kind: kind, Name: name}, action)
	args := about.args()
	inputs, _ := n["inputs"].(map[string]any)
	if command := commandLines(inputs[args]); command != nil && kind == "Host" {
		p.lines, p.place = command, "on "+outcome.Target(kind, name)
		if action != "exec" {
			p.place += " with " + action
		}
		inputs = maps.Clone(inputs)
		delete(inputs, args)
	} else {
		p.lines = plainLine(strings.TrimSpace(outcome.Target(kind, name) + " " + action))
	}
	if n["finally"] == true {
		p.lines = append(p.lines, plainLine("at the end, also when a step fails")...)
	}
	if when := n["when"]; when != nil {
		p.lines = append(p.lines, valueLines(schema.Node{}, "when", when)...)
	}
	if others := n["alongside"]; others != nil {
		p.lines = append(p.lines, labelled(schema.Node{}, "may run at the same time as:", others)...)
	}
	if n["retries"] != nil {
		p.lines = append(p.lines, plainLine("when it fails, it runs again, "+textOf(n["retries"])+" times at most")...)
	}
	if len(inputs) > 0 {
		p.lines = append(p.lines, fieldLines(about.inputs, inputs, args)...)
	} else if _, ok := n["inputs"].(map[string]any); !ok && n["inputs"] != nil {
		p.lines = append(p.lines, valueLines(schema.Node{}, "inputs", n["inputs"])...)
	}
	if n["inputsCut"] == true {
		p.lines = append(p.lines, plainLine(cut)...)
	}
	if spec := n["spec"]; !isEmpty(spec) {
		p.lines = append(p.lines, plainLine("spec:")...)
		p.lines = append(p.lines, further(specLines(about.spec, spec))...)
	}
	if n["specCut"] == true {
		p.lines = append(p.lines, plainLine("  "+msg(msgSpecCut, outcome.Target(kind, name))+", once it is there")...)
	}
	p.lines = append(p.lines, restOf(n)...)
	if t, ok := traitsOf(n["traits"]); ok {
		p.unseen = p.place == "" && runsUnseen(t, n["spec"])
		p.traits = s.traitWords(t, p.host, p.unseen)
	}
	return p
}

// restOf returns the members of the node n that an approval does not know, as they are.
func restOf(n map[string]any) (out []textLine) {
	for _, k := range slices.Sorted(maps.Keys(n)) {
		_, known := traitsOf(n["traits"])
		switch k {
		case "name", "step", "finally", "when", "alongside", "retries", "target", "action", "spec", "inputs", "specCut", "inputsCut", "policies":
		case "traits":
			if !known {
				out = append(out, valueLines(schema.Node{}, k, n[k])...)
			}
		default:
			out = append(out, valueLines(schema.Node{}, k, n[k])...)
		}
	}
	return out
}

// textOf returns v, a name or a number of a plan, as text.
func textOf(v any) string {
	if text, ok := v.(string); ok {
		return text
	}
	return jsonText(v)
}

// traitsOf returns the traits that v holds, and whether it holds nothing else.
func traitsOf(v any) (t kinds.Traits, ok bool) {
	m, ok := v.(map[string]any)
	if !ok || value.UnmarshalValue(m, &t) != nil {
		return t, false
	}
	for k := range m {
		if !slices.Contains([]string{"effect", "reversibility", "idempotent", "dryRun", "privilege", "runsPrograms"}, k) {
			return t, false
		}
	}
	return t, true
}

const localHost = "host/local"

// hostOf returns the Host that the target runs on, or nothing when neither it nor its spec
// tells it. The host of a kind of another Package may be any text, such as an address.
func hostOf(kind, name string, spec any) string {
	if kind == "Host" {
		return outcome.Target(kind, name)
	}
	m, _ := spec.(map[string]any)
	if host, _ := m["host"].(string); strings.HasPrefix(host, "host/") {
		return host
	}
	return ""
}

// runsUnseen reports whether an action with the traits t runs a program that spec does not show.
func runsUnseen(t kinds.Traits, spec any) bool {
	m, _ := spec.(map[string]any)
	return *t.Complete().RunsPrograms && !slices.ContainsFunc(append([]string{"script"}, commandFields...), func(k string) bool { return m[k] != nil })
}

// traitWords returns the traits t in words: as whom an action runs on host, which is empty when
// that is not known, and whether it can be undone. What makes it harmless is told when it is so. unseen
// says that it runs a program that the approval does not show.
func (s *session) traitWords(t kinds.Traits, host string, unseen bool) string {
	t = t.Complete()
	var out []string
	switch {
	case t.Privilege == kinds.PrivilegeRoot:
		out = append(out, "as root")
	case t.Privilege != kinds.PrivilegeUser:
		out = append(out, "as "+string(t.Privilege))
	case host != "" && s.server:
		out = append(out, "as the user of "+strings.Replace(host, localHost, "the server", 1))
	case host == localHost:
		out = append(out, "as "+cmp.Or(s.runAs, "you"))
	case host != "":
		out = append(out, "as the user of "+host)
	default:
		out = append(out, "without sudo")
	}
	switch t.Reversibility {
	case kinds.Reversible:
		out = append(out, "can be undone")
	case kinds.Compensable:
		out = append(out, "can only be compensated")
	case kinds.Irreversible:
		out = append(out, "cannot be undone")
	default:
		out = append(out, string(t.Reversibility))
	}
	switch t.Effect {
	case kinds.EffectWrite:
	case kinds.EffectRead:
		out = append(out, "only reads")
	case kinds.EffectNone:
		out = append(out, "changes nothing")
	default:
		out = append(out, string(t.Effect))
	}
	if *t.Idempotent {
		out = append(out, "safe to repeat")
	}
	if unseen {
		out = append(out, "runs a program")
	}
	return strings.Join(out, "; ")
}

// covers reports whether shown, the inputs of steps, has all that v holds: each text as a
// value or a whole word of one. A number, a flag or nothing says too little without its name.
func covers(shown []any, v any) bool {
	switch v := v.(type) {
	case string:
		return v != "" && slices.ContainsFunc(shown, func(in any) bool { return holdsWord(in, v) })
	case map[string]any:
		for _, e := range v {
			if !covers(shown, e) {
				return false
			}
		}
		return len(v) > 0
	case []any:
		return len(v) > 0 && !slices.ContainsFunc(v, func(e any) bool { return !covers(shown, e) })
	}
	return false
}

// holdsWord reports whether a text in v is word, or has it between spaces, quotes or =.
func holdsWord(v any, word string) bool {
	switch v := v.(type) {
	case string:
		for from := 0; ; {
			i := strings.Index(v[from:], word)
			if i < 0 {
				return false
			}
			i += from
			end := i + len(word)
			if (i == 0 || endsWord(v[i-1])) && (end == len(v) || endsWord(v[end])) {
				return true
			}
			from = i + 1
		}
	case []any:
		return slices.ContainsFunc(v, func(e any) bool { return holdsWord(e, word) })
	case map[string]any:
		if _, unknown := expr.Unknown(v); unknown {
			return false
		}
		for _, e := range v {
			if holdsWord(e, word) {
				return true
			}
		}
	}
	return false
}

// endsWord reports whether a word of a command ends at c. A path goes on at its slash: /srv is
// not in /srv/app.
func endsWord(c byte) bool { return strings.IndexByte(" \t\n'\"=", c) >= 0 }

// isEmpty reports whether v is no value, or a map of nothing.
func isEmpty(v any) bool {
	m, isMap := v.(map[string]any)
	return v == nil || isMap && len(m) == 0
}

// commandFields are the fields of a spec that hold a program with its arguments.
var commandFields = []string{"argv", "command", "entrypoint", "interpreter"}

// specLines returns the fields of spec, which at describes, those of commandFields as commands.
func specLines(at schema.Node, spec any) []textLine {
	m, ok := spec.(map[string]any)
	if !ok {
		return plainLine(jsonText(spec))
	}
	return fieldLines(at, m, commandFields...)
}

// fieldLines returns the lines of each field of m, which at describes, as a command those named in
// commands that hold one.
func fieldLines(at schema.Node, m map[string]any, commands ...string) (out []textLine) {
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if slices.Contains(commands, k) {
			if command := commandLines(m[k]); command != nil {
				out = append(out, behind(labelText(k), command)...)
				continue
			}
		}
		out = append(out, valueLines(at.Property(k), k, m[k])...)
	}
	return out
}

// labelText returns the field k as it stands before its value.
func labelText(k string) string {
	if !plainWord.MatchString(k) {
		k = jsonText(k)
	}
	return k + ":"
}

// valueLines returns the lines of v, the value of the field k, which at describes: each field of it on a line of
// its own, and a text of many lines as it is, behind a bar, so that no line of it passes for a
// field. A text on the line of its field is in double quotes, so that what has none is not one.
func valueLines(at schema.Node, k string, v any) []textLine { return labelled(at, labelText(k), v) }

func labelled(at schema.Node, label string, v any) []textLine {
	if val, ok := v.(map[string]any); ok && len(val) > 0 {
		if attrs, unknown := expr.Unknown(val); unknown {
			return plainLine(label + " " + unknownText(attrs))
		}
		if secret := secretText(at, val); secret != "" {
			return plainLine(label + " " + secret)
		}
		return append(plainLine(label), further(fieldLines(at, val))...)
	}
	if text := textLines(v); text != nil {
		out := plainLine(label)
		for _, l := range text {
			out = append(out, textLine{text: "  " + l})
		}
		return out
	}
	if list, ok := v.([]any); ok && slices.ContainsFunc(list, needsLines) {
		out := plainLine(label)
		for i, e := range list {
			out = append(out, further(labelled(at.Item(i), "-", e))...)
		}
		return out
	}
	return plainLine(label + " " + cmp.Or(jsonText(v), "null"))
}

// needsLines reports whether labelled writes v, an element of an array, on a line of its own.
func needsLines(v any) bool {
	switch v := v.(type) {
	case string:
		return strings.Contains(v, "\n")
	case map[string]any, []any:
		return true
	}
	return false
}

// unknownText stands for a value that the attributes attrs give.
func unknownText(attrs []string) string {
	return "known only once the Run is under way, from " + strings.Join(attrs, ", ")
}

// secretText returns what stands for v when it is a reference to a Secret and nothing else,
// such as from secret/server, key password. Only where at says that a reference is, is it one:
// env may have variables with the names secret and key.
func secretText(at schema.Node, v map[string]any) string {
	refers := slices.ContainsFunc(at.Keyword(catalog.KeywordRef), func(ref any) bool {
		m, _ := ref.(map[string]any)
		return m["kind"] == kinds.Group+"/"+kinds.Secret
	})
	if !refers && !at.Flag(catalog.KeywordSensitive) {
		return ""
	}
	name, _ := v["secret"].(string)
	key, hasKey := v["key"].(string)
	switch {
	case !plainWord.MatchString(name) || len(v) > 2 || len(v) == 2 && !plainWord.MatchString(key):
		return ""
	case hasKey:
		return "from secret/" + name + ", key " + key
	}
	return "from secret/" + name
}

// shapes returns what finds the shape of an object and of an action of it, which is empty when
// that cannot be read or its kind is not the only one of that name.
func (s *session) shapes(ctx context.Context) func(ref api.Ref, action string) shape {
	found := map[string]shape{}
	var d *api.Discovery
	return func(ref api.Ref, action string) shape {
		key := fmt.Sprintf("%q", []string{ref.APIVersion, ref.Kind, ref.Name, action})
		if x, ok := found[key]; ok {
			return x
		}
		found[key] = shape{}
		if ref.APIVersion == "" {
			if d == nil {
				d = &api.Discovery{}
				_ = s.call(ctx, api.MethodDiscover, nil, d) // Without it each input has its name.
			}
			for _, k := range d.Kinds {
				if k.Names.Kind != ref.Kind {
					continue
				}
				if ref.APIVersion != "" {
					return shape{}
				}
				ref.APIVersion = k.APIVersion
			}
			if ref.APIVersion == "" {
				return shape{}
			}
		}
		r := s.toRun(ctx, ref, action)
		found[key] = shape{r.spec, r.root()}
		return found[key]
	}
}
