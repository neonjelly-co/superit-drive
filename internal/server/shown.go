package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"net/mail"
	"slices"
	"strconv"
	"strings"

	"github.com/neonjelly-co/superit-drive/internal/members"
	"github.com/neonjelly-co/superit-drive/internal/nickname"
	"github.com/neonjelly-co/superit-drive/internal/text"
)

// shownName is what everyone who has a document or a drawing open sees the person of the call c called, in the language given: never an
// email address or an id, whoever looks, as the others may be from anywhere.
//
// A member has their display name; without one they can be shown by (ownName), a made-up name. A guest and a visitor
// always have a made-up one, and "(guest)" or "(visitor)" after it, so that nobody passes for a member. A member's and a
// guest's is always the same. Several people may come with one link, so a visitor's is by opening: a word that stays the
// same while they have the document open, also when they connect again, and is another for everyone else.
func (s *Server) shownName(c call, opening string, in text.Lang) string {
	made := func(who string) string { return nickname.For(s.nameKey, who, in) }
	switch {
	case c.link != nil:
		return visitorShown.In(in, made("link|"+strconv.FormatInt(c.link.ID, 10)+"|"+opening))
	case c.guest != nil:
		return guestShown.In(in, made("guest|"+strconv.FormatInt(c.guest.ID, 10)))
	}
	if name, ok := ownName(c.member); ok {
		return name
	}
	return made("member|" + c.member.UserID)
}

// ownName is a member's display name, when they have one that tells others neither their email address nor their id.
func ownName(m members.Member) (name string, ok bool) {
	name = strings.TrimSpace(m.DisplayName)
	return name, name != "" && !holdsAddress(name) && !strings.EqualFold(name, m.UserID)
}

// nameKey is the key of the made-up names, made from the header secret: without it, a name cannot be tried against an id.
func nameKey(headerSecret string) []byte {
	h := hmac.New(sha256.New, []byte(headerSecret))
	h.Write([]byte("superit-drive: names in open documents"))
	return h.Sum(nil)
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
