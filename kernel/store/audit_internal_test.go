package store

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

func TestAPageOfTheAuditLogIsReadInOrderWithoutSorting(t *testing.T) {
	t.Parallel()
	s, err := Open(t.Context(), filepath.Join(t.TempDir(), "store.db"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	var plan []string
	err = s.view(t.Context(), func(tx *sql.Tx) error {
		return eachRow(t.Context(), tx, "EXPLAIN QUERY PLAN "+auditQuery, []any{0, 0, 0, "", "", false}, func(rows *sql.Rows) error {
			var id, parent, unused int
			var detail string
			err := rows.Scan(&id, &parent, &unused, &detail)
			plan = append(plan, detail)
			return err
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	// Any other plan reads every entry left before the first of the page.
	if got := strings.Join(plan, "; "); got != "SEARCH audit USING INTEGER PRIMARY KEY (rowid>?)" {
		t.Errorf("query plan %q, want a search by number alone", got)
	}
}
