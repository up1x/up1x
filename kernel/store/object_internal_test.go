package store

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/object"
)

func TestRunsAreFoundByTheirTargetAndTheirParentWithoutReadingTheOthers(t *testing.T) {
	t.Parallel()
	s, err := Open(t.Context(), filepath.Join(t.TempDir(), "store.db"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	for index, label := range map[string]string{"objects_caused_by": "up1x.dev/caused-by", "objects_child_of": "up1x.dev/child-of", "objects_target": "up1x.dev/target"} {
		opts := ListOptions{APIVersion: "up1x.dev/v1alpha1", Kind: "Run", Labels: map[string]string{label: "x"}}
		next := opts
		next.Limit, next.Continue = 100, formatContinue(object.Key{APIVersion: opts.APIVersion, Kind: opts.Kind, Name: "a"})
		more := opts
		more.Labels = map[string]string{label: "x", "up1x.dev/lifecycle": "converge"}
		for what, opts := range map[string]ListOptions{"all": opts, "a later page": next, "with another label": more} {
			query, args, err := listQuery(opts)
			if err != nil {
				t.Fatal(err)
			}
			var plan []string
			err = s.view(t.Context(), func(tx *sql.Tx) error {
				return eachRow(t.Context(), tx, "EXPLAIN QUERY PLAN "+query, args, func(rows *sql.Rows) error {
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
			// Any other plan reads the record of every Run, or sorts.
			if got := strings.Join(plan, "; "); !strings.HasPrefix(got, "SEARCH objects USING INDEX "+index+" (api_version=? AND kind=? AND <expr>=?") || strings.Contains(got, "TEMP B-TREE") {
				t.Errorf("%s by %s: query plan %q, want a search by the label", what, label, got)
			}
		}
	}
}
