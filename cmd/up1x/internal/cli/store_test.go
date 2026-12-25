package cli_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/up1x/up1x/cmd/up1x/internal/cli"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/storeloc"
)

// forget makes w a workspace without a store, as git clean leaves it: the
// store it had stays behind in the state folder.
func (w *ws) forget() {
	w.t.Helper()
	w.stopKernel()
	if err := os.RemoveAll(filepath.Join(w.dir, storeloc.MetaFolder)); err != nil {
		w.t.Fatal(err)
	}
}

// openStore opens the store of w, whose kernel does not run.
func (w *ws) openStore() (*store.Store, *storeloc.Location) {
	w.t.Helper()
	loc, err := w.location()
	if err != nil {
		w.t.Fatal(err)
	}
	s, err := store.Open(w.t.Context(), loc.Database(), store.Options{})
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { _ = s.Close() })
	return s, loc
}

// runPhase returns the phase and reason of the Run named name.
func (w *ws) runPhase(name string) (string, string) {
	w.t.Helper()
	var run struct {
		Status struct {
			Phase string `json:"phase"`
			Error struct {
				Reason string `json:"reason"`
			} `json:"error"`
		} `json:"status"`
	}
	if err := json.Unmarshal([]byte(w.must("get", "run/"+name, "-o", "json").stdout), &run); err != nil {
		w.t.Fatal(err)
	}
	return run.Status.Phase, run.Status.Error.Reason
}

func lines(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), "\n")
}

func TestARestoreNeverSendsAgainWhatTheStoreBackedUpSent(t *testing.T) {
	t.Parallel()
	w := applied(t)
	sent := filepath.Join(t.TempDir(), "sent")
	r := w.up1x(opts{}, "run", "machine/m1", "risky", "--with", "do=flaky", "--with", "file="+sent, "--with", "succeedAt=1")
	if r.code != cli.ExitAwaiting {
		t.Fatalf("run risky = %d %q %q, want 4", r.code, r.stdout, r.stderr)
	}
	name := strings.TrimSpace(r.stdout[strings.LastIndex(r.stdout, "up1x approve ")+len("up1x approve "):])
	backup := filepath.Join(t.TempDir(), "store.backup")
	b := w.up1x(opts{}, "store", "backup", backup)
	if b.code != 0 || !strings.Contains(b.stderr, "holds no key") {
		t.Fatalf("store backup = %d %q %q, want a warning that it holds no key", b.code, b.stdout, b.stderr)
	}
	w.must("approve", name)
	if n := lines(t, sent); n != 1 {
		t.Fatalf("sent %d times at the origin, want 1", n)
	}

	w.forget()
	if r := w.up1x(opts{}, "store", "restore", backup, "--fork"); r.code != 0 || !strings.Contains(r.stdout, "adopt --from-scope") {
		t.Fatalf("store restore --fork = %d %q %q", r.code, r.stdout, r.stderr)
	}
	if phase, reason := w.runPhase(name); phase != "Stale" || reason != "Restored" {
		t.Errorf("the restored Run is %s (%s), want Stale (Restored)", phase, reason)
	}
	if n := lines(t, sent); n != 1 {
		t.Errorf("sent %d times after the restore, want 1", n)
	}
}

// runningRun waits for a Run of action to be Running and returns its name.
func (w *ws) runningRun(action string) string {
	w.t.Helper()
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		var list struct {
			Items []struct {
				Metadata struct {
					Name string `json:"name"`
				} `json:"metadata"`
				Spec struct {
					Action string `json:"action"`
				} `json:"spec"`
				Status struct {
					Phase string `json:"phase"`
				} `json:"status"`
			} `json:"items"`
		}
		if err := json.Unmarshal([]byte(w.must("get", "runs", "-o", "json").stdout), &list); err != nil {
			w.t.Fatal(err)
		}
		for _, r := range list.Items {
			if r.Spec.Action == action && r.Status.Phase == "Running" {
				return r.Metadata.Name
			}
		}
	}
	w.t.Fatalf("no Run of %s is Running", action)
	return ""
}

