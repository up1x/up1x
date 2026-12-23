package run

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/up1x/up1x/kernel/jsonrpc"
)

func TestAnEventWithANumberThatNoMessageHoldsIsRefused(t *testing.T) {
	t.Parallel()
	for number, ok := range map[json.Number]bool{"9007199254740991": true, "0.1": true, "9007199254740993": false, "1e999": false} {
		err := checkEvent(map[string]any{
			"specversion": "1.0", "source": "ticks", "id": "1", "type": "t", "data": map[string]any{"ids": []any{number}},
		})
		if ok != (err == nil) {
			t.Errorf("an event with %s = %v, want it taken: %v", number, err, ok)
		}
		if e, refused := errors.AsType[*jsonrpc.Error](err); err != nil && (!refused || e.Reason() != ReasonInvalidEvent) {
			t.Errorf("an event with %s is refused with %v, want %s", number, err, ReasonInvalidEvent)
		}
	}
}
