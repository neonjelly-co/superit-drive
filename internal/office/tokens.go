package office

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"time"
)

// TokenLifetime is how long an editor may use one token. Every call checks access again, so the token alone grants
// nothing once access is taken away; it only says which member and which file the call is about.
const TokenLifetime = 10 * time.Hour

// Claims is what a token says: who, which file, and until when.
type Claims struct {
	UserID  string
	PlaceID int64
	ItemID  int64
	Expires time.Time
}

// ErrToken is a token that is not one this Drive issued, or that has run out.
var ErrToken = errors.New("the office token is not valid")

// Key is the key tokens are signed with, made from the header secret the way the guests' codes are: the index never
// holds it, and a new secret ends every token at once.
func Key(headerSecret string) []byte {
	h := hmac.New(sha256.New, []byte(headerSecret))
	h.Write([]byte("superit-drive: office tokens"))
	return h.Sum(nil)
}

// Issue signs a token for one member and one file, until expires. A user id that holds "|" cannot be issued: the
// token would not be read back as the same id.
func Issue(key []byte, userID string, placeID, itemID int64, expires time.Time) (string, error) {
	if userID == "" || strings.Contains(userID, "|") || placeID <= 0 || itemID <= 0 || expires.IsZero() {
		return "", ErrToken
	}
	payload := userID + "|" + strconv.FormatInt(placeID, 10) + "|" + strconv.FormatInt(itemID, 10) + "|" +
		strconv.FormatInt(expires.UTC().Unix(), 10)
	body := base64.RawURLEncoding.EncodeToString([]byte(payload))
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(body))
	return body + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

// Check reads a token. now at or after its expiry is ErrToken, and so is a token signed with another key or altered.
func Check(key []byte, token string, now time.Time) (Claims, error) {
	body, sig, ok := strings.Cut(token, ".")
	if !ok || body == "" || sig == "" || strings.Contains(sig, ".") {
		return Claims{}, ErrToken
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(body))
	got, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil || !hmac.Equal(got, mac.Sum(nil)) {
		return Claims{}, ErrToken
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		return Claims{}, ErrToken
	}
	parts := strings.Split(string(raw), "|")
	if len(parts) != 4 || parts[0] == "" {
		return Claims{}, ErrToken
	}
	place, err1 := strconv.ParseInt(parts[1], 10, 64)
	item, err2 := strconv.ParseInt(parts[2], 10, 64)
	exp, err3 := strconv.ParseInt(parts[3], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || place <= 0 || item <= 0 {
		return Claims{}, ErrToken
	}
	expires := time.Unix(exp, 0).UTC()
	if !now.Before(expires) {
		return Claims{}, ErrToken
	}
	return Claims{UserID: parts[0], PlaceID: place, ItemID: item, Expires: expires}, nil
}
