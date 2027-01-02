package cli

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"errors"
	"io"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/value"
)

// document is what a command with -o prints: one document on standard output, which Run
// writes once the command ended, and nothing else.
type document struct {
	format string
	out    io.Writer
	// indent makes the JSON one for a person to read.
	indent bool
	// answer is what the command answers, as JSON, or nil until it has an answer, and exact
	// is set when that is what the API answered, to which nothing is added.
	answer []byte
	exact  bool
	// warnings are what the command warned of.
	warnings []string
	// streams is set while the command writes a document for each thing that happens.
	streams bool
}

// Reasons of the errors that up1x itself gives with -o.
const (
	reasonUsage       = "Usage"
	reasonDenied      = "Denied"
	reasonInterrupted = "Interrupted"
)

// failure is the error that ended a command, as a document has it.
type failure struct {
	Code    jsonrpc.Code `json:"code,omitzero"`
	Reason  string       `json:"reason,omitzero"`
	Message string       `json:"message"`
	Details any          `json:"details,omitzero"`
}

// answering returns e for a command with -o format: whatever it prints goes nowhere but into
// the document, and it asks nothing, as nobody would see the question.
func (e *Env) answering(format string) *Env {
	c := *e
	c.doc = &document{format: format, out: e.Stdout, indent: e.isTerminal(e.Stdout)}
	c.Stdout, c.Stderr, c.Terminal = io.Discard, io.Discard, func() bool { return false }
	return &c
}

// warn keeps text for the warnings of the document, if the command has one.
func (d *document) warn(text string) {
	if d != nil {
		d.warnings = append(d.warnings, text)
	}
}

// note says text, what the user has to know of what the command did or left out, on standard
// output, and with -o among the warnings.
func (e *Env) note(text string) {
	e.doc.warn(text)
	say(e.Stdout, "%s\n", text)
}

// print makes v the answer of a command with -o, to which its warnings are added.
func (e *Env) print(v any) (err error) {
	e.doc.answer, err = jcs.Marshal(v)
	return err
}

// validText returns text, such as the path of a folder, which may hold any bytes, as a
// document can have it.
func validText(text string) string { return strings.ToValidUTF8(text, "\uFFFD") }

// warn warns of text, whose further lines tell what to do.
func (e *Env) warn(text string, more ...string) {
	e.doc.warn(strings.Join(append([]string{text}, more...), "; "))
	say(e.Stderr, "warning: %s\n", text)
	for _, m := range more {
		say(e.Stderr, "  %s\n", m)
	}
}

// end writes the document of a command that err, if any, ended, and returns its exit code.
func (d *document) end(ctx context.Context, err error) int {
	code := ExitSucceeded
	if err != nil {
		code = errorCode(err)
	}
	_, told := errors.AsType[*exitError](err)
	told = err == nil || told && d.answer != nil
	if d.streams && told {
		return code
	}
	raw := d.answer
	if !told || !d.exact {
		var werr error
		if raw, werr = d.whole(ctx, err, told); werr != nil {
			code = cmp.Or(code, ExitFailed)
			raw, _ = jcs.Marshal(map[string]any{"error": failure{Message: validText(werr.Error())}})
		}
	}
	if d.write(raw) != nil {
		code = cmp.Or(code, ExitFailed)
	}
	return code
}

// whole returns the answer with the warnings, and with err unless the answer told it.
func (d *document) whole(ctx context.Context, err error, told bool) ([]byte, error) {
	doc := map[string]any{}
	if d.answer != nil && !d.exact {
		v, derr := value.Decode(d.answer)
		if derr != nil {
			return nil, derr
		}
		doc, _ = v.(map[string]any)
	}
	list, _ := doc["warnings"].([]any)
	for _, w := range d.warnings {
		if w = validText(w); !slices.Contains(list, any(w)) {
			list = append(list, w)
		}
	}
	if len(list) > 0 {
		doc["warnings"] = list
	}
	if !told {
		doc["error"] = failureOf(ctx, err)
	}
	return jcs.Marshal(doc)
}

// failureOf returns what a document tells of err.
func failureOf(ctx context.Context, err error) failure {
	f := failure{Message: err.Error()}
	if je, ok := errors.AsType[*jsonrpc.Error](err); ok {
		f = failure{Code: je.Code, Reason: cmp.Or(je.Reason(), je.Code.String()), Message: je.Message}
		if je.Data != nil {
			f.Details = je.Data.Details
		}
	} else if ue, ok := errors.AsType[*usageError](err); ok {
		f.Code, f.Reason, f.Details = jsonrpc.CodeInvalidParams, reasonUsage, ue.details
	} else if _, ok := errors.AsType[*deniedError](err); ok {
		f.Code, f.Reason = jsonrpc.CodeDenied, reasonDenied
	}
	if ctx.Err() != nil {
		f.Reason = reasonInterrupted
	}
	// An argument or the name of a file may hold any bytes.
	f.Message = validText(f.Message)
	return f
}

// write writes the JSON value raw as -o asks.
func (d *document) write(raw []byte) error {
	if d.format == "yaml" {
		v, err := value.Decode(raw)
		if err != nil {
			return err
		}
		b, err := yamlOf(v)
		if d.streams {
			b = append([]byte("---\n"), b...)
		}
		if err == nil {
			_, err = d.out.Write(b)
		}
		return err
	}
	line := jsontext.Value(slices.Clone(raw))
	if d.indent && !d.streams {
		if err := line.Indent(jsontext.WithIndent("  ")); err != nil {
			return err
		}
	}
	_, err := d.out.Write(append(line, '\n'))
	return err
}

// yamlOf returns v, in the value model, as YAML.
func yamlOf(v any) ([]byte, error) {
	var n yaml.Node
	toNode(&n, v)
	return yaml.Marshal(&n)
}
