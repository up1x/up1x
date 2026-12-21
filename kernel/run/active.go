package run

import (
	"context"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/store"
)

// Active counts the Inputs that are Pending and the Runs that have not
// ended in s.
func Active(ctx context.Context, s *store.Store) (inputs, runs int, err error) {
	in, err := s.CountPhases(ctx, kinds.APIVersion, kinds.Input)
	if err != nil {
		return 0, 0, err
	}
	rs, err := s.CountPhases(ctx, kinds.APIVersion, kinds.Run)
	if err != nil {
		return 0, 0, err
	}
	for phase, n := range rs {
		if !kinds.Phase(phase).Final() {
			runs += n
		}
	}
	return in[string(kinds.InputPending)], runs, nil
}
