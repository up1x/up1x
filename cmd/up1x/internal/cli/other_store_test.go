package cli_test

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/up1x/up1x/cmd/up1x/internal/cli"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/storeloc"
)

// ofVersion makes the store or the backup in the file path one of the schema version version.
func ofVersion(t *testing.T, path string, version int) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.ExecContext(t.Context(), `UPDATE meta SET value = ? WHERE key = 'schemaVersion'`, strconv.Itoa(version))
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
}

func bothVersions(version int) string {
	return fmt.Sprintf("its schema version is %d, and this up1x opens only version %d", version, store.SchemaVersion)
}

// remake is what the error of a store that another up1x wrote says to run.
var remake = regexp.MustCompile(`run up1x (workspace remove --force) in (\S+), then up1x (apply)`)

func TestAStoreOfAnotherUp1xIsMadeAnewByWhatTheErrorSays(t *testing.T) {
	t.Parallel()
	for name, version := range map[string]int{"older": store.SchemaVersion - 1, "newer": store.SchemaVersion + 1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := applied(t)
			loaded := w.summary(loaded)
			dir, _ := w.here()
			w.must("kernel", "stop")
			db := filepath.Join(dir, storeloc.DatabaseFile)
			ofVersion(t, db, version)

			r := w.up1x(opts{}, "apply")
			if r.code == 0 || !strings.Contains(r.stderr, bothVersions(version)) {
				t.Fatalf("apply = %+v, want it to name both versions", r)
			}
			say := remake.FindStringSubmatch(r.stderr)
			if say == nil || say[2] != w.dir {
				t.Fatalf("apply printed %q, want what to run in %s", r.stderr, w.dir)
			}

			// Without --force, or without a yes, all of it stays.
			before, err := os.ReadFile(db)
			if err != nil {
				t.Fatal(err)
			}
			if r := w.removes("y"); r.code != cli.ExitUsage || !strings.Contains(r.stderr, bothVersions(version)) || !strings.Contains(r.stderr, "--force") {
				t.Errorf("workspace remove = %+v, want it refused", r)
			}
			if r := w.removes("n", "--force"); r.code != cli.ExitFailed || !strings.Contains(r.stdout, dir) || !strings.Contains(r.stdout, bothVersions(version)) || strings.Contains(r.stdout, "0 Runs") {
				t.Errorf("workspace remove --force with a no = %+v, want what goes and that it is not read", r)
			}
			if after, err := os.ReadFile(db); err != nil || string(after) != string(before) || w.id() != filepath.Base(dir) || w.trusts() == "" {
				t.Fatalf("the workspace changed: %v", err)
			}

			r = w.removes("y", strings.Fields(say[1])[2:]...)
			if r.code != 0 {
				t.Fatalf("up1x %s = %+v", say[1], r)
			}
			missing(t, dir, filepath.Join(w.dir, storeloc.MetaFolder))
			adopt := "adopt --from-scope " + loaded.Scope
			if !strings.Contains(r.stdout, "up1x "+adopt) {
				t.Errorf("workspace remove --force printed %q, want up1x %s", r.stdout, adopt)
			}
			w.must(say[3])
			w.must("get", "machine/m1")
			w.must(strings.Fields(adopt)...)
		})
	}
}

func TestAStoreThatOpensAndCannotBeReadIsRemovedOnlyWithForce(t *testing.T) {
	t.Parallel()
	w := applied(t)
	dir, _ := w.here()
	w.must("kernel", "stop")
	path := filepath.Join(dir, storeloc.DatabaseFile)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.ExecContext(t.Context(), `DROP TABLE objects`)
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	if r := w.removes("y"); r.code != cli.ExitUsage || !strings.Contains(r.stderr, "no such table") || !strings.Contains(r.stderr, "--force") {
		t.Errorf("workspace remove = %+v, want it refused", r)
	}
	if _, err := os.Stat(path); err != nil || w.id() != filepath.Base(dir) || w.trusts() == "" {
		t.Fatalf("the refused removal removed something: %v", err)
	}
	if r := w.removes("y", "--force"); r.code != 0 {
		t.Fatalf("workspace remove --force = %+v", r)
	}
	missing(t, dir, filepath.Join(w.dir, storeloc.MetaFolder))
	w.must("apply")
	w.must("get", "machine/m1")
}

func TestABackupOfAnotherUp1xIsNotRestored(t *testing.T) {
	t.Parallel()
	w := applied(t)
	backup := filepath.Join(t.TempDir(), "store.backup")
	w.must("store", "backup", backup)
	w.forget()
	for _, version := range []int{store.SchemaVersion - 1, store.SchemaVersion + 1} {
		ofVersion(t, backup, version)
		if r := w.up1x(opts{}, "store", "restore", backup, "--fork"); r.code != cli.ExitUsage || !strings.Contains(r.stderr, bothVersions(version)) {
			t.Errorf("store restore = %+v, want it to name both versions", r)
		}
		loc, err := w.location()
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if entries, err := os.ReadDir(loc.Dir); err != nil || len(entries) != 0 {
			t.Errorf("the refused restore left %v %v in the store folder", entries, err)
		}
	}
	// The same file is restored once it is of this version.
	ofVersion(t, backup, store.SchemaVersion)
	w.must("store", "restore", backup, "--fork")
	w.must("get", "machine/m1")
}
