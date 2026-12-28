package main

import (
	"strings"
	"testing"
)

func TestAWorkspaceWhoseFileDoesNotLoadIsReadAndGoesOnOnceItIsFixed(t *testing.T) {
	t.Parallel()
	w, declare := serviceWorld(t, "web", "    backend: process\n")
	if r := w.up1x(nil, "get", "services"); r.code == 0 || !strings.Contains(r.stderr, "has not been applied yet; run up1x apply") {
		t.Errorf("get before the first apply = %d %s, want that there is none", r.code, r.stderr)
	}
	w.must("trust")
	w.must("apply")
	w.startedTimes(1)

	declare("    backend: process\n    env: { A: [ }\n")
	w.stopKernel()
	const where = "up1x.yaml:7:"
	for _, args := range [][]string{{"get", "services"}, {"get", "service/web"}, {"status"}, {"history", "service/web"}} {
		if r := w.must(args...); strings.TrimSpace(r.stdout) == "" || strings.Count(r.stderr, "may be old") != 1 || !strings.Contains(r.stderr, where) {
			t.Errorf("up1x %s =\n%s\n%s\nwant what is stored and one warning that names %s", strings.Join(args, " "), r.stdout, r.stderr, where)
		}
	}
	if out := w.must("status").stdout; !strings.Contains(out, "Service") {
		t.Errorf("status =\n%s\nwant the Service", out)
	}
	if r := w.up1x(nil, "stop", "service/web"); r.code == 0 || !strings.Contains(r.stderr, where) {
		t.Errorf("stop = %d %s, want it refused with %s", r.code, r.stderr, where)
	}

	// The kernel that did not load the file takes it as soon as it is fixed.
	declare("    backend: process\n")
	if r := w.must("stop", "service/web"); strings.Contains(r.stderr, "may be old") {
		t.Errorf("stop once the file is fixed warns: %s", r.stderr)
	}
	if got := w.readyReason("service/web"); got != "False Suspended" {
		t.Errorf("web is %q, want it stopped", got)
	}
	w.must("start", "service/web")

	// A Package that no apply installed is not used, and the files say so.
	for name, content := range notes {
		w.write(name, content)
	}
	w.write("up1x.yaml", strings.Replace(w.entry(), "services:", "packages: [./pkgs/notes]\nservices:", 1))
	w.stopKernel()
	w.must("get", "services")
	if r := w.up1x(nil, "run", "service/web"); r.code == 0 || !strings.Contains(r.stderr, "run up1x apply") {
		t.Errorf("run with a new Package in the files = %d %s, want it to say to apply", r.code, r.stderr)
	}
	if r := w.up1x(nil, "doctor"); !strings.Contains(r.stdout, "run up1x apply") {
		t.Errorf("doctor =\n%s\nwant why nothing is installed", r.stdout)
	}
}
