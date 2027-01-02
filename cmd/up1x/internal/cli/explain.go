package cli

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/storeloc"
	"github.com/up1x/up1x/kernel/sudoers"
	"github.com/up1x/up1x/kernel/value"
)

// cmdAPIResources lists the installed kinds.
func cmdAPIResources(ctx context.Context, s *session, f *flags) error {
	var raw jsontext.Value
	if err := s.call(ctx, api.MethodDiscover, api.DescribeParams{Entry: s.entry.Name}, &raw); err != nil {
		return err
	}
	if f.output != "" {
		return s.printRaw(raw)
	}
	var d api.Discovery
	if err := value.Unmarshal(raw, &d); err != nil {
		return err
	}
	s.warnOfFiles(d.Described)
	rows := [][]string{{"NAME", "SHORT NAMES", "GROUP", "VERSION", "KIND", "SHORTHAND", "PACKAGE", "TYPE"}}
	for _, k := range d.Kinds {
		group, version, _ := strings.Cut(k.APIVersion, "/")
		rows = append(rows, []string{
			k.Names.Plural, strings.Join(k.Names.ShortNames, ","), group, version, k.Names.Kind, k.Shorthand, k.Package, kindType(&k),
		})
	}
	printRows(s.env.Stdout, rows)
	return nil
}

// known returns the kinds that can be described, before the first apply too.
func (s *session) known(ctx context.Context) (d api.Discovery, err error) {
	return d, s.call(ctx, api.MethodDiscover, api.DescribeParams{Entry: s.entry.Name}, &d)
}

// warnOfFiles tells in one line why an apply of the files would be refused, if d says so.
func (s *session) warnOfFiles(d api.Described) {
	if d.FileError != nil {
		s.env.warn(s.env.signs(filesText(d)))
	}
}

// filesText returns what d says of the files, which have an error.
func filesText(d api.Described) string {
	text := sudoers.Printable(d.FileError.Message)
	if found := problemsOf(d.FileError.Err()); len(found) > 0 {
		text = found[0].line()
		if more := len(found) - 1; more > 0 {
			text += "; " + msg(msgMoreProblems, more)
		}
	}
	if d.Source == api.SourceBuiltIn {
		text += "; " + msg(msgOnlyBuiltIn)
	}
	return text
}

// describedKind returns the kind that text names, before the first apply too. The error for one
// that is not there tells of the files that may be why.
func (s *session) describedKind(ctx context.Context, text string) (*api.KindInfo, error) {
	d, err := s.known(ctx)
	if err != nil {
		return nil, err
	}
	k, err := findKind(d.Kinds, text)
	if err == nil && k == nil {
		err = noKind(d.Kinds, text)
	}
	if err != nil && d.FileError != nil {
		err = fmt.Errorf("%w; %s", err, filesText(d.Described))
	}
	return k, err
}

// kindType returns what kind of kind k is, in a word.
func kindType(k *api.KindInfo) string {
	switch {
	case k.Abstract:
		return "interface"
	case k.Owner == "compose":
		return "composition"
	case k.Owner != "":
		return k.Owner
	}
	return "kernel"
}

// cmdExplain describes a kind, or one field of its objects.
func cmdExplain(ctx context.Context, s *session, f *flags) error {
	d, err := s.known(ctx)
	if err != nil {
		return err
	}
	s.warnOfFiles(d.Described)
	k, field, err := splitField(d.Kinds, f.args[0])
	if err != nil {
		return err
	}
	if k.Package != "" && field == api.SubStatus {
		// It has nothing else that a Package describes.
		field = statusOutputs
	}
	p := api.ExplainParams{APIVersion: k.APIVersion, Kind: k.Names.Kind, Field: field, Entry: s.entry.Name}
	var raw jsontext.Value
	if err := s.call(ctx, api.MethodExplain, p, &raw); err != nil {
		return err
	}
	if f.output != "" {
		return s.printRaw(raw)
	}
	var e api.Explanation
	if err := value.Unmarshal(raw, &e); err != nil {
		return err
	}
	if field == "" {
		return printKind(s, k, &e)
	}
	// The schema of the field alone does not hold what its $ref lead to.
	var whole api.Explanation
	p.Field = ""
	if err := s.call(ctx, api.MethodExplain, p, &whole); err != nil {
		return err
	}
	nodes, err := fieldNodes(&whole, field)
	if err != nil {
		return err
	}
	line := tableLine(s)
	printHead(line, k)
	// The branches of a schema may describe the field in several ways.
	for _, n := range nodes {
		line("")
		printField(line, "", "FIELD: "+field, n, false)
		if k.Package != "" && (field == statusOutputs || strings.HasPrefix(field, statusOutputs+".")) {
			line("  read by others: ${refs[\"%s/<name>\"].%s}", cmp.Or(k.Names.Singular, k.Names.Kind), field)
		}
		printFields(line, n)
	}
	return nil
}

// statusOutputs is where the outputs of an object are, which the status schema of its
// kind describes.
const statusOutputs = "status.outputs"

