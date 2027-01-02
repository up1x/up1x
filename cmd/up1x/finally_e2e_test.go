package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// archives is a workspace of the kind Archive, whose action pack leaves the encrypted
// archive alone behind, never the plain one, and that encrypts with the script encrypt.
func archives(t *testing.T, encrypt string) *world {
	t.Helper()
	w := newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/archive]\n"+
		"policies: [{ name: free, kind: [Archive, Host], action: [pack, exec], allow: true }]\narchives: { site: { folder: site } }\n")
	w.write("pkgs/archive/up1x-package.yaml", `package: { name: archive, version: 1.0.0 }
---
apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: archives.archive.example.com }
spec:
  group: archive.example.com
  names: { kind: Archive, plural: archives }
  shorthand: archives
  owner: { compose: true }
  versions:
    - { name: v1, schema: { spec: { type: object, required: [folder], properties: { folder: { type: string } } } } }
  actions:
    - name: pack
      steps:
        - { name: tar, target: host/local, action: exec, with: { argv: [tar, -cf, plain.tar, "${self.spec.folder}"] } }
        - { name: encrypt, target: host/local, action: exec, with: { argv: [sh, encrypt.sh] } }
        - { name: say, target: host/local, action: exec, with: { argv: [echo, packed] } }
      finally:
        - { name: clean, target: host/local, action: exec, with: { argv: [rm, plain.tar] } }
`)
	w.write("encrypt.sh", encrypt)
	w.write("site/index.html", "hello\n")
	w.must("apply")
	return w
}

// wantNoPlain checks that the plain archive is gone.
func (w *world) wantNoPlain() {
	w.t.Helper()
	if _, err := os.Stat(filepath.Join(w.ws, "plain.tar")); !os.IsNotExist(err) {
		w.t.Errorf("the plain archive: %v, want it gone", err)
	}
}

func TestAPlainArchiveIsGoneWhenItsEncryptionFailed(t *testing.T) {
	t.Parallel()
	w := archives(t, "test -f plain.tar && exit 7\n")
	r := w.up1x(nil, "run", "archive/site", "pack")
	if r.code != 1 || !strings.Contains(r.stderr, "  ✗ encrypt ") || !strings.Contains(r.stderr, "  ✓ clean ") ||
		!strings.Contains(r.stderr, "failed at encrypt after ") || !strings.Contains(r.stderr, "  start over:     up1x run retry "+w.runName(r.stderr)+" --from-start\n") || strings.Contains(r.stderr, "✓ say") {
		t.Errorf("run = %d %q, want it to fail at encrypt and to clean up", r.code, r.stderr)
	}
	w.wantNoPlain()
	if r := w.up1x(nil, "run", "retry", w.runName(r.stderr)); r.code == 0 || !strings.Contains(r.stderr, "--from-start") {
		t.Errorf("run retry = %d %q, want it refused with --from-start", r.code, r.stderr)
	}
}

// packing runs pack until encrypt, which writes its PID into the file pid, runs, and returns
// the PID, the Run, and what gives the end of the command.
func (w *world) packing() (pid int, run string, end <-chan result) {
	w.t.Helper()
	ch := make(chan result, 1)
	go func() { ch <- w.up1x(nil, "run", "archive/site", "pack") }()
	if !eventually(func() bool {
		data, _ := os.ReadFile(filepath.Join(w.ws, "pid"))
		pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		return pid != 0
	}) {
		w.t.Fatal("encrypt does not run")
	}
	if err := os.Remove(filepath.Join(w.ws, "pid")); err != nil {
		w.t.Fatal(err)
	}
	return pid, runNameOf(w.lastRunOf("site")), ch
}

func TestACancelStopsTheProgramOfAStepAndCleansUp(t *testing.T) {
	t.Parallel()
	w := archives(t, "echo $$ >pid.new; mv pid.new pid; exec sleep 600\n")
	pid, run, end := w.packing()
	if r := w.must("cancel", "run/"+run); !strings.Contains(r.stdout, "requested; it ends once the step that runs stopped and its finally steps, if any, ran") {
		t.Errorf("cancel said %q, want that the finally steps still run", r.stdout)
	}
	// The command that follows the Run shows how it cleans up.
	r := <-end
	if r.code != 6 || !strings.Contains(r.stderr, " cancelled\n  - say ") || !strings.Contains(r.stderr, "  ✓ clean ") || strings.Contains(r.stderr, "✓ say") {
		t.Errorf("run = %d %q, want it Cancelled once it cleaned up", r.code, r.stderr)
	}
	if err := syscall.Kill(pid, 0); err == nil {
		t.Error("the program of the step runs on")
	}
	w.wantNoPlain()

	_, run, end = w.packing()
	got := w.agent().call("up1x_cancel", `{"up1x_target":"run/`+run+`"}`)
	if got.Status.Phase != "Cancelled" || len(got.Steps) != 3 || got.Steps[2].Step != "clean" || got.Steps[2].Phase != "Succeeded" {
		t.Errorf("up1x_cancel = %+v, want the Run Cancelled, with the step that cleaned up", got)
	}
	<-end
	w.wantNoPlain()
}

func TestAKernelThatIsKilledDuringAStepIsFollowedByOneThatCleansUp(t *testing.T) {
	t.Parallel()
	w := archives(t, "echo $$ >pid.new; mv pid.new pid; exec sleep 600\n")
	_, run, end := w.packing()
	if err := syscall.Kill(w.kernelPID(), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	<-end
	step := ""
	if !eventually(func() bool {
		for _, r := range w.runsOf("local", "exec") {
			if phaseOf(r) == "AwaitingInput" {
				step = runNameOf(r)
			}
		}
		return step != ""
	}) {
		t.Fatal("the step that was cut off does not await a person")
	}
	w.answer(w.inputs(step)[0].name, "assume-failed")
	if !eventually(func() bool { return phaseOf(w.object("run/"+run)) == "Failed" }) {
		t.Fatalf("the Run = %v, want it Failed", w.object("run/" + run)["status"])
	}
	w.wantNoPlain()
	if n := len(w.runsOf("local", "exec")); n != 3 {
		t.Errorf("%d steps ran, want tar, encrypt and clean, each once", n)
	}
}
