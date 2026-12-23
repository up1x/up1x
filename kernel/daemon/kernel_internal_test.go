package daemon

import (
	"log/slog"
	"testing"

	"github.com/up1x/up1x/kernel/userconfig"
)

func TestTheSudoCacheOfAServerHasNoOneOwner(t *testing.T) {
	for serve, want := range map[bool]string{false: "budi", true: ""} {
		k := &Kernel{owner: "budi", opts: Options{Serve: serve, Logger: slog.New(slog.DiscardHandler)}}
		got := k.privilege(&userconfig.Config{})()
		if got.Owner != want {
			t.Errorf("serve %t: the owner of the cache is %q, want %q", serve, got.Owner, want)
		}
		// The password that one person types for a Run is asked again for the next.
		if (got.Cache == 0) != serve {
			t.Errorf("serve %t: a password is kept for %s", serve, got.Cache)
		}
	}
}
