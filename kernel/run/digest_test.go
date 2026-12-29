package run_test

import (
	"testing"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// digestOf returns the digest of a Run of deploy on obj, rendered with
// owners.
func digestOf(t *testing.T, e *env, obj object.Object, owners store.Owners) string {
	t.Helper()
	rec, res := e.target(t, obj, &owners)
	s, err := run.SubjectOf(rec, res, "deploy", nil, "", "sha256:policies")
	if err != nil {
		t.Fatal(err)
	}
	d, err := s.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestTheDigestOfAnAdoptCoversTheScopeItTakesOverFrom(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	web := kerneltest.Object(t, e.ws.Catalog, "web.example.com/Service", "web", `{"image": "nginx"}`)
	rec, res := e.target(t, web, new(kerneltest.RootOwned(web)))
	digests := map[string]bool{}
	for _, scope := range []string{"", "old-store", "other-store"} {
		s, err := run.SubjectOf(rec, res, "deploy", nil, scope, "sha256:policies")
		if err != nil {
			t.Fatal(err)
		}
		d, err := s.Digest()
		if err != nil {
			t.Fatal(err)
		}
		digests[d] = true
	}
	if len(digests) != 3 {
		t.Errorf("three scopes gave %d digests, want 3", len(digests))
	}
}

func TestDigestFollowsWhatPolicyJudges(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	cat := e.ws.Catalog
	db := kerneltest.Object(t, cat, "web.example.com/Database", "main", `{"size": 1}`)
	e.objects.Put(db, "sha256:db-1")
	web := kerneltest.Object(t, cat, "web.example.com/Service", "web", `{"image": "nginx", "db": "database/main"}`)
	web.Metadata.Labels = map[string]string{"env": "prod"}
	base := digestOf(t, e, web, kerneltest.RootOwned(web))

	// The same object, its keys written in another order, has the same
	// digest.
	same := kerneltest.Object(t, cat, "web.example.com/Service", "web", `{"db": "database/main", "image": "nginx"}`)
	same.Metadata.Labels = map[string]string{"env": "prod"}
	if d := digestOf(t, e, same, kerneltest.RootOwned(same)); d != base {
		t.Error("the order of keys changed the digest")
	}

	relabeled := web
	relabeled.Metadata.Labels = map[string]string{"env": "dev"}
	if d := digestOf(t, e, relabeled, kerneltest.RootOwned(relabeled)); d == base {
		t.Error("a label that changed kept the digest")
	}

	viaAPI := kerneltest.RootOwned(web)
	viaAPI.Labels["env"] = "agent"
	if d := digestOf(t, e, web, viaAPI); d == base {
		t.Error("a label that moved from the root files to the API kept the digest")
	}

	e.objects.Put(db, "sha256:db-2")
	if d := digestOf(t, e, web, kerneltest.RootOwned(web)); d == base {
		t.Error("a change of the effective spec of the referred object kept the digest")
	}
}

func TestEmptyInputsAreNoInputs(t *testing.T) {
	t.Parallel()
	s := run.Subject{TargetUID: "u", Action: "a", Effective: map[string]any{}, PolicyDigest: "p"}
	a, err := s.Digest()
	if err != nil {
		t.Fatal(err)
	}
	s.Inputs = map[string]any{}
	if b, _ := s.Digest(); a != b {
		t.Error("{} inputs differ from none")
	}
}

// A Run that waits while up1x is updated keeps its digest, and so its approval.
func TestTheDigestLeavesOutThatNobodyWroteAReversibility(t *testing.T) {
	t.Parallel()
	call := render.Call{Kind: "Command", Name: "hello", Action: "run", Traits: (*kinds.Traits)(nil).Complete()}
	digest := func(assumed bool) string {
		t.Helper()
		call.Assumed = assumed
		s := run.Subject{TargetUID: "u", Action: "a", Effective: map[string]any{}, PolicyDigest: "p", Calls: []render.Call{call}}
		d, err := s.Digest()
		if err != nil {
			t.Fatal(err)
		}
		if s.Calls[0].Assumed != assumed {
			t.Error("Digest changed the calls that it was given")
		}
		return d
	}
	if digest(true) != digest(false) {
		t.Error("the digest covers what is no claim about the action")
	}
}
