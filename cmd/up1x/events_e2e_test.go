package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/storeloc"
)

// sourceEvents returns the ids of the events of the Source
// named source in the event log, oldest first, once the kernel stopped.
func (w *world) sourceEvents(source string) []string {
	w.t.Helper()
	w.stopKernel()
	loc, err := storeloc.Find(w.ws)
	if err != nil {
		w.t.Fatal(err)
	}
	ctx := context.Background()
	st, err := store.Open(ctx, loc.Database(), store.Options{Workspace: loc.Workspace})
	if err != nil {
		w.t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	evs, _, err := st.EventsAfter(ctx, 0, source, 1000)
	if err != nil {
		w.t.Fatal(err)
	}
	var out []string
	for _, e := range evs {
		var ev struct {
			ID   string `json:"id"`
			Data struct {
				ScheduledTime string `json:"scheduledTime"`
			} `json:"data"`
		}
		if err := json.Unmarshal(e.JSON, &ev); err != nil {
			w.t.Fatal(err)
		}
		if !strings.HasSuffix(ev.ID, "/"+ev.Data.ScheduledTime) {
			w.t.Errorf("event %s is for %s, want the uid of the Source and its time as its id", ev.ID, ev.Data.ScheduledTime)
		}
		out = append(out, ev.ID)
	}
	return out
}

func TestACronSourceEmitsOnItsScheduleAndARestartedKernelEmitsNothingTwice(t *testing.T) {
	w := newWorld(t)
	root := "up1x: 1\nproject: { name: clock }\npackages: [../../plugins/events]\nsources:\n  tick: "

	cron := root + "{ type: cron, schedule: \"* * * * * *\", timezone: UTC }\n"
	w.write("up1x.yaml", cron)
	w.must("trust")
	w.must("apply")

	// A webhook needs up1x serve, and logtail is not supported yet: the
	// apply refuses both, saying why, once the Package is installed.
	for spec, want := range map[string]string{
		"{ type: webhook }": "needs up1x serve",
		"{ type: logtail }": "logtail is not supported yet",
	} {
		w.write("up1x.yaml", root+spec+"\n")
		if r := w.up1x(nil, "apply"); r.code == 0 || !strings.Contains(r.stderr+r.stdout, want) {
			t.Errorf("apply of %s = %d %q %q, want it refused saying %q", spec, r.code, r.stdout, r.stderr, want)
		}
	}
	w.write("up1x.yaml", cron)
	time.Sleep(3 * time.Second)
	before := w.sourceEvents("tick")
	if len(before) < 2 {
		t.Fatalf("events before the restart = %v, want one a second", before)
	}

	// Any command starts the kernel again, with its sources.
	w.must("get", "source/tick")
	time.Sleep(3 * time.Second)
	after := w.sourceEvents("tick")
	if len(after) <= len(before) {
		t.Fatalf("events after the restart = %v, want more than %v", after, before)
	}
	seen := map[string]bool{}
	for i, id := range after {
		if seen[id] || (i > 0 && id <= after[i-1]) {
			t.Fatalf("events = %v, want each time once and in order", after)
		}
		seen[id] = true
	}
}
