package run_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// savedPlan is the content of a plan a plugin can run exactly. It holds a
// password, as saved plans of some tools do.
const savedPlan = "resource db { password = \"hunter2-saved-plan\" }"

// savedPlanRun submits a savedplan Run of the action diffed on a new
// machine, with the plan in a file of its own, and waits for its approval.
// It returns the name of the Run and of the file.
func savedPlanRun(t *testing.T, e *execEnv, machine, content string, inputs map[string]any) (string, string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "plan")
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	in := map[string]any{"do": "savedplan", "file": file}
	maps.Copy(in, inputs)
	name := e.submit(e.machine(machine, ""), "diffed", runOptions{inputs: in})
	e.awaitPhase(name, kinds.PhaseAwaitingInput)
	return name, file
}

// approve approves the first Input of the Run named name and moves it on.
func (e *execEnv) approve(name string) {
	e.t.Helper()
	ctx := e.t.Context()
	if err := e.store.Tx(ctx, func(tx *store.Tx) error {
		_, err := run.Answer(ctx, tx, run.AnswerRequest{
			Input: name + "-0", By: principal.User("budi"), Surface: principal.CLI,
			Value: kinds.AnswerApprove, Owner: "budi", Now: time.Now(),
		})
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	e.executor.Submit(name)
}

// storeBytes returns every file of the store as it is on disk.
func (e *execEnv) storeBytes() []byte {
	e.t.Helper()
	var all []byte
	entries, err := os.ReadDir(e.storeDir)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, f := range entries {
		if f.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(e.storeDir, f.Name()))
		if err != nil {
			e.t.Fatal(err)
		}
		all = append(all, b...)
	}
	return all
}

func TestAPlanRefIsKeptSealedAndOnlyItsDigestIsShown(t *testing.T) {
	e := newExecEnv(t)
	e.start()
	blob := filepath.Join(t.TempDir(), "blob")
	if err := os.WriteFile(blob, []byte("sensitive-blob-of-the-plan"), 0o600); err != nil {
		t.Fatal(err)
	}
	name, _ := savedPlanRun(t, e, "m1", savedPlan, map[string]any{"blob": blob})
	in := e.input(name + "-0")
	ref, _ := in.Spec.Plan["planRef"].(map[string]any)
	digest := run.ApprovedPlanDigest(in.Spec.Plan)
	if digest == "" || ref["data"] != nil || len(ref) != 2 {
		t.Fatalf("planRef = %v, want only its digest and size", ref)
	}
	blobs, _ := in.Spec.Plan["blobs"].([]any)
	if len(blobs) != 1 || blobs[0].(map[string]any)["data"] != nil || blobs[0].(map[string]any)["sensitive"] != true {
		t.Errorf("blobs = %v, want one sensitive blob without its content", blobs)
	}
	// What a surface reads of the Input holds no content of the blobs.
	shown, err := json.Marshal(in.Record.Object)
	if err != nil {
		t.Fatal(err)
	}
	for _, secretPart := range []string{"hunter2", "sensitive-blob-of-the-plan", base64.StdEncoding.EncodeToString([]byte(savedPlan))} {
		if bytes.Contains(shown, []byte(secretPart)) {
			t.Errorf("the Input shows %q", secretPart)
		}
	}
	// Nor does the store on disk.
	for _, secretPart := range []string{"hunter2", "sensitive-blob-of-the-plan"} {
		if bytes.Contains(e.storeBytes(), []byte(secretPart)) {
			t.Errorf("the store holds %q in the clear", secretPart)
		}
	}
	// The digest of the planRef binds the Input.
	other, _ := savedPlanRun(t, e, "m2", savedPlan+" ", nil)
	if e.input(other+"-0").Spec.Digest == in.Spec.Digest {
		t.Error("another planRef kept the digest of the Input")
	}
}

func TestAnApprovedRunReadsItsPlanExactlyThroughBlobGet(t *testing.T) {
	e := newExecEnv(t)
	e.start()
	// A plan larger than one blob/get, so it is read in parts.
	content := savedPlan + string(bytes.Repeat([]byte{0, 0xff, 'x'}, 3<<20))
	name, _ := savedPlanRun(t, e, "m1", content, nil)
	digest := run.ApprovedPlanDigest(e.input(name + "-0").Spec.Plan)
	uid := e.get(name).Record.Object.Metadata.UID
	e.approve(name)
	c := e.awaitPhase(name, kinds.PhaseSucceeded)
	if c.Status.Outputs["digest"] != digest {
		t.Errorf("approvedPlan = %v, want %s", c.Status.Outputs["digest"], digest)
	}
	if sum := sha256.Sum256([]byte(content)); c.Status.Outputs["sha256"] != hex.EncodeToString(sum[:]) {
		t.Error("the plan read through blob/get is not the plan of the dry run")
	}
	// The sensitive blobs go once the Run is final.
	if _, _, err := e.store.SensitiveBlob(t.Context(), uid, digest); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the planRef of a final Run: %v, want it gone", err)
	}
}

