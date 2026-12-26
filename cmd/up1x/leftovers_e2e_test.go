package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/daemon"
)

func TestADryRunOfACompositionMakesNoRun(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\npackages: [../../plugins/exec, ./pkgs/app]\napps: { shop: {} }\n")
	w.write("pkgs/app/up1x-package.yaml", "package: { name: app, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n")
	w.write("pkgs/app/defs/app.yaml", `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: apps.app.example.com }
spec:
  group: app.example.com
  names: { kind: App, plural: apps, singular: app }
  shorthand: apps
  owner: { compose: true }
  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object } } }]
  actions: [{ name: go, calls: [{ id: it, child: cmd, action: run }] }]
  compose:
    - id: cmd
      template: { apiVersion: exec.up1x.dev/v1alpha1, kind: Command, spec: { argv: [echo, a] } }
`)
	w.must("trust")
	w.must("apply")
	runs := w.runs()
	if r := w.up1x(nil, "run", "app/shop", "go", "--dry-run"); r.code != 2 || !strings.Contains(r.stderr, "NotSupported") || !strings.Contains(r.stderr, "Composition") {
		t.Errorf("run --dry-run = %d %q, want 2 and that it is not supported", r.code, r.stderr)
	}
	a := w.agent("--action-tools").request("tools/call", `,"name":"app_go","arguments":{"up1x_target":"shop","up1x_dry_run":true}`)
	if got := a.Result.StructuredContent.Error.Reason; !a.Result.IsError || got != "NotSupported" {
		t.Errorf("app_go with up1x_dry_run = %+v, want NotSupported", a.Result)
	}
	if got := w.runs(); got != runs {
		t.Errorf("%d Runs after what was refused, want still %d", got, runs)
	}
}

func TestDoctorNotesWhatOnlyTheStoreHolds(t *testing.T) {
	t.Parallel()
	w := started(t)
	before := w.up1x(nil, "doctor")
	w.agent().apply(`{"apiVersion":"exec.up1x.dev/v1alpha1","kind":"Command","metadata":{"name":"bye"},"spec":{"argv":["echo","bye"]}}`)
	r := w.up1x(nil, "doctor")
	const note = "note: Command/bye is only in the store: no file of the workspace declares it; copy it into a file with up1x get command/bye -o yaml\n"
	if strings.Contains(before.stdout, "only in the store") || !strings.Contains(r.stdout, note) || r.code != before.code {
		t.Errorf("doctor = %d %q, and %d %q before; want the note, and the same exit code", r.code, r.stdout, before.code, before.stdout)
	}
}

// processes is a workspace with the Service web, a process, and the Command hello.
func processes(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\npackages: [../../plugins/exec, ../../plugins/runtime]\n"+
		"commands: { hello: { argv: [echo, hello] } }\nservices: { web: { backend: process, command: [sleep, \"3600\"] } }\n")
	w.must("trust")
	w.must("apply")
	return w
}

func TestExplainShowsTheOutputsWhereOthersReadThem(t *testing.T) {
	t.Parallel()
	w := processes(t)
	for arg, wants := range map[string][]string{
		"service.status":              {"FIELD: status.outputs <object>", `${refs["service/<name>"].status.outputs}`, "\n  host <string>\n"},
		"service.status.outputs":      {"FIELD: status.outputs <object>", "\n  log <string>\n"},
		"service.status.outputs.host": {"FIELD: status.outputs.host <string>", `${refs["service/<name>"].status.outputs.host}`},
	} {
		out := w.must("explain", arg).stdout
		for _, want := range wants {
			if !strings.Contains(out, want) {
				t.Errorf("explain %s printed\n%s\nwant %q", arg, out, want)
			}
		}
	}
	if r := w.up1x(nil, "explain", "service.status.host"); r.code != 2 {
		t.Errorf("explain service.status.host = %d %q, want 2, as nothing is there", r.code, r.stdout)
	}
}

func TestLogsOfAnObjectSaysWhereItsProgramWrites(t *testing.T) {
	t.Parallel()
	w := processes(t)
	outputs, _ := w.object("service/web")["status"].(map[string]any)["outputs"].(map[string]any)
	file, _ := outputs["log"].(string)
	if file == "" {
		t.Fatalf("outputs = %v, want the log file", outputs)
	}
	for arg, want := range map[string]string{
		"service/web":   "what the program of Service/web writes is in " + file,
		"command/hello": "up1x logs shows the log of a Run, not of Command/hello",
		"service/wbe":   "did you mean service/web?",
	} {
		if r := w.up1x(nil, "logs", arg); r.code != 2 || !strings.Contains(r.stderr, want) {
			t.Errorf("logs %s = %d %q, want 2 with %q", arg, r.code, r.stderr, want)
		}
	}
	run := runName(t, w.must("run", "command/hello").stderr)
	if r := w.must("logs", "run/"+run); r.stdout != "hello\n" {
		t.Errorf("logs of a Run = %q", r.stdout)
	}
}

func TestTheLogOfTheKernelStartsAnewOnceItIsLarge(t *testing.T) {
	t.Parallel()
	w := started(t)
	loc, err := w.location()
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(loc.Dir, daemon.LogFile)
	for size, moves := range map[int64]bool{10 << 20: false, 10<<20 + 1: true} {
		w.stopKernel()
		if err := os.Truncate(log, size); err != nil {
			t.Fatal(err)
		}
		w.must("status")
		now, err := os.Stat(log)
		if err != nil {
			t.Fatal(err)
		}
		old, err := os.Stat(log + ".1")
		if moved := err == nil && old.Size() == size && now.Size() < size; moved != moves {
			t.Errorf("a log of %d bytes: moved %t, want %t", size, moved, moves)
		}
		if err := os.Rename(log, log+".seen"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(log, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if moves {
			if err := os.Rename(log+".1", log+".seen"); err != nil {
				t.Fatal(err)
			}
		}
	}
}
