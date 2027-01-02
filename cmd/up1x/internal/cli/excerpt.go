package cli

import (
	"context"
	"encoding/json/jsontext"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/text/width"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/manifest"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/packages"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/sudoers"
	"github.com/up1x/up1x/kernel/userconfig"
	"github.com/up1x/up1x/kernel/value"
	"github.com/up1x/up1x/kernel/workspace"
	"github.com/up1x/up1x/kernel/yamlval"
	"github.com/up1x/up1x/spec"
)

const (
	// mostExcerpt is how many characters of a line of a file are shown, and aheadExcerpt
	// how many of them at most are before the one that it is shown for.
	mostExcerpt, aheadExcerpt = 100, 60
	// mostFile is the size of the largest file of which a line is shown.
	mostFile = 4 << 20
)

// excerpts shows lines of the files of a workspace on this machine. A nil one shows none, as
// for the files of a server.
type excerpts struct {
	env *Env
	// dir is the folder that the names of the files are relative to, and entry the entry file
	// of the workspace, empty when the file is of no workspace.
	dir, entry string
	cfg        *userconfig.Config
	// cat has the kinds that the files may use, once a line was asked for.
	cat *catalog.Catalog
	// metadata describes the metadata of an object, once cat is set.
	metadata schema.Node
}

// excerpts shows the lines of the files of the workspace of s.
func (s *session) excerpts() *excerpts {
	if s.remote != nil {
		return nil
	}
	return &excerpts{env: s.env, dir: s.entry.Dir, entry: s.entry.Name, cfg: s.cfg}
}

// print writes to w the line of pos with a mark below what is there, and reports whether it did.
// It does not when the file is not as the kernel read it, and when the line has a sensitive
// field or may have one.
func (x *excerpts) print(ctx context.Context, w io.Writer, pos yamlval.Position) bool {
	line, ok := x.line(ctx, pos)
	if !ok {
		return false
	}
	// This changes no number of characters, which the column counts.
	text := []rune(strings.TrimRight(x.env.signs(sudoers.Printable(line)), " "))
	at := pos.Column - 1
	if at < 0 || at > len(text) {
		return false
	}
	from, to, before, after := 0, len(text), "", ""
	if len(text) > mostExcerpt {
		from = max(0, min(at-aheadExcerpt, len(text)-mostExcerpt))
		to = min(len(text), from+mostExcerpt)
		if from > 0 {
			before = "..."
		}
		if to < len(text) {
			after = "..."
		}
	}
	end := min(to, at+tokenLength(text[at:]))
	say(w, "\n%6d | %s%s%s\n", pos.Line, before, string(text[from:to]), after)
	say(w, "%6s | %s%s\n", "", strings.Repeat(" ", len(before)+cells(text[from:at])), strings.Repeat("^", max(1, cells(text[at:end]))))
	return true
}

// cells returns how many cells of a terminal text takes.
func cells(text []rune) (n int) {
	for _, r := range text {
		switch k := width.LookupRune(r).Kind(); {
		case unicode.In(r, unicode.Mn, unicode.Me):
		case k == width.EastAsianWide || k == width.EastAsianFullwidth:
			n += 2
		default:
			n++
		}
	}
	return n
}

// tokenLength returns how many characters the key or the value has that text begins with.
func tokenLength(text []rune) int {
	for i, r := range text {
		switch {
		case text[0] == '"' || text[0] == '\'':
			if i > 0 && r == text[0] {
				return i + 1
			}
		case strings.ContainsRune(" ,]}", r), r == ':' && (i+1 == len(text) || text[i+1] == ' '):
			return max(1, i)
		}
	}
	return len(text)
}

// line returns the line of pos when it may be shown.
func (x *excerpts) line(ctx context.Context, pos yamlval.Position) (string, bool) {
	if x == nil || pos.Line < 1 {
		return "", false
	}
	path := filepath.FromSlash(pos.File)
	if !filepath.IsAbs(path) {
		path = filepath.Join(x.dir, path)
	}
	// What was written since the command started may not be what the kernel read.
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() || info.Size() > mostFile || info.ModTime().After(x.env.started) {
		return "", false
	}
	data, err := os.ReadFile(path) //nolint:gosec // The kernel, or the command, just read the file.
	if err != nil {
		return "", false
	}
	text := strings.ReplaceAll(strings.TrimPrefix(string(data), "\ufeff"), "\r\n", "\n")
	if strings.ContainsAny(text, "\r\u0085\u2028\u2029") {
		return "", false // YAML counts a line for each of these.
	}
	lines := strings.Split(text, "\n")
	docs, err := yamlval.Parse(pos.File, data)
	if err != nil || pos.Line > len(lines) {
		return "", false
	}
	x.load(ctx)
	if x.cat == nil {
		return "", false
	}
	var h hiding
	for i := range docs {
		h.doc = &docs[i]
		x.document(&h)
	}
	return lines[pos.Line-1], !h.covers(lines, pos.Line)
}

