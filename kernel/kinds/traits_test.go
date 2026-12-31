package kinds_test

import (
	"fmt"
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
		RunsPrograms:  new(true),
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
		{"runsPrograms", kinds.Traits{RunsPrograms: new(false)}, []string{"runsPrograms"}},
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
	if got := (&kinds.Traits{DryRun: new(false), RunsPrograms: new(true)}).Lighter(heaviest); got != nil {
		t.Errorf("dryRun false and runsPrograms true against unwritten traits: %v", got)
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

func TestHeavierNeverMakesTraitsLighter(t *testing.T) {
	t.Parallel()
	base := kinds.Traits{
		Effect:        kinds.EffectRead,
		Reversibility: kinds.Compensable,
		Idempotent:    new(true),
		DryRun:        new(true),
		Privilege:     kinds.PrivilegeUser,
		RunsPrograms:  new(false),
	}
	tests := []struct {
		name string
		set  kinds.Traits
		want kinds.Traits
	}{
		{"nothing written", kinds.Traits{}, base},
		{"lighter values", kinds.Traits{Effect: kinds.EffectNone, Reversibility: kinds.Reversible, Idempotent: new(true)}, base},
		{"heavier values", kinds.Traits{Effect: kinds.EffectWrite, Idempotent: new(false), DryRun: new(false), Privilege: kinds.PrivilegeRoot, RunsPrograms: new(true)}, kinds.Traits{
			Effect: kinds.EffectWrite, Reversibility: kinds.Compensable, Idempotent: new(false), DryRun: new(false), Privilege: kinds.PrivilegeRoot, RunsPrograms: new(true),
		}},
	}
	for _, tt := range tests {
		if diff := cmp.Diff(tt.want, base.Heavier(tt.set)); diff != "" {
			t.Errorf("%s: Heavier (-want +got):\n%s", tt.name, diff)
		}
	}
	if got := (kinds.Traits{RunsPrograms: new(true)}).Heavier(kinds.Traits{RunsPrograms: new(false)}); !*got.RunsPrograms {
		t.Error("runsPrograms false took back a true")
	}
}

func TestFilledTakesOnlyWhatNobodyWrote(t *testing.T) {
	t.Parallel()
	open := kinds.Traits{Effect: kinds.EffectWrite, Privilege: kinds.PrivilegeUser}
	light := kinds.Traits{Effect: kinds.EffectNone, Reversibility: kinds.Reversible, Idempotent: new(true), DryRun: new(true), Privilege: kinds.PrivilegeUser, RunsPrograms: new(false)}
	written := kinds.Traits{Effect: kinds.EffectWrite, Reversibility: kinds.Irreversible, Idempotent: new(false), Privilege: kinds.PrivilegeRoot}
	for name, tt := range map[string]struct {
		traits, claim kinds.Traits
		want          string
	}{
		"both open":                   {open, light, "write reversible true false user true"},
		"both written":                {written, light, "write irreversible false false root true"},
		"what is written as both are": {open, written, "write irreversible false false user true"},
		"nothing by either":           {open, open, "write irreversible false false user true"},
		"made heavier as written":     {open.Heavier(kinds.Traits{Reversibility: kinds.Irreversible, Idempotent: new(false)}), light, "write irreversible false false user true"},
		"one of several, the other of which is written": {kinds.Worst(open, kinds.Traits{Reversibility: kinds.Irreversible, Idempotent: new(false)}), light, "write irreversible false false root true"},
		"one of several, the other of which is lighter": {kinds.Worst(light, open), light, "write reversible true false user true"},
		"what is not known at all":                      {kinds.Worst(), light, "write irreversible false false root true"},
	} {
		got := tt.traits.Filled(tt.claim)
		if s := fmt.Sprint(got.Effect, " ", got.Reversibility, " ", *got.Idempotent, " ", *got.DryRun, " ", got.Privilege, " ", *got.RunsPrograms); s != tt.want {
			t.Errorf("%s: Filled = %s, want %s", name, s, tt.want)
		}
	}
	if got := open.Filled(light); got.Assumed || got.IdempotentAssumed {
		t.Error("what was filled in still counts as open")
	}
	if got := open.Filled(open); !got.Assumed || !got.IdempotentAssumed {
		t.Error("what nobody wrote no longer counts as open")
	}
}

func TestWorstTakesTheHeaviestOfEachField(t *testing.T) {
	t.Parallel()
	a := kinds.Traits{Effect: kinds.EffectRead, Reversibility: kinds.Reversible, Idempotent: new(true), DryRun: new(true), Privilege: kinds.PrivilegeUser, RunsPrograms: new(true)}
	b := kinds.Traits{Effect: kinds.EffectNone, Reversibility: kinds.Irreversible, Idempotent: new(true), DryRun: new(false), Privilege: kinds.PrivilegeUser, RunsPrograms: new(false)}
	want := kinds.Traits{Effect: kinds.EffectRead, Reversibility: kinds.Irreversible, Idempotent: new(true), DryRun: new(false), Privilege: kinds.PrivilegeUser, RunsPrograms: new(true)}
	if diff := cmp.Diff(want, kinds.Worst(a, b)); diff != "" {
		t.Errorf("Worst (-want +got):\n%s", diff)
	}
	heaviest := (*kinds.Traits)(nil).Complete()
	heaviest.Assumed, heaviest.IdempotentAssumed = false, false
	if diff := cmp.Diff(heaviest, kinds.Worst()); diff != "" {
		t.Errorf("Worst of nothing is not the heaviest traits:\n%s", diff)
	}
	// An unwritten field of one counts as its heaviest value.
	if got := kinds.Worst(b, kinds.Traits{Effect: kinds.EffectNone}); got.Privilege != kinds.PrivilegeRoot || *got.Idempotent || !*got.RunsPrograms {
		t.Errorf("Worst with partly written traits = %+v", got)
	}
}

func TestIrreversibleIsAssumedOnlyWhileNobodyWritesIt(t *testing.T) {
	t.Parallel()
	unwritten, written, reversible := kinds.Traits{Effect: kinds.EffectWrite}, kinds.Traits{Reversibility: kinds.Irreversible}, kinds.Traits{Reversibility: kinds.Reversible}
	for name, tt := range map[string]struct {
		got           kinds.Traits
		reversibility kinds.Reversibility
		assumed       bool
	}{
		"nothing":                      {(*kinds.Traits)(nil).Complete(), kinds.Irreversible, true},
		"traits without reversibility": {unwritten.Complete(), kinds.Irreversible, true},
		"irreversible":                 {written.Complete(), kinds.Irreversible, false},
		"reversible":                   {reversible.Complete(), kinds.Reversible, false},
		"made heavier by privilege":    {unwritten.Heavier(kinds.Traits{Privilege: kinds.PrivilegeRoot}), kinds.Irreversible, true},
		"made irreversible":            {unwritten.Heavier(written), kinds.Irreversible, false},
		"what was, and says no more":   {written.Heavier(unwritten), kinds.Irreversible, false},
		"reversible, made so":          {reversible.Heavier(written), kinds.Irreversible, false},
		"the worst of ones assumed":    {kinds.Worst(reversible, unwritten, unwritten), kinds.Irreversible, true},
		"the worst with one written":   {kinds.Worst(unwritten, written, reversible), kinds.Irreversible, false},
		"what is not known":            {kinds.Worst(), kinds.Irreversible, false},
	} {
		if tt.got.Reversibility != tt.reversibility || tt.got.Assumed != tt.assumed {
			t.Errorf("%s: %s, assumed %t; want %s, %t", name, tt.got.Reversibility, tt.got.Assumed, tt.reversibility, tt.assumed)
		}
		if again := tt.got.Complete(); again.Assumed != tt.assumed {
			t.Errorf("%s: complete again it is assumed %t, want %t", name, again.Assumed, tt.assumed)
		}
	}
}
