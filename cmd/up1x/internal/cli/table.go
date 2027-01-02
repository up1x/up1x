package cli

import (
	"cmp"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/up1x/up1x/cmd/up1x/internal/outcome"
	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/ids"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	kernelrun "github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/sudoers"
	"github.com/up1x/up1x/kernel/value"
)

// objectTable is a table of objects of a kind: their names, the columns of the
// kind, whether each is Ready when ready is set, and how long ago it was made.
// That of Runs has columns of its own.
type objectTable struct {
	kind  *api.KindInfo
	ready bool
}

// tableOf returns the table of objs, objects of the kind k. It tells whether
// they are Ready when at least one of them does.
func tableOf(k *api.KindInfo, objs []object.Object) objectTable {
	return objectTable{kind: k, ready: slices.ContainsFunc(objs, func(o object.Object) bool { return isReady(o) != "" })}
}

// runHead are the columns of a table of Runs.
var runHead = []string{"RUN", "TARGET", "ACTION", "PHASE", "BY", "WHEN", "TOOK"}

func isRunKind(k *api.KindInfo) bool {
	return k.APIVersion == kinds.APIVersion && k.Names.Kind == kinds.Run
}

func (t objectTable) head() []string {
	if isRunKind(t.kind) {
		return slices.Clone(runHead)
	}
	head := []string{"NAME"}
	for _, c := range t.kind.Columns {
		head = append(head, strings.ToUpper(c.Name))
	}
	if t.ready {
		head = append(head, "READY")
	}
	return append(head, "CREATED")
}

// row returns the row of o, with - for what o does not have.
func (t objectTable) row(o object.Object) []string {
	if isRunKind(t.kind) {
		return runCells(o)
	}
	name := o.Metadata.Name
	if o.Kind == kinds.Input {
		name = shortID(o.Metadata.Name)
	}
	row := []string{name}
	m, _ := toMap(o) // Without it, there is - in each column.
	for _, c := range t.kind.Columns {
		text := field(m, c.Path)
		if o.Kind == kinds.Input && c.Path == ".spec.runRef" {
			text = shortID(text)
		}
		row = append(row, cmp.Or(text, "-"))
	}
	if t.ready {
		row = append(row, cmp.Or(isReady(o), "-"))
	}
	created := "-"
	if at, ok := ids.Time(o.Metadata.UID); ok {
		created = ago(at)
	}
	return append(row, created)
}

// runCells returns the row of o, a Run, below runHead. Of one that was deleted there is only
// the name.
func runCells(o object.Object) []string {
	var r runObject
	_ = convert(o, &r) // Without it, there is - in each column.
	target, took, made := "", "", ""
	if t := r.Spec.Target; t.Kind != "" {
		target = outcome.Target(t.Kind, t.Name)
	}
	if r.Status.Phase.Final() {
		took = tookOf(r)
	}
	if at, ok := ids.Time(o.Metadata.Name); ok {
		made = ago(at)
	}
	row := []string{shortID(o.Metadata.Name), target, r.Spec.Action, string(r.Status.Phase), askedBy(r), made, took}
	for i, c := range row {
		row[i] = cmp.Or(c, "-")
	}
	return row
}

// askedBy returns who or what asked for the Run r: the object that a plugin made it on behalf
// of, such as trigger/nightly, or else its principal.
func askedBy(r runObject) string { return cmp.Or(outcome.BehalfOf(r.Spec), r.Spec.Principal) }

// isStep reports whether o is a Run that another one made.
func isStep(o object.Object) bool { return o.Metadata.Labels[kernelrun.LabelChildOf] != "" }

// printObjects writes the table of objs, objects of the kind k.
func printObjects(s *session, k *api.KindInfo, objs []object.Object) {
	t := tableOf(k, objs)
	rows := [][]string{t.head()}
	for _, o := range objs {
		rows = append(rows, t.row(o))
	}
	printRows(s.env.Stdout, rows)
}

// isReady returns the status of the condition Ready of o, or nothing when it
// has none.
func isReady(o object.Object) string {
	status, _ := readyOf(o)
	return status
}

// readyOf returns the status of the condition Ready of o and why it has it, its
// message or else its reason, or nothing when it has none.
func readyOf(o object.Object) (status, why string) {
	c := readyCondition(o)
	status, _ = c["status"].(string)
	reason, _ := c["reason"].(string)
	message, _ := c["message"].(string)
	return status, cmp.Or(message, reason)
}

// readyCondition returns the condition Ready of o, or nil when it has none.
func readyCondition(o object.Object) map[string]any {
	list, _ := o.Status["conditions"].([]any)
	for _, c := range list {
		if m, _ := c.(map[string]any); m["type"] == "Ready" {
			return m
		}
	}
	return nil
}

// shortDuration returns d in the largest unit that it fills, such as 3m or 12d.
func shortDuration(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", max(0, int(d.Seconds())))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

// printRows writes rows as a table whose columns are aligned. Nothing in a
// cell controls the terminal.
func printRows(w io.Writer, rows [][]string) {
	printAligned(w, rows, make([]int, len(rows[0])))
}

// printAligned is printRows with columns of at least widths, which it widens
// to those of rows.
func printAligned(w io.Writer, rows [][]string, widths []int) {
	safe := make([][]string, len(rows))
	for n, r := range rows {
		safe[n] = make([]string, len(r))
		for i, c := range r {
			safe[n][i] = sudoers.Printable(c)
			widths[i] = max(widths[i], utf8.RuneCountInString(safe[n][i]))
		}
	}
	for _, r := range safe {
		var b strings.Builder
		for i, c := range r {
			if i > 0 {
				b.WriteString("   ")
			}
			if i < len(r)-1 {
				fmt.Fprintf(&b, "%-*s", widths[i], c)
			} else {
				b.WriteString(c)
			}
		}
		say(w, "%s\n", strings.TrimRight(b.String(), " "))
	}
}

// field returns the value at path, written .spec.image, in the object m.
func field(m map[string]any, path string) string {
	var v any = m
	for part := range strings.SplitSeq(strings.TrimPrefix(path, "."), ".") {
		mm, ok := v.(map[string]any)
		if !ok {
			return ""
		}
		v = mm[part]
	}
	return cellText(v)
}

// cellText returns v as a cell shows it: the elements of an array with commas
// between them, and an object as JSON.
func cellText(v any) string {
	switch v := v.(type) {
	case nil:
		return ""
	case string:
		return v
	case []any:
		parts := make([]string, len(v))
		for i, e := range v {
			parts[i] = cellText(e)
		}
		return strings.Join(parts, ",")
	case map[string]any:
		b, _ := jcs.Marshal(v)
		return string(b)
	default:
		return fmt.Sprint(v)
	}
}

func toMap(o object.Object) (map[string]any, error) {
	b, err := jcs.Marshal(o)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	return m, value.Unmarshal(b, &m)
}
