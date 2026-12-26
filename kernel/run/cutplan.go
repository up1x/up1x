package run

import (
	"fmt"
	"maps"

	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/value"
)

const (
	// maxPlanSpecs is the most that the specs and the inputs in a summary of intent
	// take together, as JSON, so that the Inputs of a Run fit a message.
	maxPlanSpecs = 256 << 10
	// leastText is the shortest start of a text that still tells something.
	leastText = 64
)

// cutPlan returns plan, what an approval is about, with the specs and the inputs that a
// summary of intent holds, those of the target and those of the nodes of its tree,
// shortened when they take more than maxPlanSpecs together: each text of them to its
// start, as long as fits. A shortened spec has specCut beside it, and inputs inputsCut.
func cutPlan(plan map[string]any) (map[string]any, error) {
	out := maps.Clone(plan)
	holders := []map[string]any{out}
	if nodes, ok := plan["nodes"].([]any); ok {
		cut := make([]any, len(nodes))
		for i, n := range nodes {
			cut[i] = n
			if m, ok := n.(map[string]any); ok {
				m = maps.Clone(m)
				cut[i], holders = m, append(holders, m)
			}
		}
		out["nodes"] = cut
	}
	var specs []*cutSpec
	total, short := 0, 0
	for _, h := range holders {
		for _, field := range []string{"spec", "inputs"} {
			if h[field] == nil {
				continue
			}
			s := &cutSpec{holder: h, field: field, whole: h[field]}
			var err error
			if s.size, err = sizeOf(s.whole); err != nil {
				return nil, err
			}
			if s.short, err = sizeOf(cutTexts(value.Clone(s.whole), leastText)); err != nil {
				return nil, err
			}
			specs = append(specs, s)
			total += s.size
			short += s.short
		}
	}
	if total <= maxPlanSpecs {
		return plan, nil
	}
	// One of so many values that no cut makes it fit its share only tells its size.
	if short > maxPlanSpecs {
		share := maxPlanSpecs / len(specs)
		for _, s := range specs {
			if s.short > share {
				s.whole = fmt.Sprintf("up1x: %d bytes of %s are too much to show here", s.size, s.field)
			}
		}
	}
	return out, fit(specs)
}

// cutSpec is a spec, or inputs, that cutPlan shortens: the field of holder, whole as it
// was, of size bytes as JSON, and of short bytes with each text at its shortest.
type cutSpec struct {
	holder      map[string]any
	field       string
	whole       any
	size, short int
}

// fit shortens the texts of specs to the longest start with which they take at most
// maxPlanSpecs bytes together, or to the shortest one.
func fit(specs []*cutSpec) error {
	for least, most, at := leastText, maxPlanSpecs, leastText; least <= most; at = (least + most) / 2 {
		cuts, sizes, total := make([]any, len(specs)), make([]int, len(specs)), 0
		for i, s := range specs {
			cuts[i] = cutTexts(value.Clone(s.whole), at)
			var err error
			if sizes[i], err = sizeOf(cuts[i]); err != nil {
				return err
			}
			total += sizes[i]
		}
		if total > maxPlanSpecs && at > leastText {
			most = at - 1
			continue
		}
		least = at + 1
		for i, s := range specs {
			s.holder[s.field] = cuts[i]
			if delete(s.holder, s.field+"Cut"); sizes[i] != s.size {
				s.holder[s.field+"Cut"] = true
			}
		}
	}
	return nil
}

func sizeOf(v any) (int, error) {
	b, err := jcs.Marshal(v)
	return len(b), err
}

// cutTexts returns v with each text of more than most bytes shortened to its start.
func cutTexts(v any, most int) any {
	switch v := v.(type) {
	case string:
		if len(v) <= most {
			return v
		}
		n := characterAt(v, most)
		return fmt.Sprintf("%s\nup1x: %d more bytes are left out here", v[:n], len(v)-n)
	case []any:
		for i := range v {
			v[i] = cutTexts(v[i], most)
		}
	case map[string]any:
		for k := range v {
			v[k] = cutTexts(v[k], most)
		}
	}
	return v
}
