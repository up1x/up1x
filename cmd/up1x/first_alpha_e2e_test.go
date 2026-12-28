package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/up1x/up1x/kernel/storeloc"
)

// oldPackages is how the entry file of 0.1.0-alpha.1 lists what is part of up1x now.
const oldPackages = "packages: [exec@^0.1.0-alpha.1, events@^0.1.0-alpha.1, flow@^0.1.0-alpha.1, http@^0.1.0-alpha.1, ./pkgs/lamp]"

// firstAlpha is a world whose workspace and store are those that the released up1x
// 0.1.0-alpha.1 left in testdata/alpha1.
func firstAlpha(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	home := filepath.Dir(w.repo)
	from := filepath.Join("testdata", "alpha1")
	w.ws = filepath.Join(home, "shop")
	copyTree(t, filepath.Join(from, "shop"), w.ws)
	const id = "01a2bd14-8df0-7000-8000-000000000001"
	store := filepath.Join(home, ".up1x", "stores", id)
	copyTree(t, filepath.Join(from, "store"), store)
	for _, dir := range []string{filepath.Join(home, ".up1x"), filepath.Dir(store), store} {
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	w.write(filepath.Join(storeloc.MetaFolder, storeloc.IDFile), id+"\n")
	w.write(filepath.Join(storeloc.MetaFolder, storeloc.StorePathFile), store+"\n")

	// The kernel deletes Runs that ended long ago, which these did not when the store
	// was as old as an upgrade finds it.
	db, err := sql.Open("sqlite", filepath.Join(store, storeloc.DatabaseFile))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.ExecContext(t.Context(), `UPDATE objects SET record = json_set(record, '$.object.status.finishedAt', ?) WHERE kind = 'Run'`,
		time.Now().UTC().Format(time.RFC3339Nano))
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}

	// The lamp of the workspace is one of the test.
	lamp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"lit": true}`)
	}))
	t.Cleanup(lamp.Close)
	w.write("up1x.yaml", strings.Replace(w.entry(), "http://127.0.0.1:8000", lamp.URL, 1))
	return w
}

// keepsWhatItHad fails the test unless the Runs, the logs and the object from the API that
// the store of firstAlpha has are there.
func (w *world) keepsWhatItHad() {
	w.t.Helper()
	for name, log := range map[string]string{"hello": "hello from the first alpha", "check-token": "the token is right", "release": "which cannot be undone"} {
		runs := w.runsOf(name, "run")
		if len(runs) == 0 {
			w.t.Errorf("no Run of %s is left", name)
			continue
		}
		run := runs[0]["metadata"].(map[string]any)["name"].(string)
		if r := w.must("logs", run); !strings.Contains(r.stdout+r.stderr, log) {
			w.t.Errorf("logs of the Run of %s = %q %q, want %q", name, r.stdout, r.stderr, log)
		}
	}
	if argv := fmt.Sprint(w.object("command/from-the-api")["spec"].(map[string]any)["argv"]); argv != "[echo stored through the API]" {
		w.t.Errorf("command/from-the-api has argv %s", argv)
	}
}

func TestAWorkspaceOfTheFirstAlphaGoesOnOnceItsEntryFileListsNoPartOfUp1x(t *testing.T) {
	t.Parallel()
	w := firstAlpha(t)

	// Nothing is lost before the file is corrected.
	w.keepsWhatItHad()
	r := w.up1x(nil, "apply")
	if r.code != 2 {
		t.Errorf("apply = %d, want 2", r.code)
	}
	for item, column := range map[string]int{"exec": 12, "events": 33, "flow": 56, "http": 77} {
		want := fmt.Sprintf("up1x.yaml:3:%d: %s is part of up1x, so it is not listed under packages; remove %q", column, item, item+"@^0.1.0-alpha.1")
		if !strings.Contains(r.stderr, want) {
			t.Errorf("apply printed %q, want %q", r.stderr, want)
		}
	}

	ticks := w.ticks()
	w.write("up1x.yaml", strings.Replace(w.entry(), oldPackages, "packages: [./pkgs/lamp]", 1))
	w.must("apply")
	if _, err := os.Stat(filepath.Join(w.ws, "up1x.lock")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("up1x.lock: %v, want none, as no Package is from git", err)
	}
	if !eventually(func() bool { return w.ticks() > ticks }) {
		t.Errorf("the schedule ran %d times, want it to go on; status: %s", ticks, w.must("status").stdout)
	}
	w.keepsWhatItHad()
	// The value of the Secret is the one that the first alpha sealed.
	if r := w.must("run", "check-token"); r.stdout != "the token is right\n" {
		t.Errorf("run check-token = %q %q, want the value of the Secret", r.stdout, r.stderr)
	}
	// An agent wrote this one, which the store still knows.
	run := awaited(t, w.up1x(nil, "run", "from-the-api"))
	w.must("approve", run)
	if r := w.must("logs", run); r.stdout != "stored through the API\n" {
		t.Errorf("logs of from-the-api = %q %q, want its output", r.stdout, r.stderr)
	}
	if r := w.must("run", "kitchen"); !strings.Contains(r.stdout, "true") {
		t.Errorf("run kitchen = %q %q, want what the lamp answered", r.stdout, r.stderr)
	}
	// All of it holds for the next kernel, which has nothing to say about the update.
	w.stopKernel()
	if r := w.must("run", "hello"); r.stdout != "hello from the first alpha\n" || strings.Contains(r.stderr, "older up1x") {
		t.Errorf("run hello = %q %q, want its output alone", r.stdout, r.stderr)
	}
}

// The up1x before is the one of these tests under another version, or the program that
// UP1X_TEST_ALPHA1 names. The released one would use the keyring of the user and the
// network, so it runs in a container:
//
//	make test-linux TEST='curl -fsSL https://raw.githubusercontent.com/up1x/up1x/main/install.sh | UP1X_VERSION=0.1.0-alpha.1 sh &&
//	  UP1X_TEST_ALPHA1=$$HOME/.local/bin/up1x go test -v -run TestARunOfTheKernelBefore ./cmd/up1x'
func TestARunOfTheKernelBeforeEndsWhenACommandOfTheNewUp1xReplacesIt(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	gate := filepath.Join(t.TempDir(), "gate")
	entry := "up1x: 1\nproject: { name: shop }\ncommands:\n" +
		"  slow: { script: 'touch " + gate + ".started; while [ ! -e " + gate + " ]; do sleep 0.1; done; echo slow is done' }\n" +
		"  asks: { argv: [echo, asked] }\n" +
		"policies: [{ name: ask, kind: Command, action: run, if: \"object.metadata.name == 'asks'\", approve: owner }]\n"
	w.program = filepath.Join(t.TempDir(), "up1x")
	if released := os.Getenv("UP1X_TEST_ALPHA1"); released == "" {
		copyFile(t, built.up1x, w.program, 0o700)
		w.write("up1x.yaml", entry)
	} else {
		copyFile(t, released, w.program, 0o700)
		w.write("up1x.yaml", entry+"packages: [exec@^0.1.0-alpha.1]\n")
		w.must("trust")
	}
	w.must("apply")
	awaits := awaited(t, w.up1x(nil, "run", "asks"))

	var out strings.Builder
	slow := exec.CommandContext(t.Context(), w.program, "run", "slow")
	slow.Dir, slow.Env, slow.Stdout, slow.Stderr = w.ws, w.env, &out, &out
	if err := slow.Start(); err != nil {
		t.Fatal(err)
	}
	if !eventually(func() bool { _, err := os.Stat(gate + ".started"); return err == nil }) {
		t.Fatal("the Command does not run")
	}
	w.replaceProgram()
	time.AfterFunc(2*time.Second, func() { _ = os.WriteFile(gate, nil, 0o600) })
	// The next command waits for the Run, and is answered by a kernel of its own version.
	w.must("status")
	if !w.serves(nextVersion)() {
		t.Error("the kernel is not that of the new up1x")
	}
	if err := slow.Wait(); err != nil || !strings.Contains(out.String(), "slow is done") {
		t.Errorf("run slow = %v %q, want its output", err, out.String())
	}
	if runs := w.runsOf("slow", "run"); len(runs) != 1 || phaseOf(runs[0]) != "Succeeded" {
		t.Errorf("Runs of slow = %v, want one that succeeded", runs)
	}
	if st := w.runStatus(awaits); st["phase"] != "AwaitingInput" {
		data, _ := json.Marshal(st)
		t.Errorf("the Run that awaits an approval is %s", data)
	}
	w.write("up1x.yaml", entry)
	w.must("apply")
	if r := w.up1x(nil, "run", "asks"); r.code != 4 {
		t.Errorf("run asks = %d %q, want it to ask again", r.code, r.stderr)
	}
}

// goBack is what docs/install.md says to run in the folder of a workspace whose store an
// older up1x is to open again.
const goBack = `cd "$(cat .up1x/store-path)"
cp before-upgrade.db store.db && rm -f store.db-wal store.db-shm`

func TestTheInstallPageSaysHowToGoBackToAnOlderUp1x(t *testing.T) {
	t.Parallel()
	page, err := os.ReadFile(filepath.Join("..", "..", "docs", "install.md"))
	if err != nil {
		t.Fatal(err)
	}
	// They are part of a step of a list there.
	if !strings.Contains(strings.ReplaceAll(string(page), "\n   ", "\n"), goBack) {
		t.Errorf("docs/install.md does not have the commands that are tested:\n%s", goBack)
	}
}

// Only the released up1x says whether it opens the store again, so this one runs as the
// test above does, in a container:
//
//	make test-linux TEST='curl -fsSL https://raw.githubusercontent.com/up1x/up1x/main/install.sh | UP1X_VERSION=0.1.0-alpha.1 sh &&
//	  UP1X_TEST_ALPHA1=$$HOME/.local/bin/up1x go test -v -run TestTheFirstAlphaGoesOn ./cmd/up1x'
func TestTheFirstAlphaGoesOnWithTheStoreFromBeforeTheUpgrade(t *testing.T) {
	t.Parallel()
	released := os.Getenv("UP1X_TEST_ALPHA1")
	if released == "" {
		t.Skip("UP1X_TEST_ALPHA1 does not name the released up1x")
	}
	w := firstAlpha(t)
	w.program = filepath.Join(t.TempDir(), "up1x")
	copyFile(t, built.next, w.program, 0o700)
	entry := w.entry()
	lock, err := os.ReadFile(filepath.Join(w.ws, "up1x.lock"))
	if err != nil {
		t.Fatal(err)
	}
	w.write("up1x.yaml", strings.Replace(entry, oldPackages, "packages: [./pkgs/lamp]", 1))
	w.must("apply")
	w.must("run", "check-token")

	// The older up1x is installed while the kernel of the newer one runs, which the first
	// command stops.
	copyFile(t, released, w.program+".new", 0o700)
	if err := os.Rename(w.program+".new", w.program); err != nil {
		t.Fatal(err)
	}
	w.write("up1x.yaml", entry)
	w.write("up1x.lock", string(lock))
	if r := w.up1x(nil, "status"); r.code == 0 || !strings.Contains(r.stderr, "upgrade up1x to open it") {
		t.Fatalf("status = %d %q, want the store refused", r.code, r.stderr)
	}
	sh := exec.CommandContext(t.Context(), "sh", "-ec", goBack)
	sh.Dir, sh.Env = w.ws, w.env
	if out, err := sh.CombinedOutput(); err != nil {
		t.Fatalf("go back: %v: %s", err, out)
	}
	w.must("trust")
	w.must("apply")
	w.keepsWhatItHad()
	// The key of the store never left its folder.
	if r := w.must("run", "check-token"); r.stdout != "the token is right\n" {
		t.Errorf("run check-token = %q %q, want the value of the Secret", r.stdout, r.stderr)
	}
}
