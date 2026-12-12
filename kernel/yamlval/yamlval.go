package yamlval

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	yaml "go.yaml.in/yaml/v4"

	"github.com/up1x/up1x/kernel/jcs"
)

// maxDepth is the deepest nesting of mappings and sequences a document may
// have. It is the limit of encoding/json/jsontext, so every document can be
// written as JSON.
const maxDepth = 10000

// Document is one document of a YAML file, in the value model.
type Document struct {
	// Value is the root mapping of the document.
	Value map[string]any

	file string
	root *node
}

// node holds the position of a value and of the values inside it.
type node struct {
	line, column int
	// keys is set for a mapping and items for a sequence.
	keys  map[string]*node
	items []*node
}

// Position returns where the value at the JSON Pointer ptr starts: at its
// key for a member of a mapping, at the item for an element of a sequence,
// and at the root mapping for the empty pointer. For a pointer that names no
// value of the document, such as a field that is missing, it returns the
// position of the deepest value the pointer passes through.
func (d *Document) Position(ptr string) Position {
	at := d.root
	if at == nil {
		return Position{File: d.file}
	}
	if rest, ok := strings.CutPrefix(ptr, "/"); ok {
		for tok := range strings.SplitSeq(rest, "/") {
			next := at.child(strings.ReplaceAll(strings.ReplaceAll(tok, "~1", "/"), "~0", "~"))
			if next == nil {
				break
			}
			at = next
		}
	}
	return Position{File: d.file, Line: at.line, Column: at.column}
}

// ErrorAt returns a problem at the position of the JSON Pointer ptr.
func (d *Document) ErrorAt(ptr, msg string) *Error {
	return &Error{Pos: d.Position(ptr), Msg: msg}
}

// child returns the node of the member or element tok, or nil.
func (n *node) child(tok string) *node {
	if n.keys != nil {
		return n.keys[tok]
	}
	i, err := strconv.Atoi(tok)
	if err != nil || i < 0 || i >= len(n.items) || strconv.Itoa(i) != tok {
		return nil
	}
	return n.items[i]
}

// Parse reads data, the content of the file name, as a stream of YAML
// documents and returns the documents in order. A document that holds
// nothing, or only comments, is left out. The error lists every problem
// found, as an Errors sorted by position.
func Parse(name string, data []byte) ([]Document, error) {
	if line, column, bad := invalidUTF8(data); bad {
		return nil, Errors{{Pos: Position{File: name, Line: line, Column: column}, Msg: "the file is not valid UTF-8"}}
	}
	loader, err := yaml.NewLoader(bytes.NewReader(data), yaml.WithStreamNodes())
	if err != nil {
		return nil, fmt.Errorf("read yaml %s: %w", name, err)
	}
	p := parser{file: name}
	var docs []Document
	for {
		var n yaml.Node
		err := loader.Load(&n)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			p.syntaxError(err)
			break
		}
		if d, ok := p.document(&n); ok {
			docs = append(docs, d)
		}
	}
	if len(p.errs) > 0 {
		p.errs.Sort()
		return nil, p.errs
	}
	return docs, nil
}

// utf8BOM is the byte order mark a UTF-8 file may start with.
const utf8BOM = "\xef\xbb\xbf"

// invalidUTF8 returns the position of the first byte of data that is not
// part of valid UTF-8.
func invalidUTF8(data []byte) (line, column int, bad bool) {
	if utf8.Valid(data) {
		return 0, 0, false
	}
	data = bytes.TrimPrefix(data, []byte(utf8BOM))
	line, column = 1, 1
	for len(data) > 0 {
		r, size := utf8.DecodeRune(data)
		if r == utf8.RuneError && size == 1 {
			return line, column, true
		}
		if r == '\n' {
			line, column = line+1, 1
		} else {
			column++
		}
		data = data[size:]
	}
	return 0, 0, false
}

// parser turns the nodes of one file into the value model and collects the
// problems it finds.
type parser struct {
	file string
	errs Errors
}

func (p *parser) add(n *yaml.Node, msg string) {
	p.errs.Add(Position{File: p.file, Line: n.Line, Column: n.Column}, msg)
}

// syntaxError records an error of the YAML library.
func (p *parser) syntaxError(err error) {
	var le *yaml.LoadError
	if !errors.As(err, &le) {
		p.errs.Add(Position{File: p.file}, err.Error())
		return
	}
	msg := le.Message
	if le.ContextMsg != "" {
		msg = le.ContextMsg + ": " + msg
	}
	p.errs.Add(Position{File: p.file, Line: le.Mark.Line, Column: le.Mark.Column}, msg)
}

// document returns the document n holds, or false for an empty document,
// one that is not a mapping, and the start of a stream.
func (p *parser) document(n *yaml.Node) (Document, bool) {
	if n.Kind == yaml.StreamNode {
		if s := n.Stream; s != nil && (s.Version != nil || len(s.TagDirectives) > 0) {
			p.add(n, "directives (%YAML, %TAG) are not supported")
		}
		return Document{}, false
	}
	if len(n.Content) == 0 || isEmpty(n.Content[0]) {
		return Document{}, false
	}
	root := n.Content[0]
	if root.Kind != yaml.MappingNode {
		p.add(root, "a document must be a mapping")
		return Document{}, false
	}
	at := &node{line: root.Line, column: root.Column}
	v, _ := p.value(root, 0, at).(map[string]any)
	return Document{Value: v, file: p.file, root: at}, true
}

