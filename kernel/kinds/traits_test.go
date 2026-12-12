package kinds_test

import (
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/kinds"
)

func TestLighterFollowsTheOrderOfTraits(t *testing.T) {
	t.Parallel()
	base := kinds.Traits{
		Effect:        kinds.EffectRead,
		Reversibility: kinds.Compensable,
		Idempotent:    new(false),
		DryRun:        new(true),
		Privilege:     kinds.PrivilegeRoot,
	}
	tests := []struct {
		name string
		set  kinds.Traits
		want []string
	}{
		{"nothing written", kinds.Traits{}, nil},
		{"same values", base, nil},
		{"heavier", kinds.Traits{Effect: kinds.EffectWrite, Reversibility: kinds.Irreversible, DryRun: new(false)}, nil},
		{"effect", kinds.Traits{Effect: kinds.EffectNone}, []string{"effect"}},
		{"reversibility", kinds.Traits{Reversibility: kinds.Reversible}, []string{"reversibility"}},
		{"idempotent", kinds.Traits{Idempotent: new(true)}, []string{"idempotent"}},
		{"privilege", kinds.Traits{Privilege: kinds.PrivilegeUser}, []string{"privilege"}},
		{"several", kinds.Traits{Effect: kinds.EffectNone, Privilege: kinds.PrivilegeUser}, []string{"effect", "privilege"}},
	}
	for _, tt := range tests {
		if diff := cmp.Diff(tt.want, tt.set.Lighter(base)); diff != "" {
			t.Errorf("%s: Lighter (-want +got):\n%s", tt.name, diff)
		}
	}
	// Traits that are not written at all are the heaviest, so nothing is
	// lighter than them except a written lighter value.
	heaviest := (*kinds.Traits)(nil).Complete()
	if got := (&kinds.Traits{DryRun: new(false)}).Lighter(heaviest); got != nil {
		t.Errorf("dryRun false against unwritten traits: %v", got)
	}
}

func TestKernelNames(t *testing.T) {
	t.Parallel()
	names := kinds.KernelNames()
	if len(names) != 11 {
		t.Fatalf("got %d kernel kinds, want 11", len(names))
	}
	seen := map[string]bool{}
	for _, n := range names {
		for _, s := range []string{n.Kind, n.Plural, n.Singular} {
			if seen[s] {
				t.Errorf("name %q is used twice", s)
			}
			seen[s] = true
		}
	}
}
