package storeloc_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/ids"
	"github.com/up1x/up1x/kernel/storeloc"
)

func TestLocateRefusesWhatIsNotAStore(t *testing.T) {
	ws, state := setup(t)
	empty := ids.New()
	if err := os.MkdirAll(filepath.Join(state, "up1x", "stores", empty), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		id      string
		noStore bool
	}{
		"an id that is not a version 7 UUID": {id: "../shop"},
		"a store folder that is not there":   {id: ids.New(), noStore: true},
		"a store folder without a database":  {id: empty, noStore: true},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := storeloc.Locate(ws, tc.id)
			if err == nil || errors.Is(err, storeloc.ErrNoStore) != tc.noStore {
				t.Errorf("Locate(%q) = %v, want an error, ErrNoStore %v", tc.id, err, tc.noStore)
			}
		})
	}
}

func TestStoresLeavesOutASummaryThatCannotBeRead(t *testing.T) {
	ws, _ := setup(t)
	good := find(t, ws)
	if err := storeloc.WriteSummary(good.Dir, storeloc.Summary{Workspace: ws, Scope: "s", LastActive: time.Now()}); err != nil {
		t.Fatal(err)
	}
	for _, content := range []string{"not json", `{"workspace": ""}`, `{"workspace": "shop"}`} {
		other := find(t, t.TempDir())
		if err := os.WriteFile(filepath.Join(other.Dir, storeloc.SummaryFile), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	stores, err := storeloc.Stores()
	if err != nil {
		t.Fatal(err)
	}
	if len(stores) != 1 || stores[0].ID != good.ID {
		t.Errorf("Stores = %+v, want only %s", stores, good.ID)
	}
}
