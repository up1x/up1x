package run

import (
	"errors"
	"testing"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/store"
)

func TestByHandFollowsARetryToTheRunThatItBeganWith(t *testing.T) {
	t.Parallel()
	const person, agent = "user:budi", "agent:budi"
	typed := kinds.RunSpec{Principal: person, CreatedBy: person}
	retry := func(of string) kinds.RunSpec {
		s := typed
		s.RetryOf = of
		return s
	}
	runs := map[string]kinds.RunSpec{
		"typed": typed, "retry": retry("typed"), "agents": {Principal: agent, CreatedBy: agent}, "events": {Principal: person, CreatedBy: "plugin:events", CausedBy: &kinds.CausedBy{Event: "s/1"}},
		"of-agents": retry("agents"), "of-of-agents": retry("of-agents"), "of-events": retry("events"), "of-gone": retry("gone"),
	}
	s := kerneltest.Store(t, store.Options{})
	err := s.Tx(t.Context(), func(tx *store.Tx) error {
		for name, spec := range runs {
			rec, err := encodeRun(name, spec, kinds.RunStatus{}, "", "")
			if err != nil {
				return err
			}
			if _, err := tx.Create(t.Context(), rec, nil); err != nil {
				return err
			}
		}
		for name, want := range map[string]bool{"typed": true, "retry": true, "agents": false, "events": false, "of-agents": false, "of-of-agents": false, "of-events": false, "of-gone": false} {
			c, err := Get(t.Context(), tx, name)
			if err != nil {
				return err
			}
			if got, err := byHand(t.Context(), tx, c, Env{}); err != nil || got != want {
				t.Errorf("%s is typed: %t (%v), want %t", name, got, err, want)
			}
		}
		return errors.New("done")
	})
	if err == nil || err.Error() != "done" {
		t.Fatal(err)
	}
}
