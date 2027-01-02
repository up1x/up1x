package main

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
)

var (
	agoTime    = regexp.MustCompile(`\b[0-9]+[smhd] ago\b`)
	askedByMe  = regexp.MustCompile(`user:[^, ]+, AGO *`)
	shortReply = regexp.MustCompile(`(up1x approve) [0-9a-f]{8}\b`)
)

// standing returns what up1x status prints, without what differs each time.
func (w *world) standing() string {
	w.t.Helper()
	text := agoTime.ReplaceAllString(w.must("status").stdout, "AGO")
	text = askedByMe.ReplaceAllString(text, "ME, AGO  ")
	text = shortReply.ReplaceAllString(steady(text), "$1 ID")
	return strings.ReplaceAll(text, w.ws, "DIR")
}

// failedOf returns the part of what up1x status printed about what failed.
func failedOf(text string) string {
	_, part, _ := strings.Cut(text, "✗ failed last time\n")
	part, _, _ = strings.Cut(part, "\n\n")
	return part
}

func TestStatusShowsWhatATriggerRanAndFailedUntilItSucceeds(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: clock }\n"+
		"policies:\n  - { name: tick-runs-freely, kind: Command, action: run, allow: true }\n"+
		"commands:\n  backup: { argv: [sh, backup.sh] }\n"+
		"sources:\n  tick: { type: cron, schedule: \"* * * * * *\", timezone: UTC }\n"+
		"triggers:\n  nightly: { source: source/tick, run: [{ target: command/backup, action: run }] }\n")
	w.write("backup.sh", "exit 7\n")
	w.must("apply")
	line := regexp.MustCompile(`(?m)^      command/backup +trigger/nightly, \d+s ago +(up1x logs [0-9a-f]{8})\n      exit code 7$`)
	var command []string
	if !eventually(func() bool { command = line.FindStringSubmatch(w.must("status").stdout); return command != nil }) {
		t.Fatalf("status = %s\nwant what the Trigger ran", w.must("status").stdout)
	}
	w.must(strings.Fields(command[1])[1:]...)
	w.write("backup.sh", "exit 0\n")
	if !eventually(func() bool { return !strings.Contains(w.must("status").stdout, "failed last time") }) {
		t.Errorf("status = %s\nwant nothing that failed once it succeeded", w.must("status").stdout)
	}
}

