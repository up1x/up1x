package cli

import (
	"context"
	"encoding/json/jsontext"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/up1x/up1x/cmd/up1x/internal/outcome"
	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/check"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/sudoers"
	"github.com/up1x/up1x/kernel/value"
	"github.com/up1x/up1x/kernel/yamlval"
)

// cmdExpand writes the objects that the files of the workspace declare, each
// in full, as the documents of one file, and then the Definitions of its local
// Packages. It never writes a file itself.
func cmdExpand(ctx context.Context, s *session, f *flags) error {
	var raw jsontext.Value
	if err := s.call(ctx, api.MethodExpand, api.ExpandParams{Entry: s.entry.Name}, &raw); err != nil {
		return err
	}
	if f.output != "" {
		return s.printRaw(raw)
	}
	var res struct {
		Objects     []any `json:"objects"`
		Definitions []any `json:"definitions"`
	}
	if err := value.Unmarshal(raw, &res); err != nil {
		return err
	}
	for i, o := range append(res.Objects, res.Definitions...) {
		if i > 0 {
			say(s.env.Stdout, "---\n")
		}
		if err := s.printYAML(o); err != nil {
			return err
		}
	}
	return nil
}

// cmdCheck writes what the checks find in the files and the store of the
// workspace, and how many. An error among them is a validation error.
func cmdCheck(ctx context.Context, s *session, f *flags) error {
	layer, err := s.layer(f)
	if err != nil {
		return err
	}
	var res api.CheckResult
	if err := s.call(ctx, api.MethodCheck, api.CheckParams{Entry: s.entry.Name, Layer: layer, NoLayer: f.noLayer}, &res); err != nil {
		return err
	}
	errs := 0
	for _, x := range res.Findings {
		if x.Level == check.LevelError {
			errs++
		}
	}
	if f.output != "" {
		if err := s.print(res); err != nil {
			return err
		}
	} else {
		s.printFindings(ctx, res.Findings, errs)
	}
	if errs > 0 {
		return &exitError{code: ExitUsage}
	}
	return nil
}

// printFindings writes each of found with what to do about it and, for an error, its line in the
// file, and then how many there are, errs of them errors.
func (s *session) printFindings(ctx context.Context, found []check.Finding, errs int) {
	lines, shown := s.excerpts(), false
	for _, x := range found {
		if shown {
			say(s.env.Stdout, "\n")
		}
		s.listed, shown = true, false
		c, text := signWarning, x.Message
		if x.Level == check.LevelError {
			c = signFailed
		}
		if x.Object != "" && !strings.Contains(text, x.Object) {
			text = x.Object + ": " + text
		}
		for _, name := range append([]string{x.Object}, x.Related...) {
			if kind, of, ok := strings.Cut(name, "/"); ok {
				text = strings.ReplaceAll(text, name, outcome.Target(kind, of))
			}
		}
		pos := yamlval.Position{File: x.File, Line: x.Line, Column: x.Column}
		text = s.env.signs(located{pos, text}.line() + " (" + sudoers.Printable(x.Code) + ")")
		mark := s.env.signText(c)
		say(s.env.Stdout, "%s%s\n", s.sign(c), strings.TrimPrefix(wrapped(mark+" "+text), mark))
		if m := thenCommand.FindStringSubmatch(x.Suggestion); m != nil {
			printHints(s, "  ", [][2]string{{m[1] + ":", s.env.signs(sudoers.Printable(m[2]))}})
		} else if x.Suggestion != "" {
			say(s.env.Stdout, "  %s\n", s.env.signs(sudoers.Printable(x.Suggestion)))
		}
		if x.Level == check.LevelError {
			shown = lines.print(ctx, s.env.Stdout, pos)
		}
	}
	s.gap()
	c, parts := signSucceeded, []string{msg(msgNoErrors)}
	if errs > 0 {
		c, parts = signFailed, []string{counted(errs, msgError)}
	}
	if n := len(found) - errs; n > 0 {
		parts = append(parts, counted(n, msgWarning))
	}
	say(s.env.Stdout, "%s %s\n", s.sign(c), strings.Join(parts, ", "))
}

// counted returns n and the message id, a word that gets an s unless n is 1.
func counted(n int, id string) string {
	if n == 1 {
		return "1 " + msg(id)
	}
	return sprintf("%d %ss", n, msg(id))
}