// splitField returns the kind and the path of the field that text names,
// <kind>[.<field>...]. As a kind may be written <plural>.<group>, the longest
// beginning that names one of all is the kind.
func splitField(all []api.KindInfo, text string) (k *api.KindInfo, field string, err error) {
	parts := strings.Split(text, ".")
	for i := len(parts); i > 0; i-- {
		k, err := findKind(all, strings.Join(parts[:i], "."))
		if k != nil || err != nil {
			return k, strings.Join(parts[i:], "."), err
		}
	}
	return nil, "", noKind(all, text)
}

// rootSchema returns the schema of e that describes field, a path that
// starts at the spec or the status.
func rootSchema(e *api.Explanation, field string) (map[string]any, error) {
	doc := e.Schema.Spec
	if e.Schema.Status != nil && (field == "status" || strings.HasPrefix(field, "status.")) {
		doc = e.Schema.Status
	}
	if len(e.Schema.Object) == 0 {
		return doc, nil
	}
	v, err := value.Decode(e.Schema.Object)
	if err != nil {
		return nil, err
	}
	doc, _ = v.(map[string]any)
	return doc, nil
}

// fieldNodes returns what describes the field at path of the objects of the
// kind that whole explains: more than one Node when the branches of a schema
// describe it differently.
func fieldNodes(whole *api.Explanation, path string) ([]schema.Node, error) {
	root, err := rootSchema(whole, path)
	if err != nil {
		return nil, err
	}
	compiled, err := schema.Compile(root)
	if err != nil {
		return nil, err
	}
	nodes := []schema.Node{compiled.Root()}
	parts := strings.Split(path, ".")
	// The schema is that of the spec or the status, but for the kinds that the
	// kernel alone writes, which have one of the whole object.
	if len(whole.Schema.Object) == 0 || !slices.Contains(compiled.Root().Properties(), parts[0]) {
		parts = parts[1:]
	}
	if len(whole.Schema.Object) == 0 && (path == statusOutputs || strings.HasPrefix(path, statusOutputs+".")) {
		parts = parts[1:]
	}
	for _, name := range parts {
		nodes = schema.Members(nodes, name)
	}
	return nodes, nil
}

type lineFunc func(format string, args ...any)

// printHead writes which kind k is.
func printHead(line lineFunc, k *api.KindInfo) {
	group, version, _ := strings.Cut(k.APIVersion, "/")
	line("GROUP:       %s", group)
	line("VERSION:     %s", version)
	line("KIND:        %s", k.Names.Kind)
	line("TYPE:        %s", kindType(k))
	if k.Package != "" {
		line("PACKAGE:     %s", k.Package)
	}
}

// printKind writes all that e tells of the kind k.
func printKind(s *session, k *api.KindInfo, e *api.Explanation) error {
	line := tableLine(s)
	printHead(line, k)
	if k.Shorthand != "" {
		line("SHORTHAND:   %s", k.Shorthand)
	}
	if len(e.Implements) > 0 {
		line("IMPLEMENTS:  %s", strings.Join(e.Implements, ", "))
	}
	var cycle []string
	for _, l := range [][2]string{{"converge", e.Lifecycle.Converge}, {"delete", e.Lifecycle.Delete}, {"adopt", e.Lifecycle.Adopt}} {
		if l[1] != "" {
			cycle = append(cycle, l[0]+" runs "+l[1])
		}
	}
	if len(cycle) > 0 {
		line("LIFECYCLE:   %s", strings.Join(cycle, ", "))
	}
	root, err := rootSchema(e, "")
	if err != nil {
		return err
	}
	if root != nil {
		compiled, err := schema.Compile(root)
		if err != nil {
			return err
		}
		n := compiled.Root()
		if d, _ := root["description"].(string); d != "" {
			line("")
			line("DESCRIPTION:")
			line("  %s", d)
		}
		printFields(line, n)
	}
	if len(e.Actions) > 0 {
		line("")
		line("ACTIONS, each with the heaviest traits it may have:")
	}
	for _, a := range e.Actions {
		if err := printAction(line, e, &a); err != nil {
			return err
		}
	}
	if len(e.Events) > 0 {
		line("")
		line("EVENTS:")
	}
	for _, ev := range e.Events {
		line("  %s", ev.Type)
	}
	return nil
}

// printAction writes the action a of the kind that e explains.
func printAction(line lineFunc, e *api.Explanation, a *api.ActionInfo) error {
	name := a.Name
	if name == e.DefaultAction {
		name += " (default)"
	}
	line("  %s: %s", name, traitsText(a.Traits, a.Agentic))
	if a.Description != "" {
		line("    %s", a.Description)
	}
	if a.InputsFrom != "" {
		line("    inputs: those that %s of the object describes", a.InputsFrom)
	}
	if a.Inputs == nil {
		return nil
	}
	compiled, err := schema.Compile(a.Inputs)
	if err != nil {
		return err
	}
	n := compiled.Root()
	for _, input := range n.Properties() {
		printField(line, "    ", "input "+input, n.Property(input), slices.Contains(n.Required(), input))
	}
	return nil
}

