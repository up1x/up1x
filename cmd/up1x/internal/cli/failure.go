package cli

import (
	"cmp"
	"context"
	"errors"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/up1x/up1x/cmd/up1x/internal/outcome"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/sudoers"
	"github.com/up1x/up1x/kernel/value"
	"github.com/up1x/up1x/kernel/yamlval"
)

// mostProblems is how many problems of one error are printed.
const mostProblems = 20

// mark returns c as it begins a line that goes to w, the stdout or the stderr of e.
func (e *Env) mark(w io.Writer, c sign) string {
	if e.styles(w, len(principal.Markers(e.Environ)) > 0) {
		return colored(c.color, e.signText(c))
	}
	return e.signText(c)
}

// fail says text, why the command or a part of it failed.
func (e *Env) fail(text string) {
	say(e.Stderr, "%s %s\n", e.mark(e.Stderr, signFailed), e.signs(text))
}

// located is a problem with where in the files it is written, if that is known.
type located struct {
	pos  yamlval.Position
	text string
}

// report tells why err, if any, ended the command, and returns its exit code. x shows the lines of
// the files that it is about, and nothing says what the command did not do for it.
func report(ctx context.Context, env *Env, x *excerpts, nothing string, err error) int {
	if err == nil {
		return ExitSucceeded
	}
	if _, ok := errors.AsType[*exitError](err); ok {
		return errorCode(err)
	}
	je, _ := errors.AsType[*jsonrpc.Error](err)
	if problems := problemsOf(err); len(problems) == 0 {
		env.fail(errorText(err))
	} else {
		shown := false
		for _, p := range problems[:min(len(problems), mostProblems)] {
			if shown {
				say(env.Stderr, "\n")
			}
			env.fail(p.line())
			shown = x.print(ctx, env.Stderr, p.pos)
		}
		if more := len(problems) - mostProblems; more > 0 {
			say(env.Stderr, "\n  %s\n", msg(msgMoreProblems, more))
		}
		say(env.Stderr, "\n  %s\n", withReason(nothing, je))
	}
	// What the kernel tells about the error, such as the objects that keep
	// another in use, follows as YAML.
	if je != nil && je.Data != nil && je.Data.Details != nil {
		if b, merr := jcs.Marshal(je.Data.Details); merr == nil {
			if v, derr := value.Decode(b); derr == nil && !tellsProblems(je.Message, v) {
				if out, yerr := yamlOf(v); yerr == nil {
					say(env.Stderr, "%s", out)
				}
			}
		}
	}
	return errorCode(err)
}

// line returns p as one line that begins with where it is.
func (p located) line() string {
	text := sudoers.Printable(asTyped(p.text))
	if p.pos.File == "" {
		return text
	}
	return sudoers.Printable(p.pos.String()) + "  " + text
}

// aboutObject matches the object that a message is about, as the kernel begins one with it.
var aboutObject = regexp.MustCompile(`^([A-Z][A-Za-z0-9]*)/([a-z0-9][-a-z0-9.]*): `)

// asTyped returns text with the object that it is about as a person names it.
func asTyped(text string) string {
	if m := aboutObject.FindStringSubmatch(text); m != nil {
		return outcome.Target(m[1], m[2]) + text[len(m[0])-len(": "):]
	}
	return text
}

// placed matches a message that begins with its place in a file.
var placed = regexp.MustCompile(`(?s)^([^\s:][^:\n]*):(\d+):(\d+): (.*)$`)

// problemsOf returns the problems that err lists, or the one that it is when it begins with its
// place, and nil for any other.
func problemsOf(err error) (out []located) {
	if ue, ok := errors.AsType[*usageError](err); ok {
		for _, p := range ue.problems {
			out = append(out, located{p.Pos, p.Msg})
		}
		return out
	}
	je, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok {
		return nil
	}
	if je.Data != nil {
		// Details of another form than these list no problems.
		var files apply.ProblemDetails
		if convert(je.Data.Details, &files) == nil {
			for _, p := range files.Problems {
				out = append(out, located{yamlval.Position{File: p.File, Line: p.Line, Column: p.Column}, p.Message})
			}
		}
		var stored apply.InvalidDetails
		if convert(je.Data.Details, &stored) == nil {
			for _, o := range stored.Objects {
				for _, p := range o.Problems {
					text := o.Target.Kind + "/" + o.Target.Name + ": " + p.Message
					if p.Field != "" {
						text = o.Target.Kind + "/" + o.Target.Name + ": " + p.Field + ": " + p.Message
					}
					out = append(out, located{yamlval.Position{File: p.File, Line: p.Line, Column: p.Column}, text})
				}
			}
		}
		if slices.ContainsFunc(out, func(p located) bool { return p.pos.File != "" }) {
			return out
		}
	}
	m := placed.FindStringSubmatch(je.Message)
	if m == nil {
		return nil
	}
	line, _ := strconv.Atoi(m[2])
	column, _ := strconv.Atoi(m[3])
	return []located{{yamlval.Position{File: m[1], Line: line, Column: column}, m[4]}}
}

// tellsProblems reports whether text, the message of an error, holds all that details
// tell: the problems that they list, and nothing else than what each is about.
func tellsProblems(text string, details any) bool {
	d, _ := details.(map[string]any)
	list, _ := d["problems"].([]any)
	return len(list) > 0 && !slices.ContainsFunc(list, func(p any) bool {
		m, _ := p.(map[string]any)
		msg, ok := m["message"].(string)
		return !ok || !strings.Contains(text, msg)
	})
}

// withReason returns text with the reason of je, if there is one, behind it.
func withReason(text string, je *jsonrpc.Error) string {
	if je == nil {
		return text
	}
	return text + " (" + sudoers.Printable(cmp.Or(je.Reason(), je.Code.String())) + ")"
}

// errorText returns the text of err. One of the kernel may quote an object, so nothing in it
// controls the terminal or makes another line. Its code is only in the document of -o.
func errorText(err error) string {
	je, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok {
		return err.Error()
	}
	return withReason(sudoers.Printable(strings.Replace(err.Error(), je.Error(), je.Message, 1)), je)
}

// printableLines is sudoers.Printable of each line of text.
func printableLines(text string) string {
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		lines[i] = sudoers.Printable(l)
	}
	return strings.Join(lines, "\n")
}
