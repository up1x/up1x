package daemon

import (
	"log/slog"
	"testing"

	"github.com/up1x/up1x/kernel/userconfig"
)

func TestTheSudoCacheOfAServerHasNoOneOwner(t *testing.T) {
	for serve, want := range map[bool]string{false: "budi", true: ""} {
		k := &Kernel{owner: "budi", opts: Options{Serve: serve, Logger: slog.New(slog.DiscardHandler)}}
		if got := k.privilege(&userconfig.Config{})().Owner; got != want {
			t.Errorf("serve %t: the owner of the cache is %q, want %q", serve, got, want)
		}
	}
}