func TestBlobGetOfABlobOfAnotherRunIsDenied(t *testing.T) {
	e := newExecEnv(t)
	e.start()
	waiting, _ := savedPlanRun(t, e, "m1", "the plan of another run", nil)
	theirs := run.ApprovedPlanDigest(e.input(waiting + "-0").Spec.Plan)
	name, _ := savedPlanRun(t, e, "m2", savedPlan, map[string]any{"digest": theirs})
	e.approve(name)
	c := e.awaitPhase(name, kinds.PhaseSucceeded)
	if fmt.Sprint(c.Status.Outputs["read"]) != fmt.Sprint(int(jsonrpc.CodeDenied)) {
		t.Errorf("blob/get of the blob of another Run = %v, want %d", c.Status.Outputs["read"], jsonrpc.CodeDenied)
	}
}

func TestAPlanThatChangedSinceItsApprovalFailsStale(t *testing.T) {
	e := newExecEnv(t)
	e.start()
	name, file := savedPlanRun(t, e, "m1", savedPlan, nil)
	uid := e.get(name).Record.Object.Metadata.UID
	digest := run.ApprovedPlanDigest(e.input(name + "-0").Spec.Plan)
	// The tool plans again, differently, before the approved Run starts.
	if err := os.WriteFile(file, []byte(savedPlan+" # changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.approve(name)
	c := e.awaitPhase(name, kinds.PhaseFailed)
	if c.Status.Error == nil || c.Status.Error.Code != int(jsonrpc.CodeStale) {
		t.Errorf("error = %+v, want code %d", c.Status.Error, jsonrpc.CodeStale)
	}
	if _, _, err := e.store.SensitiveBlob(t.Context(), uid, digest); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the planRef of a failed Run: %v, want it gone", err)
	}
}

func TestADryRunKeepsOnlyTheAddressOfItsPlanRef(t *testing.T) {
	e := newExecEnv(t)
	e.start()
	file := filepath.Join(t.TempDir(), "plan")
	if err := os.WriteFile(file, []byte(savedPlan), 0o600); err != nil {
		t.Fatal(err)
	}
	name := e.submit(e.machine("m1", ""), "diffed", runOptions{dryRun: true, inputs: map[string]any{"do": "savedplan", "file": file}})
	c := e.awaitPhase(name, kinds.PhaseSucceeded)
	digest := run.ApprovedPlanDigest(c.Status.Plan)
	if digest == "" {
		t.Fatalf("plan = %v, want the address of its planRef", c.Status.Plan)
	}
	if _, _, err := e.store.SensitiveBlob(t.Context(), c.Record.Object.Metadata.UID, digest); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the planRef of a dry run: %v, want it not kept", err)
	}
	if bytes.Contains(e.storeBytes(), []byte("hunter2")) {
		t.Error("the store holds the plan of a dry run in the clear")
	}
}