func TestARunningRunIsUnknownAfterARestoreAndAwaitsAnAnswer(t *testing.T) {
	t.Parallel()
	w := applied(t)
	release := filepath.Join(t.TempDir(), "release")
	done := make(chan result, 1)
	go func() {
		// The irreversible action is approved at the terminal and waits in
		// its invoke until release exists.
		done <- w.up1x(opts{terminal: true, stdin: "y\n"}, "run", "machine/m1", "risky", "--with", "do=wait", "--with", "file="+release)
	}()
	name := w.runningRun("risky")
	backup := filepath.Join(t.TempDir(), "store.backup")
	w.must("store", "backup", backup)
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if r := <-done; r.code != 0 {
		t.Fatalf("run risky = %d %q %q", r.code, r.stdout, r.stderr)
	}

	w.forget()
	r := w.up1x(opts{}, "store", "restore", backup, "--fork")
	if r.code != 0 || !strings.Contains(r.stdout, "1 Unknown") {
		t.Fatalf("store restore = %d %q %q, want one Run Unknown", r.code, r.stdout, r.stderr)
	}
	// The kernel asks what happened rather than running it again.
	if phase, _ := w.runPhase(name); phase != "AwaitingInput" {
		t.Errorf("the restored Run is %s, want AwaitingInput", phase)
	}
}

func TestARestoreThatMovesTheStoreNeedsAConfirmation(t *testing.T) {
	t.Parallel()
	w := applied(t)
	origin, _ := w.openStoreAfterStop()
	backup := filepath.Join(t.TempDir(), "store.backup")
	w.must("store", "backup", backup)
	w.forget()
	r := w.up1x(opts{}, "store", "restore", backup)
	if r.code != cli.ExitUsage || !strings.Contains(r.stderr, "--fork") {
		t.Fatalf("restore without a terminal = %d %q, want 2", r.code, r.stderr)
	}
	r = w.up1x(opts{terminal: true, stdin: "n\n"}, "store", "restore", backup)
	if r.code != cli.ExitFailed {
		t.Fatalf("restore declined = %d %q, want 1", r.code, r.stderr)
	}
	loc, err := w.location()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(loc.Database()); err == nil {
		t.Fatal("a restore without confirmation wrote the store")
	}
	r = w.up1x(opts{terminal: true, stdin: "y\n"}, "store", "restore", backup)
	if r.code != 0 || !strings.Contains(r.stdout, "fencing scope "+origin) {
		t.Fatalf("restore confirmed = %d %q %q, want the fencing scope %s kept", r.code, r.stdout, r.stderr, origin)
	}
	// A workspace with a store takes no restore.
	if r := w.up1x(opts{}, "store", "restore", backup, "--fork"); r.code != cli.ExitUsage || !strings.Contains(r.stderr, "has a store already") {
		t.Errorf("restore over a store = %d %q, want 2", r.code, r.stderr)
	}
}

// openStoreAfterStop returns the id of the store of w, with its kernel
// stopped.
func (w *ws) openStoreAfterStop() (string, *storeloc.Location) {
	w.t.Helper()
	w.stopKernel()
	s, loc := w.openStore()
	id := s.ID()
	if err := s.Close(); err != nil {
		w.t.Fatal(err)
	}
	return id, loc
}

const marker = "internal-marker-of-the-page"

// pageAndSecret is a workspace whose Machine holds the file page.txt, with
// the Secret plain and its value, trusted and applied.
func pageAndSecret(t *testing.T) *ws {
	t.Helper()
	w := newWS(t)
	def := files()["pkgs/machines/defs/machine.yaml"]
	w.write("pkgs/machines/defs/machine.yaml", strings.Replace(def, "properties: { size: { type: integer } }",
		"properties: { size: { type: integer }, page: { type: string, format: up1x-file } }", 1), 0o600)
	w.write("page.txt", marker, 0o600)
	w.write("up1x.yaml", strings.Replace(files()["up1x.yaml"], "spec: { size: 1 }", "spec: { size: 1, page: page.txt }", 1)+
		"---\napiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: plain }\nspec: {}\n", 0o600)
	w.must("trust")
	w.must("apply")
	if r := w.up1x(opts{stdin: "the-secret-value"}, "secret", "set", "plain"); r.code != 0 {
		t.Fatalf("secret set = %d %q", r.code, r.stderr)
	}
	return w
}