// printFields writes the fields of the values that n describes, or of their
// elements, also those that only branches of its schema have.
func printFields(line lineFunc, n schema.Node) {
	fields, required := fieldsOf(n)
	if values, ok := n.AdditionalProperties(); ok && len(fields) == 0 {
		fields, required = fieldsOf(values)
	}
	if len(fields) == 0 {
		return
	}
	line("")
	line("FIELDS:")
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		printField(line, "  ", name, fields[name], slices.Contains(required, name))
	}
}

// fieldsOf returns the fields of the values that n describes and of their
// elements, and the names of those that are always required.
func fieldsOf(n schema.Node) (fields map[string]schema.Node, required []string) {
	fields = map[string]schema.Node{}
	for _, v := range n.Variants() {
		for _, name := range v.Properties() {
			if _, ok := fields[name]; !ok {
				fields[name] = v.Property(name)
			}
		}
	}
	required = n.Required()
	for range maxDepth {
		var ok bool
		if n, ok = n.Items(); !ok {
			break
		}
		required = append(required, n.Required()...)
	}
	return fields, required
}

// maxDepth bounds the arrays and maps inside each other that explain looks
// through, as a schema may refer to itself.
const maxDepth = 4

// printField writes what n says of the field called name.
func printField(line lineFunc, indent, name string, n schema.Node, required bool) {
	mark := ""
	if required {
		mark = " -required-"
	}
	line("%s%s <%s>%s", indent, name, typeText(n, 0), mark)
	keywords := n.Keywords()
	if d, _ := keywords["description"].(string); d != "" {
		line("%s  %s", indent, d)
	}
	if values, ok := n.Enum(); ok {
		line("%s  one of: %s", indent, strings.Trim(jsonText(values), "[]"))
	}
	if d, ok := keywords["default"]; ok {
		line("%s  default: %s", indent, jsonText(d))
	}
	for _, k := range slices.Sorted(maps.Keys(keywords)) {
		if strings.HasPrefix(k, "x-up1x-") {
			line("%s  %s: %s", indent, k, jsonText(keywords[k]))
		}
	}
}

// typeText returns the type of the values that n describes, such as
// []string, at a depth of arrays and maps.
func typeText(n schema.Node, depth int) string {
	types, ok := n.Types()
	if !ok {
		values, _ := n.Enum()
		strs := len(values) > 0 && !slices.ContainsFunc(values, func(v any) bool { _, ok := v.(string); return !ok })
		switch {
		case strs:
			return "string"
		case len(n.Properties()) > 0:
			return "object"
		}
		return "any"
	}
	if len(types) == 1 && depth < maxDepth {
		if items, ok := n.Items(); ok && types[0] == "array" {
			return "[]" + typeText(items, depth+1)
		}
		if values, ok := n.AdditionalProperties(); ok && types[0] == "object" && len(n.Properties()) == 0 {
			return "map[string]" + typeText(values, depth+1)
		}
	}
	return strings.Join(types, " or ")
}

// cmdSchemaSync runs up1x schema sync, which writes the schemas of the files of
// the workspace and of those of a Package for editors.
func cmdSchemaSync(ctx context.Context, s *session, _ *flags) error {
	var res struct {
		api.Described
		Schema        jsontext.Value `json:"schema"`
		PackageSchema jsontext.Value `json:"packageSchema"`
	}
	if err := s.call(ctx, api.MethodFilesSchema, api.DescribeParams{Entry: s.entry.Name}, &res); err != nil {
		return err
	}
	s.warnOfFiles(res.Described)
	p, err := s.loc.WriteSchema(storeloc.SchemaFile, res.Schema)
	if err != nil {
		return err
	}
	ofPackages, err := s.loc.WriteSchema(storeloc.PackageSchemaFile, res.PackageSchema)
	if err != nil {
		return err
	}
	pkgs, err := s.listAll(ctx, kinds.APIVersion, kinds.Package)
	if err != nil {
		return err
	}
	if s.env.doc != nil {
		return s.print(map[string]string{"schema": validText(p), "packageSchema": validText(ofPackages)})
	}
	const line = "# yaml-language-server: $schema="
	say(s.env.Stdout, "%s\n", msg(msgSchemaWritten, p, s.entry.Name, line+storeloc.MetaFolder+"/"+storeloc.SchemaFile))
	for _, o := range pkgs.Items {
		source, _ := o.Status["source"].(string)
		if !strings.HasPrefix(source, ".") {
			continue // It is not a folder near the workspace.
		}
		rel, err := filepath.Rel(filepath.Join(s.loc.Workspace, source), ofPackages)
		if err != nil {
			return err
		}
		say(s.env.Stdout, "%s\n", msg(msgSchemaOfPackage, ofPackages, source, line+filepath.ToSlash(rel)))
	}
	return nil
}
