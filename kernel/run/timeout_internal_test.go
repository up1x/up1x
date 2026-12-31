package run

import (
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/render"
)

func TestTheTimeoutOfARunSaysWhereItComesFrom(t *testing.T) {
	t.Parallel()
	const field = "spec.timeout"
	from := kinds.Action{Name: "run", TimeoutFrom: &kinds.TimeoutFrom{Path: field, Max: "24h"}}
	orchestrates := from
	orchestrates.Orchestrates = true
	for name, tt := range map[string]struct {
		action  kinds.Action
		timeout time.Duration
		spec    kinds.RunSpec
		want    string
	}{
		"the default":                  {from, 0, kinds.RunSpec{}, "5m; spec.timeout sets another"},
		"the field":                    {from, 90 * time.Second, kinds.RunSpec{}, "1m30s; spec.timeout sets another"},
		"hours":                        {from, 10 * time.Hour, kinds.RunSpec{}, "10h; spec.timeout sets another"},
		"hours and minutes":            {from, 90 * time.Minute, kinds.RunSpec{}, "1h30m; spec.timeout sets another"},
		"no field":                     {kinds.Action{Name: "run"}, 10 * time.Second, kinds.RunSpec{}, "10s"},
		"the field bounds more":        {orchestrates, time.Minute, kinds.RunSpec{}, "1m"},
		"a step":                       {from, time.Minute, kinds.RunSpec{TimeoutMs: 2000, ParentRun: "p"}, "2s; the step that started it sets another"},
		"a plugin":                     {from, time.Minute, kinds.RunSpec{TimeoutMs: 2000}, "2s; the plugin that started it sets another"},
		"a step that gives more of it": {from, time.Minute, kinds.RunSpec{TimeoutMs: 120000, ParentRun: "p"}, "2m; the step that started it sets another"},
	} {
		tt.spec.Action = "run"
		tg := target{kind: &catalog.Kind{Spec: &kinds.DefinitionSpec{Actions: []kinds.Action{tt.action}}}, action: render.Action{TimeoutMs: tt.timeout.Milliseconds()}}
		var b binding
		b.timeout, b.timeoutBy = timeoutOf(Created{Spec: tt.spec}, tg)
		if got := b.late(""); got != "ran longer than its timeout of "+tt.want {
			t.Errorf("%s: %q, want its timeout of %s", name, got, tt.want)
		}
	}
}