func TestABackupKeepsTheFilesAndTheSecretValueNeedsTheKey(t *testing.T) {
	t.Parallel()
	w := pageAndSecret(t)
	w.must("get", "secrets")
	if r := w.up1x(opts{}, "doctor"); !strings.Contains(r.stdout, "is in no backup") {
		t.Errorf("doctor = %q, want a warning that the key is in no backup", r.stdout)
	}
	plain := filepath.Join(t.TempDir(), "plain.backup")
	w.must("store", "backup", plain)
	pass := "correct horse"
	withKey := filepath.Join(t.TempDir(), "key.backup")
	if r := w.up1x(opts{stdin: pass + "\n"}, "store", "backup", withKey, "--with-key"); r.code != 0 || strings.Contains(r.stderr, "holds no key") {
		t.Fatalf("store backup --with-key = %d %q", r.code, r.stderr)
	}
	for _, p := range []string{plain, withKey} {
		fi, err := os.Stat(p)
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("backup %s: %v, mode %v; want 0600", p, err, fi.Mode())
		}
		data, _ := os.ReadFile(p)
		if strings.Contains(string(data), "the-secret-value") {
			t.Errorf("the backup %s holds the value of the Secret in the clear", p)
		}
	}
	if r := w.up1x(opts{}, "doctor"); strings.Contains(r.stdout, "is in no backup") {
		t.Errorf("doctor after a backup with the key = %q", r.stdout)
	}
	sum := sha256.Sum256([]byte(marker))
	page := "sha256:" + hex.EncodeToString(sum[:])
	read := func(want string) {
		t.Helper()
		s, loc := w.openStore()
		if data, err := s.GetBlob(t.Context(), page, 0, 1<<20); err != nil || string(data) != marker {
			t.Errorf("the page after the restore = %q, %v", data, err)
		}
		v, err := secret.New(secret.Options{Store: s, Dir: loc.Dir, Keyring: secret.NoKeyring{}}).
			Read(t.Context(), object.Key{Name: "plain"}, "")
		if want == "" {
			if err == nil {
				t.Errorf("the Secret has the value %q after a restore without the key", v.Bytes())
			}
			return
		}
		if err != nil || string(v.Bytes()) != want {
			t.Errorf("the Secret after the restore = %q, %v; want %q", v.Bytes(), err, want)
		}
	}

	w.forget()
	w.must("store", "restore", plain, "--fork")
	w.must("get", "secrets")
	if r := w.up1x(opts{}, "doctor"); !strings.Contains(r.stdout, "plain/value") || !strings.Contains(r.stdout, "have no value") {
		t.Errorf("doctor after a restore without the key = %q, want plain/value without a value", r.stdout)
	}
	w.stopKernel()
	read("")

	w.forget()
	wrong := "wrong"
	r := w.up1x(opts{hidden: &wrong}, "store", "restore", withKey, "--fork")
	if r.code != cli.ExitFailed || !strings.Contains(r.stderr, "passphrase") {
		t.Fatalf("restore with a wrong passphrase = %d %q, want 1", r.code, r.stderr)
	}
	loc, err := w.location()
	if err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(loc.Dir); len(entries) > 1 {
		t.Errorf("a failed restore left %v in the store folder", entries)
	}
	if r := w.up1x(opts{hidden: &pass}, "store", "restore", withKey, "--fork"); r.code != 0 || strings.Contains(r.stderr, "holds no key") {
		t.Fatalf("restore with the passphrase = %d %q", r.code, r.stderr)
	}
	read("the-secret-value")
}

func TestAnAgentCannotBackUpTheStore(t *testing.T) {
	t.Parallel()
	w := applied(t)
	for _, withKey := range []bool{false, true} {
		backup := filepath.Join(t.TempDir(), "store.backup")
		args := []string{"store", "backup", backup}
		if withKey {
			args = append(args, "--with-key")
		}
		r := w.up1x(opts{stdin: "pass", env: []string{"CLAUDECODE=1"}}, args...)
		if r.code != cli.ExitDenied {
			t.Errorf("%v by an agent = %d %q, want 3", args, r.code, r.stderr)
		}
		if _, err := os.Stat(backup); err == nil {
			t.Errorf("%v by an agent wrote the backup", args)
		}
	}
}