// load fills in the kinds that the files of the workspace may use: those of up1x alone, when the
// files or the Packages that they name do not load.
func (x *excerpts) load(ctx context.Context) {
	if x.cat != nil {
		return
	}
	bundled, err := packages.LoadBundled(ctx, x.env.Bundles, x.env.Version, x.env.Build)
	if err != nil {
		return
	}
	project, ok := specOf(kinds.Project)
	if !ok {
		return
	}
	x.metadata = project.Property("").Property("").Property("metadata")
	if x.cat = x.installed(ctx, bundled); x.cat == nil {
		none := manifest.New(object.Object{APIVersion: kinds.APIVersion, Kind: kinds.Project, Metadata: object.Meta{Name: "none"}}, manifest.Source{})
		x.cat, _, _ = catalog.Install(&none, bundled, x.cfg)
	}
}

// installed returns the kinds as the files of the workspace are now, or nil. It fetches nothing.
func (x *excerpts) installed(ctx context.Context, bundled []*packages.Package) *catalog.Catalog {
	if x.entry == "" {
		return nil
	}
	root, err := os.OpenRoot(x.dir)
	if err != nil {
		return nil
	}
	defer func() { _ = root.Close() }()
	files, err := workspace.Load(root, x.entry)
	if err != nil {
		return nil
	}
	top, err := packages.Root(ctx, x.dir)
	if err != nil {
		return nil
	}
	own, err := packages.Load(ctx, &files.Project, x.dir, top, packages.Options{Offline: true})
	if err != nil {
		return nil
	}
	cat, _, err := catalog.Install(&files.Project, slices.Concat(bundled, own), x.cfg)
	if err != nil {
		return nil
	}
	return cat
}

// specOf returns what describes the spec of kind, a kind of the kernel. Of a Secret nothing is
// shown, whatever it says.
func specOf(kind string) (schema.Node, bool) {
	if kind == kinds.Secret {
		return schema.Node{}, false
	}
	b, err := spec.KindSchema(kind)
	if err != nil {
		return schema.Node{}, false
	}
	doc, err := value.Decode(b)
	if err != nil {
		return schema.Node{}, false
	}
	s, err := schema.Compile(doc)
	if err != nil {
		return schema.Node{}, false
	}
	return s.Root(), true
}

// hiding collects where the values of a file begin, and which of them are not shown.
type hiding struct {
	doc    *yamlval.Document
	places []place
}

// place is where a value begins, at its key if it has one.
type place struct {
	line, column int
	hidden       bool
}

func (h *hiding) add(ptr string, hidden bool) {
	p := h.doc.Position(ptr)
	h.places = append(h.places, place{p.Line, p.Column, hidden})
}

// onlyKey matches a line with a key whose value is on the lines below it.
var onlyKey = regexp.MustCompile(`^[-\s]*[\w.-]+:\s*$`)

// covers reports whether a value that is not shown is, or may be, on line n of lines. Such a value
// goes on up to the next one, whose line it shares unless that one is the first there.
func (h *hiding) covers(lines []string, n int) bool {
	for _, p := range h.places {
		if !p.hidden {
			continue
		}
		from, to := p.line, math.MaxInt
		if onlyKey.MatchString(lines[from-1]) {
			from++
		}
		next := place{line: math.MaxInt}
		for _, q := range h.places {
			if (q.line > p.line || q.line == p.line && q.column > p.column) && (q.line < next.line || q.line == next.line && q.column < next.column) {
				next = q
			}
		}
		if next.line != math.MaxInt {
			to = next.line
			if strings.Trim(string([]rune(lines[to-1])[:next.column-1]), "- \t") == "" {
				to--
			}
		}
		if from <= n && n <= to {
			return true
		}
	}
	return false
}

// pointerTo returns the pointer of the member name of what ptr points to.
func pointerTo(ptr, name string) string { return string(jsontext.Pointer(ptr).AppendToken(name)) }

// document adds to h the values of its document: a manifest, the short form of a workspace or that
// of a Package. Nothing of any other is shown.
func (x *excerpts) document(h *hiding) {
	v := h.doc.Value
	_, isPackage := v["package"]
	_, isShort := v["up1x"]
	switch {
	case manifest.Is(v):
		x.manifest(h, v)
	case isShort:
		n, _ := specOf(kinds.Project)
		x.short(h, v, "project", n)
	case isPackage:
		n, _ := specOf(kinds.Package)
		x.short(h, v, "package", n)
	default:
		h.add("", true)
	}
}

func (x *excerpts) manifest(h *hiding, v map[string]any) {
	api, _ := v["apiVersion"].(string)
	kind, _ := v["kind"].(string)
	var n schema.Node
	ok := false
	if api == kinds.APIVersion || api == "" && kind == kinds.Definition {
		n, ok = specOf(kind)
	} else if k, err := x.cat.ForObject(api, kind); err == nil && k.Schema != nil {
		n, ok = k.Schema.Root(), true
	}
	if !ok {
		h.add("", true)
		return
	}
	for name, item := range v {
		ptr := pointerTo("", name)
		fields, isMap := item.(map[string]any)
		switch {
		case name == "apiVersion" || name == "kind":
			h.add(ptr, false)
		case name == "metadata":
			x.meta(h, ptr, item)
		case name == "spec" && kind == kinds.Project && isMap:
			h.add(ptr, false)
			x.project(h, ptr, fields, n)
		case name == "spec":
			h.value(ptr, item, n, kind == kinds.Definition)
		default:
			h.add(ptr, true)
		}
	}
}