// isEmpty reports whether n is the null scalar of a document that holds
// nothing but comments.
func isEmpty(n *yaml.Node) bool {
	return n.Kind == yaml.ScalarNode && n.Value == "" && n.Style == 0 && n.Anchor == "" && n.Tag != "!"
}

// value returns the value of n, which depth mappings and sequences hold,
// and records the positions inside it in at.
func (p *parser) value(n *yaml.Node, depth int, at *node) any {
	clean := p.properties(n)
	switch n.Kind {
	case yaml.ScalarNode:
		if !clean {
			return nil
		}
		return p.scalar(n)
	case yaml.MappingNode, yaml.SequenceNode:
		if depth >= maxDepth {
			p.add(n, fmt.Sprintf("mappings and sequences are nested deeper than %d", maxDepth))
			return nil
		}
		if n.Kind == yaml.MappingNode {
			return p.mapping(n, depth+1, at)
		}
		return p.sequence(n, depth+1, at)
	case yaml.AliasNode:
		p.add(n, fmt.Sprintf("aliases (*%s) are not supported; write the value in full", n.Value))
		return nil
	default:
		p.add(n, "unexpected YAML node")
		return nil
	}
}

// properties records the anchor and the tag of n, which are not supported,
// and reports whether n has neither.
func (p *parser) properties(n *yaml.Node) bool {
	clean := true
	if n.Anchor != "" {
		p.add(n, fmt.Sprintf("anchors (&%s) are not supported; write the value in full", n.Anchor))
		clean = false
	}
	if n.Style&yaml.TaggedStyle != 0 || n.Tag == "!" {
		msg := fmt.Sprintf("tags (%s) are not supported", n.Tag)
		if n.Kind == yaml.ScalarNode {
			msg += "; quote the value to write a string"
		}
		p.add(n, msg)
		clean = false
	}
	return clean
}

func (p *parser) mapping(n *yaml.Node, depth int, at *node) map[string]any {
	m := make(map[string]any, len(n.Content)/2)
	at.keys = make(map[string]*node, len(n.Content)/2)
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		child := &node{line: k.Line, column: k.Column}
		key, ok := p.key(k)
		if first, dup := at.keys[key]; ok && dup {
			p.add(k, fmt.Sprintf("duplicate key %q; it is first at line %d, column %d", key, first.line, first.column))
			ok = false
		}
		// The value is read even under a bad key, to report its problems too.
		val := p.value(v, depth, child)
		if ok {
			at.keys[key] = child
			m[key] = val
		}
	}
	return m
}

func (p *parser) sequence(n *yaml.Node, depth int, at *node) []any {
	s := make([]any, 0, len(n.Content))
	at.items = make([]*node, 0, len(n.Content))
	for _, item := range n.Content {
		child := &node{line: item.Line, column: item.Column}
		at.items = append(at.items, child)
		s = append(s, p.value(item, depth, child))
	}
	return s
}

// key returns the string of the key k, or false when k is not a key this
// subset of YAML accepts.
func (p *parser) key(k *yaml.Node) (string, bool) {
	switch k.Kind {
	case yaml.ScalarNode:
	case yaml.AliasNode:
		p.add(k, fmt.Sprintf("aliases (*%s) are not supported; write the key in full", k.Value))
		return "", false
	default:
		p.add(k, "a key must be a string; mappings and sequences cannot be keys")
		return "", false
	}
	if !p.properties(k) || !p.validUTF8(k) {
		return "", false
	}
	if plain(k) {
		if err := checkPlainKey(k.Value); err != nil {
			p.add(k, err.Error())
			return "", false
		}
	}
	return k.Value, true
}

// scalar returns the value of a scalar without anchor or tag.
func (p *parser) scalar(n *yaml.Node) any {
	if !p.validUTF8(n) {
		return nil
	}
	if !plain(n) {
		return n.Value
	}
	v, err := readPlain(n.Value)
	if err != nil {
		p.add(n, err.Error())
		return nil
	}
	if num, ok := v.(json.Number); ok {
		if err := jcs.CheckNumber(string(num)); err != nil {
			p.add(n, err.Error())
			return nil
		}
	}
	return v
}

// validUTF8 records a scalar whose text is not valid UTF-8. The YAML library
// already checks its input and its escapes, so this guards the value model
// against a change in the library.
func (p *parser) validUTF8(n *yaml.Node) bool {
	if utf8.ValidString(n.Value) {
		return true
	}
	p.add(n, "the text is not valid UTF-8")
	return false
}

// plain reports whether the scalar n is written without quotes and is not a
// block scalar.
func plain(n *yaml.Node) bool {
	return n.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) == 0
}