func TestDoctorWarnsOfSecretsWithoutValueAndAKeyInNoBackup(t *testing.T) {
	t.Parallel()
	w := secrets(t)
	r := w.up1x(opts{}, "doctor")
	if !strings.Contains(r.stdout, "have no value") || !strings.Contains(r.stdout, "api/token, plain/value") {
		t.Errorf("doctor = %q, want api/token and plain/value without a value", r.stdout)
	}
	if strings.Contains(r.stdout, "in no backup") {
		t.Errorf("doctor before any key = %q, want no warning of a backup", r.stdout)
	}
	if r := w.up1x(opts{stdin: "a-long-enough-value"}, "secret", "set", "plain"); r.code != 0 {
		t.Fatalf("secret set = %d %q", r.code, r.stderr)
	}
	r = w.up1x(opts{}, "doctor")
	if !strings.Contains(r.stdout, "in no backup") || !strings.Contains(r.stdout, "set: api/token\n") {
		t.Errorf("doctor after a value = %q, want only api/token and a warning of the key in no backup", r.stdout)
	}
	if r := w.up1x(opts{stdin: "pass"}, "store", "backup", filepath.Join(t.TempDir(), "b"), "--with-key"); r.code != 0 {
		t.Fatalf("store backup --with-key = %d %q", r.code, r.stderr)
	}
	if r := w.up1x(opts{}, "doctor"); strings.Contains(r.stdout, "in no backup") {
		t.Errorf("doctor after a backup with the key = %q", r.stdout)
	}
}

func TestARestoreRefusesAFolderWithWhatAStoreLeft(t *testing.T) {
	t.Parallel()
	w := applied(t)
	backup := filepath.Join(t.TempDir(), "store.backup")
	w.must("store", "backup", backup)
	w.forget()
	// A restore that nobody confirms makes the folder of the store.
	if r := w.up1x(opts{}, "store", "restore", backup); r.code != cli.ExitUsage || !strings.Contains(r.stderr, "--fork") {
		t.Fatalf("restore without a terminal = %d %q, want 2", r.code, r.stderr)
	}
	loc, err := w.location()
	if err != nil {
		t.Fatal(err)
	}
	wal := filepath.Join(loc.Dir, storeloc.DatabaseFile+"-wal")
	if err := os.WriteFile(wal, []byte("left"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := w.up1x(opts{}, "store", "restore", backup, "--fork")
	if r.code != cli.ExitUsage || !strings.Contains(r.stderr, wal) {
		t.Errorf("restore beside a write-ahead log = %d %q, want 2 naming it", r.code, r.stderr)
	}
	if _, err := os.Stat(loc.Database()); err == nil {
		t.Error("the refused restore wrote the store")
	}
	if data, _ := os.ReadFile(wal); string(data) != "left" {
		t.Error("the refused restore changed what it found")
	}
}

func TestABackupWithTheKeyToAFileThatExistsMakesNoKey(t *testing.T) {
	t.Parallel()
	w := applied(t)
	backup := filepath.Join(t.TempDir(), "store.backup")
	if err := os.WriteFile(backup, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r := w.up1x(opts{stdin: "pass\n"}, "store", "backup", backup, "--with-key")
	if r.code == 0 || !strings.Contains(r.stderr, "exists already") {
		t.Fatalf("store backup --with-key to a file that exists = %d %q", r.code, r.stderr)
	}
	loc, err := w.location()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(loc.Dir, secret.KeyFile)); err == nil {
		t.Error("a refused backup made a key for the store")
	}
}

func TestARestoreIsRefusedWhileTheKernelOfTheFolderThatIsGoneStillRuns(t *testing.T) {
	t.Parallel()
	w := applied(t)
	backup := filepath.Join(t.TempDir(), "store.backup")
	w.must("store", "backup", backup)
	loc, err := w.location()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(loc.Dir); err != nil {
		t.Fatal(err)
	}
	r := w.up1x(opts{}, "store", "restore", backup, "--fork")
	var pid int
	_, after, _ := strings.Cut(r.stderr, "stop it with kill ")
	if _, err := fmt.Sscanf(after, "%d", &pid); err != nil || pid <= 1 || r.code != cli.ExitUsage {
		t.Fatalf("restore while the kernel runs = %d %q, want 2 and how to stop it", r.code, r.stderr)
	}
	if _, err := os.Stat(loc.Dir); err == nil {
		t.Error("the refused restore made the store folder")
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(time.Minute); syscall.Kill(pid, 0) == nil && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
	}
	w.must("store", "restore", backup, "--fork")
	w.must("apply")
}

func TestARestoreWhoseStoreIsInPlaceSaysSoWhenItCannotWriteThePointers(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root writes everywhere")
	}
	for name, withPath := range map[string]bool{"both pointers are right": true, "store-path is missing": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := applied(t)
			backup := filepath.Join(t.TempDir(), "store.backup")
			w.must("store", "backup", backup)
			w.stopKernel()
			loc, err := w.location()
			if err != nil {
				t.Fatal(err)
			}
			meta := filepath.Join(w.dir, storeloc.MetaFolder)
			if !withPath {
				err = os.Remove(filepath.Join(meta, storeloc.StorePathFile))
			}
			if err = errors.Join(err, os.RemoveAll(loc.Dir), os.Chmod(meta, 0o500)); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(meta, 0o700) })
			r := w.up1x(opts{}, "store", "restore", backup, "--fork")
			if (r.code == 0) != withPath {
				t.Errorf("restore = %d %q, want success only when no pointer is to be written", r.code, r.stderr)
			}
			if !withPath && (!strings.Contains(r.stderr, " is restored in "+loc.Dir) || !strings.Contains(r.stderr, storeloc.StorePathFile)) {
				t.Errorf("restore says %q, want that the store is there and what to do", r.stderr)
			}
			if err := os.Chmod(meta, 0o700); err != nil {
				t.Fatal(err)
			}
			w.must("apply")
		})
	}
}