// meta adds the metadata v at ptr.
func (x *excerpts) meta(h *hiding, ptr string, v any) {
	fields, ok := v.(map[string]any)
	h.add(ptr, !ok)
	for name, item := range fields {
		if at := pointerTo(ptr, name); name == "name" || name == "namespace" {
			h.add(at, false)
		} else {
			h.value(at, item, x.metadata.Property(name), false)
		}
	}
}

// short adds v, the short form of a Project or a Package whose spec n describes and whose name is
// under head.
func (x *excerpts) short(h *hiding, v map[string]any, head string, n schema.Node) {
	rest := map[string]any{}
	for name, item := range v {
		fields, ok := item.(map[string]any)
		switch {
		case name == "up1x":
			h.add(pointerTo("", name), false)
		case name == head && ok:
			h.add(pointerTo("", name), false)
			for field, item := range fields {
				if at := pointerTo(pointerTo("", name), field); field == "name" {
					h.add(at, false)
				} else {
					h.value(at, item, n.Property(field), false)
				}
			}
		default:
			rest[name] = item
		}
	}
	if head == "project" {
		x.project(h, "", rest, n)
		return
	}
	for name, item := range rest {
		h.value(pointerTo("", name), item, n.Property(name), false)
	}
}

// project adds v, fields at ptr of a Project whose spec n describes, with the objects of other
// kinds that they hold.
func (x *excerpts) project(h *hiding, ptr string, v map[string]any, n schema.Node) {
	for name, item := range v {
		at := pointerTo(ptr, name)
		if name == "packages" {
			h.add(at, true) // The address of a Package may hold a password.
			continue
		}
		k, err := x.cat.Shorthand(name)
		objects, ok := item.(map[string]any)
		if err != nil || k.Schema == nil || !ok {
			h.value(at, item, n.Property(name), false)
			continue
		}
		h.add(at, false)
		for name, item := range objects {
			at, n := pointerTo(at, name), k.Schema.Root()
			fields, ok := item.(map[string]any)
			if !ok || n.WithBranches().Flag(catalog.KeywordSensitive) {
				h.value(at, item, n, false)
				continue
			}
			h.add(at, false)
			for name, item := range fields {
				if name == "metadata" {
					x.meta(h, pointerTo(at, name), item)
				} else {
					h.value(pointerTo(at, name), item, n.Property(name), false)
				}
			}
		}
	}
}

// schemaField matches the pointer of a JSON Schema in a Definition, which tells of values and has
// none.
var schemaField = regexp.MustCompile(`^/spec/(schema|versions/\d+/schema|actions/\d+/(inputs|outputs))(/|$)`)

// value adds v at ptr, which n describes, and what is in it. What n says nothing of, such as a field
// whose name is mistyped, may be sensitive too.
func (h *hiding) value(ptr string, v any, n schema.Node, definition bool) {
	n = n.WithBranches()
	hidden := n.Flag(catalog.KeywordSensitive) || !describes(n)
	if definition && schemaField.MatchString(ptr) {
		hidden = false
		switch jsontext.Pointer(ptr).LastToken() {
		case "default", "examples", "const", "enum", "$comment":
			hidden = true
		}
	}
	fields, isMap := v.(map[string]any)
	items, isList := v.([]any)
	if !isMap && !isList && v != nil && holdsSensitive(n, map[string]bool{}) {
		hidden = true
	}
	h.add(ptr, hidden)
	if hidden {
		return
	}
	for name, item := range fields {
		h.value(pointerTo(ptr, name), item, n.Property(name), definition)
	}
	for i, item := range items {
		h.value(pointerTo(ptr, strconv.Itoa(i)), item, n.Item(i), definition)
	}
}

// describes reports whether n says which values there may be.
func describes(n schema.Node) bool {
	return slices.ContainsFunc([]string{"type", "enum", "const", "properties", "items"}, func(k string) bool { return len(n.Keyword(k)) > 0 })
}

// holdsSensitive reports whether n, or what may be in a value that it describes, is sensitive.
// seen has the schemas that were looked at.
func holdsSensitive(n schema.Node, seen map[string]bool) bool {
	n = n.WithBranches()
	key := strings.Join(n.Pointers(), " ")
	if seen[key] {
		return false
	}
	seen[key] = true
	if n.Flag(catalog.KeywordSensitive) || len(n.Keyword("patternProperties")) > 0 {
		return true
	}
	// No property has the empty name, so that is what the others are like.
	for _, name := range append(n.Properties(), "") {
		if holdsSensitive(n.Property(name), seen) {
			return true
		}
	}
	return holdsSensitive(n.Item(math.MaxInt), seen) || holdsSensitive(n.Item(0), seen)
}
