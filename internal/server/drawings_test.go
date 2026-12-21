package server

import (
	"testing"

	"github.com/neonjelly-co/superit-drive/internal/members"
	"github.com/neonjelly-co/superit-drive/internal/nickname"
	"github.com/neonjelly-co/superit-drive/internal/text"
)

func TestWhatAMemberIsCalledInADrawing(t *testing.T) {
	s := &Server{nameKey: nameKey("a secret")}
	for name, own := range map[string]bool{"Réka Kovács": true, " Bence ": true, "": false, "  ": false, "kata@example.com": false,
		"Kata <kata@example.com>": false, "U-KATA": false} {
		for _, lang := range text.Langs {
			m := members.Member{UserID: "u-kata", Email: "kata@example.com", DisplayName: name}
			got, made := s.shownName(call{member: m}, "", lang), nickname.For(s.nameKey, "member|u-kata", lang)
			if (got == made) == own || own && got != "Réka Kovács" && got != "Bence" {
				t.Errorf("%q is called %q", name, got)
			}
		}
	}
}
