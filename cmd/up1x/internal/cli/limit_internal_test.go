package cli

import (
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/api"
)

func TestAFetchMayOutlastAnOrdinaryCall(t *testing.T) {
	// One Package may take eleven minutes, and a workspace may have many.
	for _, m := range []string{api.MethodApplyWorkspace, api.MethodUpdateLock, api.MethodTrust} {
		if d := callLimit(m); d < 12*time.Hour {
			t.Errorf("limit of %s = %s, want one out of reach", m, d)
		}
	}
	if d := callLimit(api.MethodGet); d > 10*time.Minute {
		t.Errorf("limit of %s = %s, want at most 10m", api.MethodGet, d)
	}
}
