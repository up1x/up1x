package run

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/policy"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/store"
)

// gadgetFiles are a workspace with the kind Gadget.
var gadgetFiles = map[string]string{
	"up1x.yaml":                      "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/gadgets]\n",
	"pkgs/gadgets/bin/plugin":        "#!/bin/sh\n",
	"pkgs/gadgets/up1x-package.yaml": "package: { name: gadgets, version: 1.0.0 }\nplugin: { type: exec, entry: bin/plugin, protocol: \"1\", roles: { kinds: [Gadget], actions: true } }\ndefinitions: [\"defs/*.yaml\"]\n",
	"pkgs/gadgets/defs/gadget.yaml": "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: gadgets.example.com }\nspec:\n  group: example.com\n" +
		"  names: { kind: Gadget, plural: gadgets, singular: gadget }\n  owner: { plugin: gadgets }\n" +
		"  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object } } }]\n  actions: [{ name: run, traits: { privilege: user } }]\n",
}

const (
	aPerson = "user:budi"
	anAgent = "agent:budi"
)

// originStore is a store with Gadgets that people and agents wrote, and runs, by name. An
// Overlay of an agent patches the Gadget named patched.
func originStore(t *testing.T, runs map[string]kinds.RunSpec) (*store.Store, Env) {
	t.Helper()
	cat := kerneltest.Install(t, gadgetFiles).Catalog
	gadget := func(name string, writers ...string) store.Record {
		rec := store.Record{Object: kerneltest.Object(t, cat, "example.com/Gadget", name, "{}")}
		for i, w := range writers {
			if i == 0 {
				rec.Writers = map[string]store.Writer{}
			}
			rec.Writers[[]string{render.FieldManagerRootFiles, "mcp"}[i]] = store.Writer{Principal: w}
		}
		return rec
	}
	by := func(name, manager, surface string) store.Record {
		rec := gadget(name)
		rec.Writers = map[string]store.Writer{manager: {Principal: anAgent, Surface: surface}}
		return rec
	}
	// manifest is a Gadget that a person applied as the field manager cli from surface, and
	// that more shaped too.
	manifest := func(name, surface string, more ...any) store.Record {
		rec := gadget(name)
		rec.Writers = map[string]store.Writer{"cli": {Principal: aPerson, Surface: surface}}
		rec.Rendered = map[string]any{"apiContribution": append([]any{map[string]any{"declaredBy": "cli"}, map[string]any{"field": "size", "fieldManager": "cli"}}, more...)}
		return rec
	}
	agentic := gadget("agentic", aPerson)
	agentic.Rendered = map[string]any{"actions": map[string]any{"run": map[string]any{"agentic": true}}}
	childOf := func(name, parent string) store.Record {
		rec := gadget(name)
		rec.Owners.Object = render.FieldManagerComposition
		rec.Object.Metadata.OwnerReferences = []object.OwnerReference{{APIVersion: rec.Object.APIVersion, Kind: "Gadget", Name: parent}}
		return rec
	}
	s := kerneltest.Store(t, store.Options{})
	err := s.Tx(t.Context(), func(tx *store.Tx) error {
		uids := map[string]string{}
		for _, rec := range []store.Record{
			gadget("mine", aPerson), gadget("theirs", anAgent), gadget("mixed", aPerson, anAgent), gadget("patched", aPerson), gadget("untold", aPerson), gadget("patched-by-who", aPerson), gadget("unwritten"),
			by("filed", render.FieldManagerRootFiles, "cli"), by("filed-by-mcp", render.FieldManagerRootFiles, "mcp"), by("sent", "cli", "cli"), agentic,
			manifest("typed", "cli"), manifest("typed-in-a-browser", "web"), manifest("typed-and-patched", "cli", map[string]any{"overlay": "theirs"}),
			gadget("filed-patch", aPerson),
			childOf("of-mine", "mine"), childOf("of-theirs", "theirs"), childOf("of-gone", "gone"),
		} {
			if refs := rec.Object.Metadata.OwnerReferences; refs != nil {
				refs[0].UID = uids[refs[0].Name]
			}
			out, err := tx.Create(t.Context(), rec, nil)
			if err != nil {
				return err
			}
			uids[rec.Object.Metadata.Name] = out.Object.Metadata.UID
		}
		// Those that an older kernel wrote tell only by their revisions.
		for name, by := range map[string]string{"old-mine": aPerson, "old-theirs": anAgent} {
			if _, err := tx.Create(t.Context(), gadget(name), &store.Author{Principal: by, FieldManager: "cli"}); err != nil {
				return err
			}
		}
		for name, spec := range runs {
			rec, err := encodeRun(name, spec, kinds.RunStatus{}, "", "")
			if err != nil {
				return err
			}
			if _, err := tx.Create(t.Context(), rec, nil); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return s, Env{Catalog: cat, Overlays: func(_ context.Context, rec store.Record) (map[string]map[string]store.Writer, error) {
		return map[string]map[string]map[string]store.Writer{
			"patched":        {"a": {"mcp": {Principal: aPerson}}, "b": {"mcp": {Principal: anAgent, Surface: "mcp"}}},
			"filed-patch":    {"a": {render.FieldManagerRootFiles: {Principal: anAgent, Surface: "cli"}}},
			"patched-by-who": {"a": nil},
			"untold":         nil,
			"":               {},
		}[overlaid(rec)], nil
	}}
}

// overlaid returns the name of rec when originStore has something to tell of its Overlays.
func overlaid(rec store.Record) string {
	if n := rec.Object.Metadata.Name; slices.Contains([]string{"patched", "filed-patch", "patched-by-who", "untold"}, n) {
		return n
	}
	return ""
}

// inTx calls fn in a transaction of s.
func inTx(t *testing.T, s *store.Store, fn func(ctx context.Context, tx *store.Tx) error) {
	t.Helper()
	if err := s.Tx(t.Context(), func(tx *store.Tx) error { return fn(t.Context(), tx) }); err != nil {
		t.Fatal(err)
	}
}

func TestTheAgentsOfAnObjectAreThoseThatLastWroteAPartOfIt(t *testing.T) {
	t.Parallel()
	s, env := originStore(t, nil)
	inTx(t, s, func(ctx context.Context, tx *store.Tx) error {
		for name, want := range map[string][]string{
			"mine": nil, "theirs": {anAgent}, "mixed": {anAgent}, "patched": {anAgent}, "of-mine": nil, "of-theirs": {anAgent},
			"old-mine": nil, "old-theirs": {anAgent}, "unwritten": {policy.UnknownAgent}, "untold": {policy.UnknownAgent}, "patched-by-who": {policy.UnknownAgent}, "of-gone": {policy.UnknownAgent}, "gone": {policy.UnknownAgent},
		} {
			got, err := agentsAt(ctx, tx, env, object.Key{APIVersion: "example.com/v1", Kind: "Gadget", Namespace: object.DefaultNamespace, Name: name})
			if diff := cmp.Diff(want, got); err != nil || diff != "" {
				t.Errorf("%s: %v (-want +got):\n%s", name, err, diff)
			}
		}
		return nil
	})
}

func TestTheAgentsAboveARunWroteWhatMadeItOrChoseItsInputs(t *testing.T) {
	t.Parallel()
	on := func(target, by string, change ...func(*kinds.RunSpec)) kinds.RunSpec {
		s := kinds.RunSpec{Target: kinds.ObjectRef{APIVersion: "example.com/v1", Kind: "Gadget", Name: target}, Principal: by, CreatedBy: by}
		for _, c := range change {
			c(&s)
		}
		return s
	}
	inputs := func(s *kinds.RunSpec) { s.Inputs = map[string]any{"script": "x"} }
	retry := func(of string) func(*kinds.RunSpec) { return func(s *kinds.RunSpec) { s.RetryOf = of } }
	child := func(of string) func(*kinds.RunSpec) { return func(s *kinds.RunSpec) { s.ParentRun = of } }
	behalf := func(of string) func(*kinds.RunSpec) { return func(s *kinds.RunSpec) { s.OnBehalfOf = of } }
	kernel := func(s *kinds.RunSpec) { s.CreatedBy = principal.Kernel }
	runs := map[string]kinds.RunSpec{
		"a-converge-for-an-agent":              on("mine", anAgent, inputs, kernel),
		"a-persons-retry-of-a-converge":        on("mine", aPerson, inputs, retry("a-converge-for-an-agent")),
		"a-call-for-an-agent":                  on("mine", anAgent, inputs, kernel, child("on-mine")),
		"a-persons":                            on("mine", aPerson, inputs),
		"an-agents":                            on("mine", anAgent),
		"an-agents-with-inputs":                on("mine", anAgent, inputs),
		"a-persons-retry-of-its":               on("mine", aPerson, inputs, retry("an-agents-with-inputs")),
		"a-persons-retry-of-that":              on("mine", aPerson, inputs, retry("a-persons-retry-of-its")),
		"a-persons-retry-of-one-without":       on("mine", aPerson, retry("an-agents")),
		"a-persons-retry-of-one-that-is-gone":  on("mine", aPerson, inputs, retry("gone")),
		"on-theirs":                            on("theirs", aPerson),
		"on-mine":                              on("mine", aPerson),
		"a-step-of-theirs":                     on("mine", aPerson, child("on-theirs")),
		"a-step-of-a-step-of-theirs":           on("mine", aPerson, child("a-step-of-theirs")),
		"an-agents-step-of-theirs":             on("mine", anAgent, inputs, child("on-theirs")),
		"a-persons-step-of-theirs-with-inputs": on("mine", aPerson, inputs, child("on-theirs")),
		"a-persons-retry-of-that-step":         on("mine", aPerson, inputs, retry("a-persons-step-of-theirs-with-inputs")),
		"a-step-of-that-retry":                 on("mine", aPerson, inputs, child("a-persons-retry-of-that-step")),
		"a-step-of-mine":                       on("mine", aPerson, inputs, child("on-mine")),
		"a-step-of-the-retry":                  on("mine", aPerson, inputs, child("a-persons-retry-of-its")),
		"a-step-of-the-retry-without-inputs":   on("mine", aPerson, child("a-persons-retry-of-its")),
		"a-step-of-one-that-is-gone":           on("mine", aPerson, child("gone")),
		"for-theirs-with-inputs":               on("mine", aPerson, inputs, behalf("gadget.example.com/theirs")),
		"for-theirs":                           on("mine", aPerson, behalf("gadget.example.com/theirs")),
		"for-mine-with-inputs":                 on("mine", aPerson, inputs, behalf("gadget.example.com/mine")),
		"for-one-that-is-gone":                 on("mine", aPerson, inputs, behalf("gadget.example.com/gone")),
		"for-a-kind-that-is-gone":              on("mine", aPerson, inputs, behalf("widget.example.com/mine")),
	}
	s, env := originStore(t, runs)
	iv := &Invoker{opts: InvokerOptions{Env: func(context.Context, *store.Tx) (Env, error) { return env, nil }}}
	inTx(t, s, func(ctx context.Context, tx *store.Tx) error {
		type from struct{ wrote, chose []string }
		wrote, chose := func(by ...string) from { return from{wrote: by} }, func(by ...string) from { return from{chose: by} }
		for name, want := range map[string]from{
			// What the kernel makes by itself has the defaults of its action alone.
			"a-converge-for-an-agent": {}, "a-persons-retry-of-a-converge": {}, "a-call-for-an-agent": chose(anAgent),
			"a-persons": {}, "an-agents": {}, "an-agents-with-inputs": chose(anAgent),
			"a-persons-retry-of-its": chose(anAgent), "a-persons-retry-of-that": chose(anAgent), "a-persons-retry-of-one-without": {}, "a-persons-retry-of-one-that-is-gone": chose(policy.UnknownAgent),
			"on-theirs": {}, "a-step-of-theirs": wrote(anAgent), "a-step-of-a-step-of-theirs": wrote(anAgent), "a-step-of-mine": {},
			"an-agents-step-of-theirs": {wrote: []string{anAgent}, chose: []string{anAgent}},
			// What gave the retried Run its inputs does not make the retry.
			"a-persons-step-of-theirs-with-inputs": wrote(anAgent), "a-persons-retry-of-that-step": chose(anAgent), "a-step-of-that-retry": chose(anAgent),
			"a-step-of-the-retry": chose(anAgent), "a-step-of-the-retry-without-inputs": {}, "a-step-of-one-that-is-gone": wrote(policy.UnknownAgent),
			"for-theirs-with-inputs": chose(anAgent), "for-theirs": {}, "for-mine-with-inputs": {}, "for-one-that-is-gone": chose(policy.UnknownAgent), "for-a-kind-that-is-gone": chose(policy.UnknownAgent),
		} {
			c, err := Get(ctx, tx, name)
			if err != nil {
				return err
			}
			var got from
			got.wrote, got.chose, err = agentsAbove(ctx, tx, c, env)
			if diff := cmp.Diff(want, got, cmp.AllowUnexported(from{})); err != nil || diff != "" {
				t.Errorf("%s: %v (-want +got):\n%s", name, err, diff)
			}
			// The programs of a Run are marked for each of them, and also for an agent
			// that asked for the Run and for one that wrote its target.
			marked, err := iv.fromAgent(ctx, tx, c)
			if wantMark := want.wrote != nil || want.chose != nil || c.Spec.Principal == anAgent || c.Spec.Target.Name == "theirs"; err != nil || marked != wantMark {
				t.Errorf("%s: marked %t (%v), want %t", name, marked, err, wantMark)
			}
		}
		return nil
	})
}

func TestAnAgentThatTheUserTrustsAtTheCommandLineCountsAsTheUser(t *testing.T) {
	t.Parallel()
	on := func(target, by, surface string, change ...func(*kinds.RunSpec)) kinds.RunSpec {
		s := kinds.RunSpec{
			Target: kinds.ObjectRef{APIVersion: "example.com/v1", Kind: "Gadget", Name: target}, Action: "run",
			Principal: by, CreatedBy: by, Surface: surface, Inputs: map[string]any{"script": "x"},
		}
		for _, c := range change {
			c(&s)
		}
		return s
	}
	retry := func(of string) func(*kinds.RunSpec) { return func(s *kinds.RunSpec) { s.RetryOf = of } }
	step := func(of string) func(*kinds.RunSpec) {
		return func(s *kinds.RunSpec) { s.ParentRun, s.CreatedBy, s.Surface = of, "plugin:gadgets", "orchestrator" }
	}
	behalf := func(of string) func(*kinds.RunSpec) {
		return func(s *kinds.RunSpec) {
			s.OnBehalfOf, s.CreatedBy, s.CausedBy = "gadget.example.com/"+of, "plugin:gadgets", &kinds.CausedBy{Event: "s/1"}
		}
	}
	cases := map[string]struct {
		spec kinds.RunSpec
		// hand and agents are of the Run once the user trusts the agents, which are both
		// as of any agent before.
		hand   bool
		agents []string
	}{
		"at-the-command-line":        {on("mine", anAgent, "cli"), true, nil},
		"through-mcp":                {on("mine", anAgent, "mcp"), false, []string{anAgent}},
		"a-step":                     {on("mine", anAgent, "", step("at-the-command-line")), true, nil},
		"a-step-of-mcp":              {on("mine", anAgent, "", step("through-mcp")), false, []string{anAgent, anAgent}},
		"a-person-on-filed":          {on("filed", aPerson, "cli"), true, nil},
		"a-step-of-filed":            {on("mine", anAgent, "", step("a-person-on-filed")), true, nil},
		"a-person-on-sent":           {on("sent", aPerson, "cli"), true, nil},
		"a-step-of-sent":             {on("mine", anAgent, "", step("a-person-on-sent")), false, []string{anAgent}},
		"a-person-on-agentic":        {on("agentic", aPerson, "cli"), true, nil},
		"what-a-model-chose":         {on("mine", anAgent, "cli", step("a-person-on-agentic")), false, []string{anAgent}},
		"a-step-of-that":             {on("mine", anAgent, "", step("what-a-model-chose")), false, []string{anAgent, anAgent}},
		"a-retry-of-mcp":             {on("mine", anAgent, "cli", retry("through-mcp")), false, []string{anAgent}},
		"a-persons-retry":            {on("mine", aPerson, "cli", retry("at-the-command-line")), true, nil},
		"a-retry-through-mcp":        {on("mine", anAgent, "mcp", retry("at-the-command-line")), false, []string{anAgent}},
		"for-an-event-of-filed":      {on("mine", anAgent, "event", behalf("filed")), false, nil},
		"for-an-event-of-sent":       {on("mine", anAgent, "event", behalf("sent")), false, []string{anAgent}},
		"a-step-for-an-event":        {on("mine", anAgent, "", step("for-an-event-of-filed")), false, nil},
		"a-step-of-one-that-is-gone": {on("mine", anAgent, "", step("gone")), false, []string{anAgent, policy.UnknownAgent}},

		// What a person applied with up1x apply -f is theirs, but not for the agent.
		"a-person-on-typed":                    {on("typed", aPerson, "cli"), true, nil},
		"a-persons-step-of-typed":              {on("mine", aPerson, "", step("a-person-on-typed")), true, nil},
		"a-persons-step-of-that":               {on("mine", aPerson, "", step("a-persons-step-of-typed")), true, nil},
		"an-agent-on-typed":                    {on("typed", anAgent, "cli"), true, nil},
		"an-agents-step-of-typed":              {on("mine", anAgent, "", step("an-agent-on-typed")), false, nil},
		"a-person-on-typed-in-a-browser":       {on("typed-in-a-browser", aPerson, "cli"), true, nil},
		"a-persons-step-of-typed-in-a-browser": {on("mine", aPerson, "", step("a-person-on-typed-in-a-browser")), false, nil},
		"a-person-on-typed-and-patched":        {on("typed-and-patched", aPerson, "cli"), true, nil},
		"a-persons-step-of-typed-and-patched":  {on("mine", aPerson, "", step("a-person-on-typed-and-patched")), false, nil},
	}
	runs := map[string]kinds.RunSpec{}
	for name, tt := range cases {
		runs[name] = tt.spec
	}
	s, env := originStore(t, runs)
	inTx(t, s, func(ctx context.Context, tx *store.Tx) error {
		trusting := env
		trusting.TrustAgents = true
		for name, want := range map[string][]string{
			"filed": nil, "filed-patch": nil, "mine": nil, "filed-by-mcp": {anAgent}, "sent": {anAgent}, "theirs": {anAgent}, "patched": {anAgent}, "old-theirs": {anAgent},
		} {
			got, err := agentsAt(ctx, tx, trusting, object.Key{APIVersion: "example.com/v1", Kind: "Gadget", Namespace: object.DefaultNamespace, Name: name})
			if diff := cmp.Diff(want, got); err != nil || diff != "" {
				t.Errorf("%s: %v (-want +got):\n%s", name, err, diff)
			}
		}
		for name, tt := range cases {
			c, err := Get(ctx, tx, name)
			if err != nil {
				return err
			}
			hand, err := byHand(ctx, tx, c, trusting)
			if err != nil || hand != tt.hand {
				t.Errorf("%s: by hand %t (%v), want %t", name, hand, err, tt.hand)
			}
			wrote, chose, err := agentsAbove(ctx, tx, c, trusting)
			if diff := cmp.Diff(tt.agents, slices.Concat(chose, wrote)); err != nil || diff != "" {
				t.Errorf("%s: %v (-want +got):\n%s", name, err, diff)
			}
			// Without the trust an agent is one, and its programs are marked either way.
			agent := c.Spec.Principal == anAgent
			if hand, err := byHand(ctx, tx, c, env); err != nil || agent && hand {
				t.Errorf("%s: without the trust, by hand %t (%v)", name, hand, err)
			}
			if wrote, chose, err := agentsAbove(ctx, tx, c, env); err != nil || agent && len(wrote)+len(chose) == 0 {
				t.Errorf("%s: without the trust, agents %v and %v (%v)", name, wrote, chose, err)
			}
			iv := &Invoker{opts: InvokerOptions{Env: func(context.Context, *store.Tx) (Env, error) { return trusting, nil }}}
			if marked, err := iv.fromAgent(ctx, tx, c); err != nil || (agent || c.Spec.Target.Name == "filed") && !marked {
				t.Errorf("%s: marked %t (%v), want the mark of an agent though it is trusted", name, marked, err)
			}
		}
		return nil
	})
}

func TestOnlyTheOwnFieldsOfAnObjectComeFromTheCommandLine(t *testing.T) {
	t.Parallel()
	at := func(surface string) map[string]store.Writer {
		return map[string]store.Writer{"cli": {Principal: aPerson, Surface: surface}}
	}
	declared, field := render.Contribution{DeclaredBy: "cli"}, render.Contribution{Field: "argv", FieldManager: "cli"}
	ref := &render.ObjectRef{APIVersion: "example.com/v1", Kind: "Gadget", Name: "other"}
	for name, tt := range map[string]struct {
		writers map[string]store.Writer
		cs      []render.Contribution
		want    bool
	}{
		"declared there":                       {at("cli"), []render.Contribution{declared, field}, true},
		"a field of an object of the files":    {at("cli"), []render.Contribution{field}, true},
		"declared there, all of it from files": {nil, []render.Contribution{declared}, true},
		"nothing that is known":                {at("cli"), nil, false},
		"what nobody knows":                    {at("cli"), []render.Contribution{declared, field, {}}, false},
		"a field without a field manager":      {at("cli"), []render.Contribution{declared, {Field: "argv"}}, false},
		"a field of another field manager":     {at("cli"), []render.Contribution{declared, field, {Field: "env", FieldManager: "mcp"}}, false},
		"declared by another field manager":    {at("cli"), []render.Contribution{{DeclaredBy: "web"}, field}, false},
		"an Overlay":                           {at("cli"), []render.Contribution{declared, field, {Overlay: "loud"}}, false},
		"by way of another object":             {at("cli"), []render.Contribution{declared, field, {Ref: ref, Via: &field}}, false},
		"a child of a Composition":             {at("cli"), []render.Contribution{{Ref: ref, Via: &declared}}, false},
		"written as cli from a browser":        {at("web"), []render.Contribution{declared, field}, false},
		"written before the store kept who":    {nil, []render.Contribution{declared, field}, false},
	} {
		if got := fromCommandLine(store.Record{Writers: tt.writers}, tt.cs); got != tt.want {
			t.Errorf("%s: %t, want %t", name, got, tt.want)
		}
	}
}

func TestTheMarkNeedsTheWorkspace(t *testing.T) {
	t.Parallel()
	s, _ := originStore(t, map[string]kinds.RunSpec{"one": {Principal: aPerson, Target: kinds.ObjectRef{APIVersion: "example.com/v1", Kind: "Gadget", Name: "mine"}}})
	iv := &Invoker{opts: InvokerOptions{Env: func(context.Context, *store.Tx) (Env, error) { return Env{}, ErrWorkspaceNotLoaded }}}
	inTx(t, s, func(ctx context.Context, tx *store.Tx) error {
		c, err := Get(ctx, tx, "one")
		if err != nil {
			return err
		}
		if _, err := iv.fromAgent(ctx, tx, c); !errors.Is(err, ErrWorkspaceNotLoaded) {
			t.Errorf("fromAgent = %v, want ErrWorkspaceNotLoaded: which Overlays patch the target is not known", err)
		}
		return nil
	})
}