func TestARestoreMakesAStoreFolderThatIsMissing(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ fork, withoutPath bool }{
		"as it was":          {},
		"without store-path": {withoutPath: true},
		"as a fork":          {fork: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := applied(t)
			origin, _ := w.openStoreAfterStop()
			backup := filepath.Join(t.TempDir(), "store.backup")
			const pass = "correct horse"
			if r := w.up1x(opts{stdin: pass}, "store", "backup", backup, "--with-key"); r.code != 0 {
				t.Fatalf("store backup --with-key = %d %q", r.code, r.stderr)
			}
			w.stopKernel()
			loc, err := w.location()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(loc.Dir); err != nil {
				t.Fatal(err)
			}
			meta := filepath.Join(w.dir, storeloc.MetaFolder)
			if tc.withoutPath {
				if err := os.Remove(filepath.Join(meta, storeloc.StorePathFile)); err != nil {
					t.Fatal(err)
				}
			}
			pointers := func() string {
				id, _ := os.ReadFile(filepath.Join(meta, storeloc.IDFile))
				p, _ := os.ReadFile(filepath.Join(meta, storeloc.StorePathFile))
				return string(id) + string(p)
			}
			before := pointers()

			// The confirmation comes from the terminal of the test, and the
			// passphrase from its hidden prompt.
			restore := func(pass string) result {
				args := []string{"store", "restore", backup}
				if tc.fork {
					args = append(args, "--fork")
				}
				return w.up1x(opts{terminal: true, stdin: "y\n", hidden: &pass}, args...)
			}
			if r := restore("wrong"); r.code == 0 || !strings.Contains(r.stderr, "passphrase") {
				t.Fatalf("restore with a wrong passphrase = %d %q", r.code, r.stderr)
			}
			if after := pointers(); after != before {
				t.Errorf("a failed restore changed the pointers from %q to %q", before, after)
			}
			if left, _ := os.ReadDir(filepath.Dir(loc.Dir)); len(left) != 0 {
				t.Errorf("a failed restore left %v", left)
			}
			if !tc.withoutPath {
				if r := w.up1x(opts{}, "get", "secrets"); r.code == 0 || !strings.Contains(r.stderr, "up1x store restore <file>") {
					t.Errorf("a command without the store folder = %d %q, want it to name the restore", r.code, r.stderr)
				}
			}

			if r := restore(pass); r.code != 0 {
				t.Fatalf("restore = %d %q", r.code, r.stderr)
			}
			w.must("apply")
			if id, now := w.openStoreAfterStop(); (id == origin) == tc.fork || now.Dir != loc.Dir || now.ID != loc.ID {
				t.Errorf("store %s at %+v, want that of the backup, %s (fork %t), at %+v", id, now, origin, tc.fork, loc)
			}
		})
	}
}
