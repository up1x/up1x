package apply_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/store"
)

// revert reverts obj to the revision n through the surface of p.
func (e *env) revert(obj object.Object, n int64, p principal.Principal) (*apply.Result, error) {
	surface := principal.CLI
	if p.IsAgent() {
		surface = principal.MCP
	}
	return e.applier.Revert(e.t.Context(), apply.RevertRequest{Target: obj.Key(), Revision: n, Principal: p, Surface: surface})
}

func TestRevertSetsBackTheFieldsWrittenThroughTheAPI(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	host := e.object("Host", "build", `{"image": "a"}`)
	host.Metadata.Labels = map[string]string{"tier": "web"}
	e.apply(root, upik, e.object("Host", "build", `{"workdir": "/src"}`))
	e.apply("mcp", agent, host)
	e.apply("mcp", agent, e.object("Host", "build", `{"env": {"A": "1"}}`))

	// Revision 2 has image, which mcp dropped since, and no env, which mcp
	// owns: a person sets both back.
	res, err := e.revert(host, 2, upik)
	if err != nil {
		t.Fatal(err)
	}
	if c := res.Changes[0].Converge; c == nil || len(res.Runs) != 1 {
		t.Errorf("the revert made the Runs %v, want one converge", res.Runs)
	}
	rec := e.get(host)
	if diff := cmp.Diff(map[string]any{"workdir": "/src", "image": "a"}, rec.Object.Spec); diff != "" {
		t.Errorf("spec (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(map[string]string{"workdir": root, "image": "cli"}, rec.Owners.Spec); diff != "" {
		t.Errorf("owners (-want +got):\n%s", diff)
	}
	revs, err := e.store.Revisions(t.Context(), host.Key())
	if err != nil {
		t.Fatal(err)
	}
	if last := revs[len(revs)-1]; last.Number != 4 || last.Author != (store.Author{Principal: upik.String(), FieldManager: "cli"}) {
		t.Errorf("the revert is revision %d by %+v, want 4 by %s through cli", last.Number, last.Author, upik)
	}

	// Its own spec again changes nothing.
	if res, err = e.revert(host, 4, upik); err != nil || res.Changes[0].Op != apply.OpNone {
		t.Errorf("a revert to the latest revision = %+v, %v, want no change", res, err)
	}
}

func TestRevertKeepsLabels(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	host := e.object("Host", "build", `{"image": "a"}`)
	e.apply("cli", upik, host)
	next := e.object("Host", "build", `{"image": "b"}`)
	next.Metadata.Labels = map[string]string{"tier": "web"}
	e.apply("cli", upik, next)
	if _, err := e.revert(host, 1, upik); err != nil {
		t.Fatal(err)
	}
	if rec := e.get(host); rec.Object.Spec["image"] != "a" || rec.Object.Metadata.Labels["tier"] != "web" {
		t.Errorf("after the revert, spec %v and labels %v, want image a and the label kept", rec.Object.Spec, rec.Object.Metadata.Labels)
	}
}

func TestRevertRefusesTheFieldsOfOthers(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		owner string
		by    principal.Principal
		hint  bool
	}{
		"of the root files": {owner: root, by: upik, hint: true},
		"of a Package":      {owner: "package/dev", by: upik},
		"of a Composition":  {owner: "composition", by: upik},
		"of cli, an agent":  {owner: "cli", by: agent},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			host := e.object("Host", "build", `{"image": "a"}`)
			e.apply(tc.owner, upik, host)
			e.apply(tc.owner, upik, e.object("Host", "build", `{"image": "b"}`))
			before := e.get(host)
			_, err := e.revert(host, 1, tc.by)
			ae := refused(t, err, apply.ReasonFieldConflict)
			if got := strings.Contains(ae.Message, "change the file, or git revert it"); got != tc.hint {
				t.Errorf("message = %q, hint = %v, want %v", ae.Message, got, tc.hint)
			}
			if d, ok := ae.Details.(apply.ConflictDetails); !ok || len(d.Conflicts) != 1 || d.Conflicts[0].Field != "/spec/image" || d.Conflicts[0].Owner != tc.owner {
				t.Errorf("details = %+v, want /spec/image of %s", ae.Details, tc.owner)
			}
			if diff := cmp.Diff(before, e.get(host)); diff != "" {
				t.Errorf("the refused revert changed the object:\n%s", diff)
			}
		})
	}
}

func TestRevertToARevisionThatIsNotThere(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	host := e.object("Host", "build", `{"image": "a"}`)
	e.apply("cli", upik, host)
	_, err := e.revert(host, 9, upik)
	refused(t, err, apply.ReasonNotFound)
}

func TestRevertRefusesTheFieldsThatTheKernelRemoved(t *testing.T) {
	t.Parallel()
	for _, owner := range []string{root, "package/dev", "composition"} {
		t.Run(owner, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			host := e.object("Host", "build", `{"image": "a", "workdir": "/src"}`)
			e.apply(owner, upik, host)
			// This revision, by cli, holds image too.
			e.apply("cli", upik, e.object("Host", "build", `{"env": {"A": "1"}}`))
			e.apply(owner, upik, e.object("Host", "build", `{"workdir": "/src"}`))
			for _, by := range []principal.Principal{upik, agent} {
				for _, n := range []int64{1, 2} {
					_, err := e.revert(host, n, by)
					ae := refused(t, err, apply.ReasonFieldConflict)
					d, _ := ae.Details.(apply.ConflictDetails)
					if !slices.ContainsFunc(d.Conflicts, func(c apply.Conflict) bool { return c.Field == "/spec/image" && c.Owner == owner }) {
						t.Errorf("a revert to %d by %s conflicts on %+v, want /spec/image of %s", n, by, d.Conflicts, owner)
					}
				}
			}
		})
	}
}

func TestRevertTakesBackADeletionNotStarted(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	host := e.object("Host", "build", `{"image": "a"}`)
	e.apply("cli", upik, host)
	e.apply("cli", upik, e.object("Host", "build", `{"image": "b"}`))
	name := e.requestDeletion(host, false)
	if _, err := e.revert(host, 1, upik); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.get(host).Object.Status["deletionRequested"]; ok {
		t.Error("deletionRequested stays after the revert")
	}
	if c := e.run(name); c.Status.Phase != kinds.PhaseStale {
		t.Errorf("Run that deletes is %s, want Stale", c.Status.Phase)
	}
}

func TestRevertTakesBackAFieldThatTheAPIRemovedLast(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	host := e.object("Host", "build", `{"image": "a"}`)
	e.apply(root, upik, host)
	e.apply(root, upik, e.object("Host", "build", `{}`))
	e.apply("cli", upik, host)
	e.apply("cli", upik, e.object("Host", "build", `{}`))
	if _, err := e.revert(host, 3, upik); err != nil {
		t.Fatal(err)
	}
	if rec := e.get(host); rec.Object.Spec["image"] != "a" || rec.Owners.Spec["image"] != "cli" {
		t.Errorf("after the revert, spec %v of %v, want image a of cli", rec.Object.Spec, rec.Owners.Spec)
	}
}
