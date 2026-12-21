package server

import (
	"net/mail"
	"slices"
	"strings"

	"github.com/neonjelly-co/superit-drive/internal/text"
)

// shownName is what everyone who has a document open sees the person of the call c called, in the language given: a
// member by their display name, or as a member; a guest and a visitor as that. Never an email address, whoever looks: the
// others may be from anywhere. A display name that holds an address counts as none.
func shownName(c call, in text.Lang) string {
	switch {
	case c.link != nil:
		return visitorShown.In(in)
	case c.guest != nil:
		return guestShown.In(in)
	}
	name := strings.TrimSpace(c.member.DisplayName)
	if name == "" || holdsAddress(name) {
		return memberShown.In(in)
	}
	return name
}

// holdsAddress says whether a name is an email address, or has one in it ("Réka <reka@example.com>").
func holdsAddress(name string) bool {
	return slices.ContainsFunc(append(strings.Fields(name), name), func(word string) bool {
		word = strings.Trim(word, `<>()[]{}"',;:.`)
		if !strings.Contains(word, "@") {
			return false
		}
		_, err := mail.ParseAddress(word)
		return err == nil
	})
}