func TestStatusShowsAWorkflowThatFailedOnceAndWhere(t *testing.T) {
	t.Parallel()
	w := withShips(t)
	w.write("send.sh", fullDisk)
	w.up1x(nil, "run", "outer")
	w.up1x(nil, "run", "outer", "--dry-run")
	w.up1x(nil, "run", "deploy/prod", "ship", "--with", "version=2")
	const summary = `
  commands    tell  test
  deploys     prod  test
  hosts       local
  workflows   inner  outer  release
`
	want := `ship  DIR, kernel running

  ✗ failed last time
      deploy/prod ship        ME, AGO  up1x logs ID
      send: exit code 1
      workflow/outer          ME, AGO  up1x logs ID
      whole: staging: send: exit code 1
` + summary
	if got := w.standing(); got != want {
		t.Errorf("status =\n%s\nwant\n%s", got, want)
	}
	// Each command that it prints works.
	for _, m := range regexp.MustCompile(`up1x logs [0-9a-f]+`).FindAllString(w.must("status").stdout, -1) {
		if r := w.must(strings.Fields(m)[1:]...); !strings.Contains(r.stdout+r.stderr, "disk full") {
			t.Errorf("%s = %q %q", m, r.stdout, r.stderr)
		}
	}
	w.env = append(w.env, "LC_ALL=C")
	ascii := strings.Replace(want, "✗ ", "", 1)
	if got := w.standing(); got != ascii {
		t.Errorf("status with LC_ALL=C =\n%s\nwant\n%s", got, ascii)
	}
	if err := os.WriteFile(w.ws+"/send.sh", []byte("echo sent\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.must("run", "outer")
	w.must("run", "deploy/prod", "ship", "--with", "version=2")
	if got, want := w.standing(), "ship  DIR, kernel running\n"+summary; got != want {
		t.Errorf("status =\n%s\nwant\n%s", got, want)
	}
}

func TestStatusTellsNothingOfAnObjectThatIsGone(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	const rest = "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/deploy]\ncommands:\n  fine: { argv: [echo, fine] }\n"
	w.write("pkgs/deploy/up1x-package.yaml", shipPackage+strings.Replace(fmt.Sprintf(cachePackage, "{}"), "  actions:\n", "  actions:\n"+
		"    - { name: check, traits: { reversibility: reversible }, steps: [{ target: host/local, action: exec, with: { argv: [\"false\"] } }] }\n", 1))
	w.write("apply.sh", "")
	w.write("up1x.yaml", rest+"  backup: { argv: [\"false\"] }\ncaches: { web: {} }\npolicies: [{ name: ask, kind: Cache, action: remove, approve: owner }]\n")
	w.must("apply")
	w.up1x(nil, "run", "backup")
	w.up1x(nil, "run", "cache/web", "check")
	if got := failedOf(w.standing()); strings.Count(got, "up1x logs ID") != 2 {
		t.Fatalf("failed last time are\n%s\nwant both Runs", got)
	}
	// The Command goes at once, and the Cache once the Run that deletes it is approved.
	w.write("up1x.yaml", rest+"policies: [{ name: ask, kind: Cache, action: remove, approve: owner }]\n")
	if r := w.up1x(nil, "apply"); r.code != 4 {
		t.Fatalf("apply = %d %q %q, want the delete of the Cache to ask", r.code, r.stdout, r.stderr)
	}
	if got := failedOf(w.standing()); !strings.HasPrefix(got, "      cache/web check ") || strings.Contains(got, "command/") {
		t.Errorf("failed last time are\n%s\nwant the Run on the object that is still there alone", got)
	}
	if doc := w.must("status", "-o", "json").stdout; strings.Count(doc, `"next":"up1x logs `) != 1 || strings.Contains(doc, "command/backup") {
		t.Errorf("status -o json = %s, want the Run on the Cache alone", doc)
	}
	if runs := w.must("get", "runs").stdout; !strings.Contains(runs, "command/backup") {
		t.Errorf("get runs =\n%s\nwant the Run on the Command that is gone too", runs)
	}
}

func TestStatusCountsWhatFailedBeyondTen(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	entry := "up1x: 1\nproject: { name: many }\ncommands:\n"
	for i := range 22 {
		entry += fmt.Sprintf("  c%02d: { argv: [\"false\"] }\n", i)
	}
	w.write("up1x.yaml", entry)
	w.must("apply")
	for i := range 12 {
		if r := w.up1x(nil, "run", fmt.Sprintf("c%02d", i)); r.code != 1 {
			t.Fatalf("run = %d %q", r.code, r.stderr)
		}
	}
	text := w.must("status").stdout
	failed := failedOf(text)
	if strings.Count(failed, "up1x logs ") != 10 || !strings.HasPrefix(failed, "      command/c11 ") || strings.Contains(failed, "/c01") ||
		!strings.HasSuffix(failed, "\n      and 2 more: up1x status -o json") {
		t.Errorf("status =\n%s\nwant the last ten, the newest first, and how many more", text)
	}
	if !strings.Contains(text, "  c18  c19  and 2 more\n") || strings.Contains(text, "c20") {
		t.Errorf("status =\n%s\nwant 20 names and how many more", text)
	}
	if doc := w.must("status", "-o", "json").stdout; strings.Count(doc, `"next":"up1x logs `) != 12 {
		t.Errorf("status -o json = %s, want all twelve", doc)
	}
}
