package cli

import (
	"bytes"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/ids"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
)

// tableText returns the table of objs, whose columns have two spaces or more
// between them, with a single bar there.
func tableText(k *api.KindInfo, objs ...object.Object) string {
	var out bytes.Buffer
	printObjects(&session{env: &Env{Stdout: &out}}, k, objs)
	return regexp.MustCompile(` {2,}`).ReplaceAllString(out.String(), "|")
}

func service(name string, spec map[string]any, conditions ...any) object.Object {
	o := object.Object{Kind: "Service", Metadata: object.Meta{Name: name, UID: ids.New()}, Spec: spec}
	if len(conditions) > 0 {
		o.Status = map[string]any{"conditions": conditions}
	}
	return o
}

var serviceKind = &api.KindInfo{Names: kinds.Names{Kind: "Service"}, Columns: []kinds.Column{
	{Name: "Image", Path: ".spec.image"}, {Name: "Ports", Path: ".spec.ports"}, {Name: "Build", Path: ".spec.build"},
}}

func TestATableHasTheColumnsOfItsKindReadyAndTheAge(t *testing.T) {
	t.Parallel()
	got := tableText(
		serviceKind,
		service("web", map[string]any{"image": "nginx", "ports": []any{"8080:80", "127.0.0.1:9:9"}}, map[string]any{"type": "Other", "status": "False"}, map[string]any{"type": "Ready", "status": "True"}),
		service("db", map[string]any{"build": map[string]any{"context": "."}}, map[string]any{"type": "Ready", "status": "False"}),
		service("new", nil),
	)
	want := "NAME|IMAGE|PORTS|BUILD|READY|CREATED\n" +
		"web|nginx|8080:80,127.0.0.1:9:9|-|True|0s ago\n" +
		"db|-|-|{\"context\":\".\"}|False|0s ago\n" +
		"new|-|-|-|-|0s ago\n"
	if got != want {
		t.Errorf("table =\n%s\nwant\n%s", got, want)
	}
}

func TestATableOfObjectsWithoutTheConditionReadyDoesNotTellIt(t *testing.T) {
	t.Parallel()
	run := object.Object{Kind: kinds.Run, Metadata: object.Meta{Name: ids.New(), UID: ids.New()}, Status: map[string]any{"conditions": []any{map[string]any{"type": "WaitingForLock", "status": "True"}}}}
	if got := tableText(&api.KindInfo{}, run); strings.Contains(got, "READY") {
		t.Errorf("table = %q, want no READY", got)
	}
}

func TestATableOfRunsNamesWhatAskedForThem(t *testing.T) {
	t.Parallel()
	run := func(phase, onBehalfOf string) object.Object {
		spec := map[string]any{"target": map[string]any{"kind": "Deploy", "name": "test"}, "action": "ship", "principal": "user:dev"}
		if onBehalfOf != "" {
			spec["onBehalfOf"] = onBehalfOf
		}
		return object.Object{Kind: kinds.Run, Metadata: object.Meta{Name: ids.New()}, Spec: spec, Status: map[string]any{
			"phase": phase, "startedAt": "2026-12-01T10:00:00Z", "finishedAt": "2026-12-01T10:00:03.61Z",
		}}
	}
	got := tableText(
		&api.KindInfo{APIVersion: kinds.APIVersion, Names: kinds.Names{Kind: kinds.Run}},
		run("Succeeded", ""), run("Failed", "trigger.events.up1x.dev/nightly"), run("AwaitingInput", "service/web"), object.Object{Kind: kinds.Run, Metadata: object.Meta{Name: ids.New()}},
	)
	want := "RUN|TARGET|ACTION|PHASE|BY|WHEN|TOOK\n" +
		"ID|deploy/test|ship|Succeeded|user:dev|0s ago|3.6s\n" +
		"ID|deploy/test|ship|Failed|trigger/nightly|0s ago|3.6s\n" +
		"ID|deploy/test|ship|AwaitingInput|service/web|0s ago|-\n" +
		"ID|-|-|-|-|0s ago|-\n"
	if got = regexp.MustCompile(`(?m)^[0-9a-f]{8}`).ReplaceAllString(got, "ID"); got != want {
		t.Errorf("table =\n%s\nwant\n%s", got, want)
	}
}

func TestATimeToComeIsTold(t *testing.T) {
	t.Parallel()
	for d, want := range map[time.Duration]string{50*time.Hour + time.Minute: "in 2d", -3 * time.Hour: "3h ago"} {
		if got := when(time.Now().Add(d)); got != want {
			t.Errorf("when of %v from now = %q, want %q", d, got, want)
		}
	}
}

func TestNothingInATableOfObjectsControlsTheTerminal(t *testing.T) {
	t.Parallel()
	const evil = "x\x1b[2J\r\ny\u202e"
	got := tableText(
		&api.KindInfo{Columns: append(serviceKind.Columns, kinds.Column{Name: "evil\x1b[31m", Path: ".spec.none"})},
		service(evil, map[string]any{"image": evil, "ports": []any{evil}, "build": map[string]any{"context": evil}}, map[string]any{"type": "Ready", "status": evil}),
	)
	if strings.ContainsAny(got, "\x1b\r\u202e") || strings.Count(got, "\n") != 2 {
		t.Errorf("table = %q, want two lines without control characters", got)
	}
}

func TestAnAgeHasOneUnit(t *testing.T) {
	t.Parallel()
	for d, want := range map[time.Duration]string{
		-time.Hour: "0s", 59 * time.Second: "59s", time.Minute: "1m", 59*time.Minute + 59*time.Second: "59m",
		5*time.Hour + 59*time.Minute: "5h", 24 * time.Hour: "1d", 12*24*time.Hour + time.Hour: "12d", 500 * 24 * time.Hour: "500d",
	} {
		if got := shortDuration(d); got != want {
			t.Errorf("shortDuration(%v) = %s, want %s", d, got, want)
		}
	}
}

func TestATableNeverChangesTheRowsItIsGiven(t *testing.T) {
	t.Parallel()
	rows := [][]string{{"NAME", "WHAT"}, {"a", "two\nlines\tand \x1b[31mred"}}
	was := [][]string{slices.Clone(rows[0]), slices.Clone(rows[1])}
	for range 2 {
		var out bytes.Buffer
		printRows(&out, rows)
		if strings.Count(out.String(), "\n") != 2 || strings.ContainsAny(out.String(), "\t\x1b") {
			t.Errorf("printed %q, want two lines without control characters", out.String())
		}
	}
	if !slices.EqualFunc(rows, was, slices.Equal[[]string]) {
		t.Errorf("the rows are now %q, want %q", rows, was)
	}
}
