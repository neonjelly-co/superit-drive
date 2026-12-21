package office

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/neonjelly-co/superit-drive/internal/text"
)

// TokenLifetime is how long an editor may use one token. Every call checks access again, so the token alone grants
// nothing once access is taken away; it only says who the call is for and which file it is about.
const TokenLifetime = 10 * time.Hour

// Kind is the kind of person a token was made for.
type Kind string

const (
	Member Kind = "member"
	Guest  Kind = "guest"
	// Link is a visitor who came with a public link.
	Link Kind = "link"
)

// Claims is what a token says: who, which file, and until when. It holds no secret, since whoever has the token can read
// it: a public link is named by its id, never by its address.
type Claims struct {
	Kind Kind
	// UserID is a member's, and ID a guest's or a public link's in the index.
	UserID string
	ID     int64
	// Opening is, for a guest or a visitor, a word made up for this one time that a file is opened (NewOpening): it tells
	// the people apart who came with one link. A member's token has none.
	Opening string
	// Lang is the language they opened the file in: the editor's calls do not say it.
	Lang    text.Lang
	PlaceID int64
	ItemID  int64
	Expires time.Time
}

// NewOpening is an Opening that no other token has.
func NewOpening() string { return rand.Text() }

var opening = regexp.MustCompile(`^[A-Z2-7]{26}$`)

// ErrToken is a token that is not one this Drive issued, or that has run out.
var ErrToken = errors.New("the office token is not valid")

// Key is the key tokens are signed with, made from the header secret the way the guests' codes are: the index never
// holds it, and a new secret ends every token at once.
func Key(headerSecret string) []byte { return keyFor(headerSecret, "superit-drive: office tokens") }

// keyFor is a key for one use, named by label, made from the header secret.
func keyFor(headerSecret, label string) []byte {
	h := hmac.New(sha256.New, []byte(headerSecret))
	h.Write([]byte(label))
	return h.Sum(nil)
}

// Issue signs a token that says c. A user id that holds "|" cannot be issued: the token would not be read back as the same
// id.
//
// A member's token has five parts, and a guest's or a visitor's seven, the first of them the kind. So no token is ever read
// as one of another kind, whatever a member's user id is. (A member's from before a Drive's update has four, without the
// language: whoever had a file open then goes on.)
func Issue(key []byte, c Claims) (string, error) {
	if c.PlaceID <= 0 || c.ItemID <= 0 || c.Expires.IsZero() {
		return "", ErrToken
	}
	file := strconv.FormatInt(c.PlaceID, 10) + "|" + strconv.FormatInt(c.ItemID, 10) + "|" + strconv.FormatInt(c.Expires.UTC().Unix(), 10)
	var payload string
	switch {
	case c.Kind == Member && c.UserID != "" && !strings.Contains(c.UserID, "|") && c.ID == 0 && c.Opening == "":
		payload = c.UserID + "|" + file + "|" + c.Lang.Code()
	case (c.Kind == Guest || c.Kind == Link) && c.ID > 0 && c.UserID == "" && opening.MatchString(c.Opening):
		payload = string(c.Kind) + "|" + strconv.FormatInt(c.ID, 10) + "|" + file + "|" + c.Lang.Code() + "|" + c.Opening
	default:
		return "", ErrToken
	}
	body := base64.RawURLEncoding.EncodeToString([]byte(payload))
	return body + "." + sign(key, body), nil
}

func sign(key []byte, body string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(body))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// Check reads a token. now at or after its expiry is ErrToken, and so is a token signed with another key or altered.
func Check(key []byte, token string, now time.Time) (Claims, error) {
	body, sig, ok := strings.Cut(token, ".")
	if !ok || !hmac.Equal([]byte(sig), []byte(sign(key, body))) {
		return Claims{}, ErrToken
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		return Claims{}, ErrToken
	}
	var c Claims
	parts := strings.Split(string(raw), "|")
	switch len(parts) {
	case 4, 5:
		c.Kind, c.UserID = Member, parts[0]
		if len(parts) == 5 {
			c.Lang, ok = text.Parse(parts[4])
		}
		if c.UserID == "" || !ok {
			return Claims{}, ErrToken
		}
		parts = parts[1:4]
	case 7:
		c.Kind, c.Opening = Kind(parts[0]), parts[6]
		c.ID, err = strconv.ParseInt(parts[1], 10, 64)
		c.Lang, ok = text.Parse(parts[5])
		if err != nil || c.ID <= 0 || !ok || !opening.MatchString(c.Opening) || (c.Kind != Guest && c.Kind != Link) {
			return Claims{}, ErrToken
		}
		parts = parts[2:5]
	default:
		return Claims{}, ErrToken
	}
	place, err1 := strconv.ParseInt(parts[0], 10, 64)
	item, err2 := strconv.ParseInt(parts[1], 10, 64)
	exp, err3 := strconv.ParseInt(parts[2], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || place <= 0 || item <= 0 {
		return Claims{}, ErrToken
	}
	c.PlaceID, c.ItemID, c.Expires = place, item, time.Unix(exp, 0).UTC()
	if !now.Before(c.Expires) {
		return Claims{}, ErrToken
	}
	return c, nil
}
