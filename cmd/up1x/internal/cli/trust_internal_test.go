package cli

import (
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/userconfig"
)

func TestTheQuestionAboutTrustNamesTheMachineOfTheWorkspace(t *testing.T) {
	t.Parallel()
	for _, changed := range []bool{false, true} {
		d := apply.NotTrustedDetails{Workspace: "/srv/shop", LockChanged: changed, Packages: []string{"exec@^0.1"}}
		if got := (&session{}).whyTrust(d); strings.Count(got, "on this machine") != 2 {
			t.Errorf("the question is\n%s\nwant this machine named twice", got)
		}
		got := (&session{remote: &userconfig.Context{Name: "team"}}).whyTrust(d)
		if strings.Contains(got, "this machine") || strings.Count(got, "on the server team") != 2 {
			t.Errorf("the question about a server is\n%s\nwant it named twice, and not this machine", got)
		}
	}
}
