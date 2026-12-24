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
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/secret"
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
	e.approveInput(name, 0)
}

// approveInput approves the Input i of the Run named name and moves it on.
func (e *execEnv) approveInput(name string, i int) {
	e.t.Helper()
	ctx := e.t.Context()
	if err := e.store.Tx(ctx, func(tx *store.Tx) error {
		_, err := run.Answer(ctx, tx, run.AnswerRequest{
			Input: fmt.Sprintf("%s-%d", name, i), By: principal.User("budi"), Surface: principal.CLI,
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
	// What a surface reads of the Input and the Run holds no content of
	// the blobs.
	shown, err := json.Marshal([]any{in.Record.Object, e.get(name).Record.Object})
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

// What the dry run registered is still masked once the Run is approved: the
// action may read it back from its planRef.
func TestASecretOfTheDryRunStaysMaskedInTheApprovedRun(t *testing.T) {
	e := newExecEnv(t)
	e.start()
	const token = "tok-derived-0123456789"
	for tell, phase := range map[string]kinds.Phase{"output": kinds.PhaseSucceeded, "fail": kinds.PhaseFailed} {
		name, _ := savedPlanRun(t, e, "m-"+tell, "login "+token, map[string]any{"mask": token, "tell": tell})
		e.approve(name)
		c := e.awaitPhase(name, phase)
		entries, _, err := e.store.ReadLog(t.Context(), c.Record.Object.Metadata.UID, 0, 100, 0)
		if err != nil {
			t.Fatal(err)
		}
		var log strings.Builder
		for _, en := range entries {
			log.Write(en.Data)
		}
		if log.String() != "login ***\n" {
			t.Errorf("%s: log = %q, want the token masked", tell, log.String())
		}
		if tell == "output" && c.Status.Outputs["plan"] != "login ***" {
			t.Errorf("outputs = %v, want the token masked", c.Status.Outputs)
		}
		if tell == "fail" && (c.Status.Error == nil || c.Status.Error.Message != "login ***") {
			t.Errorf("error = %+v, want the token masked", c.Status.Error)
		}
	}
}

func TestTheMaskOfARunThatIsNotApprovedGoes(t *testing.T) {
	e := newExecEnv(t)
	e.start()
	for how, end := range map[string]func(tx *store.Tx, name string) error{
		"rejected": func(tx *store.Tx, name string) error {
			_, err := run.Answer(t.Context(), tx, run.AnswerRequest{
				Input: name + "-0", By: principal.User("budi"), Surface: principal.CLI, Value: kinds.AnswerReject, Owner: "budi", Now: time.Now(),
			})
			return err
		},
		"expired": func(tx *store.Tx, _ string) error {
			_, err := run.ExpireInputs(t.Context(), tx, time.Now().Add(30*24*time.Hour))
			return err
		},
		"cancelled": nil,
	} {
		name, _ := savedPlanRun(t, e, "m-"+how, savedPlan, map[string]any{"mask": "tok-derived-0123456789"})
		if !e.invoker.HasMask(name) {
			t.Errorf("%s: a Run that awaits its approval has lost its mask", how)
		}
		if end == nil {
			if _, err := e.executor.Cancel(t.Context(), name); err != nil {
				t.Fatal(err)
			}
		} else {
			if err := e.store.Tx(t.Context(), func(tx *store.Tx) error { return end(tx, name) }); err != nil {
				t.Fatal(err)
			}
			e.executor.Submit(name)
		}
		for deadline := time.Now().Add(patience); e.invoker.HasMask(name); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s: the Run kept its mask", how)
			}
		}
		if p := e.get(name).Status.Phase; !p.Final() {
			t.Errorf("%s: the Run is %s", how, p)
		}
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
	shown, err := json.Marshal(c.Record.Object)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(shown, []byte("hunter2")) || bytes.Contains(shown, []byte(base64.StdEncoding.EncodeToString([]byte(savedPlan)))) {
		t.Error("the Run shows the content of its planRef")
	}
}

// planFile writes content to a file of its own and returns its path.
func planFile(t *testing.T, content string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "plan")
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

// wantNoSensitiveBlob fails unless the Run named name keeps no sensitive
// blob with the digest of content.
func (e *execEnv) wantNoSensitiveBlob(name, content string) {
	e.t.Helper()
	uid := e.get(name).Record.Object.Metadata.UID
	d := secret.BlobDigest([]byte(content)).Digest
	if _, _, err := e.store.SensitiveBlob(e.t.Context(), uid, d); !errors.Is(err, store.ErrNotFound) {
		e.t.Errorf("run %s keeps the sensitive blob %s: %v", name, d, err)
	}
}

func TestARunThatEndsWhileItsPluginPlansKeepsNothingOfThePlan(t *testing.T) {
	e := newExecEnv(t)
	e.start()
	wait := filepath.Join(t.TempDir(), "go")
	name := e.submit(e.machine("m1", ""), "diffed", runOptions{inputs: map[string]any{
		"do": "savedplan", "file": planFile(t, savedPlan), "wait": wait,
	}})
	deadline := time.Now().Add(patience)
	for {
		if _, err := os.Stat(wait + ".started"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the plugin was never asked for a plan")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// The Run ends while the plugin plans; the plugin plans on.
	if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		c, err := run.Get(t.Context(), tx, name)
		if err != nil {
			return err
		}
		if err := c.Advance(run.Cancel, "", "cancelled", time.Now()); err != nil {
			return err
		}
		return c.Save(t.Context(), tx)
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wait, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e.awaitIdle()
	e.awaitPhase(name, kinds.PhaseCancelled)
	e.wantNoSensitiveBlob(name, savedPlan)
}

func TestARunCancelledWhileItsPluginPlansIsCancelledAtOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, do string }{
		{"the plugin stops", "hang"},
		{"the plugin plans on", "savedplan"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newExecEnv(t)
			e.start()
			wait := filepath.Join(t.TempDir(), "go")
			m := e.machine("m1", "")
			file := wait
			if tc.do == "savedplan" {
				file = planFile(t, savedPlan)
			}
			name := e.submit(m, "diffed", runOptions{inputs: map[string]any{"do": tc.do, "file": file, "wait": wait}})
			e.waitFor(wait + ".started")
			inst, err := e.plugins.Get(t.Context(), "machines")
			if err != nil {
				t.Fatal(err)
			}
			if c, err := e.executor.Cancel(t.Context(), name); err != nil || c.Status.Phase != kinds.PhaseCancelled {
				t.Fatalf("Cancel = %s, %v, want the Run Cancelled", c.Status.Phase, err)
			}
			e.touch(wait)
			e.awaitIdle()
			// The Executor goes on once the plugin has ended the plan.
			e.awaitPhase(e.submit(m, "run", runOptions{}), kinds.PhaseSucceeded)
			if got, want := e.phases(name), []string{"Pending", "Cancelled/Cancelled"}; !slices.Equal(got, want) {
				t.Errorf("audit = %v, want %v", got, want)
			}
			if _, err := e.store.Get(t.Context(), object.Key{APIVersion: kinds.APIVersion, Kind: kinds.Input, Namespace: object.DefaultNamespace, Name: name + "-0"}); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("the Input of its approval: %v, want none", err)
			}
			e.wantNoSensitiveBlob(name, savedPlan)
			if again, err := e.plugins.Get(t.Context(), "machines"); err != nil || again != inst {
				t.Errorf("the plugin was killed (%v)", err)
			}
		})
	}
}

func TestTheSensitiveBlobsOfARunGoWhenItIsCancelled(t *testing.T) {
	e := newExecEnv(t)
	e.start()
	name, _ := savedPlanRun(t, e, "m1", savedPlan, nil)
	uid := e.get(name).Record.Object.Metadata.UID
	digest := run.ApprovedPlanDigest(e.input(name + "-0").Spec.Plan)
	if _, _, err := e.store.SensitiveBlob(t.Context(), uid, digest); err != nil {
		t.Fatalf("the planRef of a Run awaiting approval: %v", err)
	}
	if _, err := e.executor.Cancel(t.Context(), name); err != nil {
		t.Fatal(err)
	}
	e.awaitPhase(name, kinds.PhaseCancelled)
	e.wantNoSensitiveBlob(name, savedPlan)
}

func TestABlobNotMarkedSensitiveThatHoldsASecretIsKeptSealed(t *testing.T) {
	e := newExecEnv(t)
	e.start()
	const token = "tok-plan-0123456789"
	holding := "user=budi token=" + token
	name, _ := savedPlanRun(t, e, "m1", savedPlan, map[string]any{"mask": token, "plain": holding})
	uid := e.get(name).Record.Object.Metadata.UID
	blobs, _ := e.input(name + "-0").Spec.Plan["blobs"].([]any)
	if len(blobs) != 1 {
		t.Fatalf("blobs = %v", blobs)
	}
	b := blobs[0].(map[string]any)
	want := secret.BlobDigest([]byte(holding))
	if b["digest"] != want.Digest || b["sensitive"] != true {
		t.Errorf("blob = %v, want %s kept sensitive, with the digest of what the plugin gave", b, want.Digest)
	}
	if _, _, err := e.store.SensitiveBlob(t.Context(), uid, want.Digest); err != nil {
		t.Errorf("the blob is not sealed: %v", err)
	}
	if _, ok, err := e.store.HasBlobRef(t.Context(), uid, want.Digest); err != nil || ok {
		t.Errorf("the blob is also a plain blob: %v, %v", ok, err)
	}
	if _, err := e.store.GetBlob(t.Context(), want.Digest, 0, 0); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the store keeps the blob in the clear: %v", err)
	}
}

func TestABlobWithoutSecretsIsAPlainBlobOfTheRun(t *testing.T) {
	e := newExecEnv(t)
	e.start()
	name, _ := savedPlanRun(t, e, "m1", savedPlan, map[string]any{"plain": "just a note"})
	uid := e.get(name).Record.Object.Metadata.UID
	d := secret.BlobDigest([]byte("just a note")).Digest
	if _, ok, err := e.store.HasBlobRef(t.Context(), uid, d); err != nil || !ok {
		t.Errorf("the plain blob is not a blob of the Run: %v, %v", ok, err)
	}
}

func TestAnEmptyPlanRefIsReadAsEmpty(t *testing.T) {
	e := newExecEnv(t)
	e.start()
	name, _ := savedPlanRun(t, e, "m1", "", nil)
	e.approve(name)
	c := e.awaitPhase(name, kinds.PhaseSucceeded)
	if sum := sha256.Sum256(nil); c.Status.Outputs["sha256"] != hex.EncodeToString(sum[:]) {
		t.Errorf("outputs = %v, want the empty plan", c.Status.Outputs)
	}
}

func TestADryRunNeverCarriesAnApprovedPlan(t *testing.T) {
	e := newExecEnv(t)
	e.start()
	name, _ := savedPlanRun(t, e, "m1", savedPlan, nil)
	if w := e.input(name + "-0").Spec.Plan["warnings"]; w != nil {
		t.Errorf("the dry run for the approval got %v", w)
	}
	e.approve(name)
	e.awaitPhase(name, kinds.PhaseSucceeded)
	dry := e.submit(e.machine("m2", ""), "diffed", runOptions{dryRun: true, inputs: map[string]any{"do": "savedplan", "file": planFile(t, savedPlan)}})
	if w := e.awaitPhase(dry, kinds.PhaseSucceeded).Status.Plan["warnings"]; w != nil {
		t.Errorf("the dry run got %v", w)
	}
}
