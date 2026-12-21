package server

import (
	"testing"

	"github.com/neonjelly-co/superit-drive/internal/members"
)

func TestAMembersOwnNameTellsNoAddress(t *testing.T) {
	for display, want := range map[string]string{" Réka Kovács ": "Réka Kovács", "": "", "  ": "", "reka@example.com": "",
		"Réka <reka@example.com>": "", "U-REKA": ""} {
		name, ok := ownName(members.Member{UserID: "u-reka", Email: "reka@example.com", DisplayName: display})
		if ok != (want != "") || ok && name != want {
			t.Errorf("%q is shown as %q (%v)", display, name, ok)
		}
	}
}
