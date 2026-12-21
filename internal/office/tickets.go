package office

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strconv"
	"strings"
	"time"
)

// ticketStep is what the end of a ticket is rounded down to, so that every ticket made for one guest or link within that
// time is the same.
const ticketStep = time.Hour

// TicketKey is the key tickets are signed with. It is not the tokens' own, so neither is ever taken for the other.
func TicketKey(headerSecret string) []byte {
	return keyFor(headerSecret, "superit-drive: office tickets")
}

// Ticket makes the part of the editor's address that says which guest or public link (kind and id) it is for. It is in
// every address the editor's page asks for, so it holds no secret, and grants nothing: the Drive decides on each request
// by what that person may do then, and what belongs to a file needs the file's token or its open session besides.
//
// The editor connects again, and loads pictures it has not shown yet, at the address it was opened at. So a ticket must
// last as long as the token of a file opened with it, and it lasts no longer: it ends when a token made now does, rounded
// down to the hour. Whatever a person opens within that hour has the one address, and their browser keeps the editor's
// files from one document to the next.
func Ticket(key []byte, kind Kind, id int64, now time.Time) (string, error) {
	if (kind != Guest && kind != Link) || id <= 0 {
		return "", ErrToken
	}
	ends := now.Add(TokenLifetime).UTC().Truncate(ticketStep).Unix()
	body := base64.RawURLEncoding.EncodeToString([]byte(string(kind) + "|" + strconv.FormatInt(id, 10) + "|" + strconv.FormatInt(ends, 10)))
	return body + "." + sign(key, body), nil
}

// CheckTicket reads a ticket: whose it is (Claims.Kind and ID) and until when. One that was altered, made with another key
// or has ended is ErrToken.
func CheckTicket(key []byte, ticket string, now time.Time) (Claims, error) {
	body, sig, ok := strings.Cut(ticket, ".")
	if !ok || !hmac.Equal([]byte(sig), []byte(sign(key, body))) {
		return Claims{}, ErrToken
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	parts := strings.Split(string(raw), "|")
	if err != nil || len(parts) != 3 {
		return Claims{}, ErrToken
	}
	id, err1 := strconv.ParseInt(parts[1], 10, 64)
	ends, err2 := strconv.ParseInt(parts[2], 10, 64)
	c := Claims{Kind: Kind(parts[0]), ID: id, Expires: time.Unix(ends, 0).UTC()}
	if err1 != nil || err2 != nil || id <= 0 || (c.Kind != Guest && c.Kind != Link) || !now.Before(c.Expires) {
		return Claims{}, ErrToken
	}
	return c, nil
}

// PersonKey is the key of the ids the editor knows people by (PersonID).
func PersonKey(headerSecret string) []byte {
	return keyFor(headerSecret, "superit-drive: office people")
}

// PersonID is the id the editor knows a person by, a member by their user id, a guest by theirs in the index, a visitor by
// their link's with the opening. The editor tells everyone who has a file open the ids of all the others, so it is a made-up one: always the same
// for the same person, and saying nothing of who they are or what the Drive calls them.
func PersonID(key []byte, kind Kind, id string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(string(kind) + "|" + id))
	return hex.EncodeToString(mac.Sum(nil)[:16])
}
