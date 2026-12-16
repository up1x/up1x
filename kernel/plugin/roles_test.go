package plugin

import (
	"testing"

	"github.com/up1x/up1x/kernel/kinds"
)

func TestASourceAnnouncedAsAPlainKindMatchesAGroupKindInTheManifest(t *testing.T) {
	t.Parallel()
	manifest := kinds.Roles{Sources: []string{"events.up1x.dev/Source"}}
	if err := checkRoles(kinds.Roles{Sources: []string{"Source"}}, manifest); err != nil {
		t.Fatalf("checkRoles: %v", err)
	}
	if err := checkRoles(kinds.Roles{Sources: []string{"Other"}}, manifest); err == nil {
		t.Fatal("a source the manifest does not declare was accepted")
	}
}