// thenCommand matches a suggestion that ends with the command for it.
var thenCommand = regexp.MustCompile(`^(.+) with (up1x [^,;:]+)$`)

// mostLine is how wide a line is before wrapped breaks it.
const mostLine = 80

// wrapped returns text in lines of at most mostLine characters, where it has spaces for that, each
// but the first with an indent.
func wrapped(text string) string {
	var b strings.Builder
	n := 0
	for i, w := range strings.Split(text, " ") {
		size := utf8.RuneCountInString(w)
		switch {
		case i == 0:
		case n+1+size > mostLine:
			b.WriteString("\n  ")
			n = 2
		default:
			b.WriteString(" ")
			n++
		}
		b.WriteString(w)
		n += size
	}
	return b.String()
}

// rendered writes what the kernel rendered of the object ref names, as YAML
// unless -o says otherwise.
func (s *session) rendered(ctx context.Context, ref api.Ref) error {
	var raw jsontext.Value
	if err := s.call(ctx, api.MethodGet, api.GetParams{Ref: ref, Subresource: api.SubRendered}, &raw); err != nil {
		return err
	}
	return s.printRaw(raw)
}

// watchLimit bounds a watch, which ends when the user stops it: a call
// without a deadline would get a short one.
const watchLimit = 10 * 365 * 24 * time.Hour

// watch writes each change of the objects of the kind k, or of the one called
// name, from now on until ctx ends. Without all, its lines leave out the steps of Runs.
func (s *session) watch(ctx context.Context, k *api.KindInfo, name string, all bool) error {
	// The changes follow the list, so none is missed once the head of the
	// table is written.
	list, err := s.listAll(ctx, k.APIVersion, k.Names.Kind)
	if err != nil {
		return err
	}
	if name != "" {
		// A name that is mistyped would wait for ever.
		if err := s.call(ctx, api.MethodGet, api.GetParams{APIVersion: k.APIVersion, Kind: k.Names.Kind, Name: name}, nil); err != nil {
			return err
		}
	}
	if s.env.doc != nil {
		s.env.doc.streams = true
	}
	// The event of a deletion does not tell whether that was a step.
	hidden := map[string]bool{}
	for _, o := range list.Items {
		if !all && isStep(o) {
			hidden[o.Metadata.Name] = true
		}
	}
	t := tableOf(k, list.Items)
	// An object that is made later may be the first with the condition.
	t.ready = t.ready || k.Lifecycle.Converge != ""
	head := append([]string{"EVENT"}, t.head()...)
	widths := make([]int, len(head))
	widths[0] = len("MODIFIED")
	c, err := s.dial(ctx, jsonrpc.HandlerFunc(func(_ context.Context, method string, params jsontext.Value) (any, error) {
		var ev api.WatchEvent
		if method != api.MethodWatchEvent {
			return nil, jsonrpc.NewError(jsonrpc.CodeMethodNotFound, "", "method "+method+" not found")
		}
		if err := value.Unmarshal(params, &ev); err != nil {
			return nil, err
		}
		if name != "" && ev.Key.Name != name {
			return nil, nil
		}
		if s.env.doc != nil {
			return nil, s.env.doc.write(params)
		}
		o := object.Object{Kind: ev.Key.Kind, Metadata: object.Meta{Name: ev.Key.Name}}
		if ev.Object != nil {
			o = *ev.Object
		}
		if !all && isStep(o) {
			hidden[o.Metadata.Name] = true
		}
		if hidden[o.Metadata.Name] {
			return nil, nil
		}
		printAligned(s.env.Stdout, [][]string{append([]string{ev.Type}, t.row(o)...)}, widths)
		return nil, nil
	}))
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	if !all {
		say(s.env.Stderr, "%s\n", msg(msgNoStepsShown))
	}
	printAligned(s.env.Stdout, [][]string{head}, widths)
	wctx, cancel := context.WithTimeout(ctx, watchLimit)
	defer cancel()
	err = c.Call(wctx, api.MethodWatch, api.WatchParams{APIVersion: k.APIVersion, Kind: k.Names.Kind, ResourceVersion: list.ResourceVersion}, nil)
	if ctx.Err() != nil {
		// The user stopped it.
		return nil
	}
	return err
}
