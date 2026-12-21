package office

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/neonjelly-co/superit-drive/internal/text"
)

func TestTokens(t *testing.T) {
	key := Key("header-secret-header-secret-000000")
	other := Key("another-secret-another-secret-0000")
	exp := time.Date(2026, 12, 8, 22, 0, 0, 0, time.UTC)
	now := exp.Add(-time.Hour)

	token, err := Issue(key, Claims{Kind: Member, UserID: "u-reka", PlaceID: 3, ItemID: 9, Expires: exp})
	if err != nil {
		t.Fatal(err)
	}
	got, err := Check(key, token, now)
	if err != nil || got != (Claims{Kind: Member, UserID: "u-reka", PlaceID: 3, ItemID: 9, Expires: exp}) {
		t.Fatalf("got %+v, %v", got, err)
	}
	if _, err := Check(key, token, exp); err == nil {
		t.Fatal("a token at its expiry was accepted")
	}
	if _, err := Check(other, token, now); err == nil {
		t.Fatal("a token signed with another key was accepted")
	}
	tampered := token[:len(token)-2] + flip(token[len(token)-2:])
	if _, err := Check(key, tampered, now); err == nil {
		t.Fatal("a tampered token was accepted")
	}
}

func TestOutsidersTokens(t *testing.T) {
	key := Key("header-secret-header-secret-000000")
	exp := time.Date(2026, 12, 8, 22, 0, 0, 0, time.UTC)
	now := exp.Add(-time.Hour)
	seen := map[string]bool{}
	for _, c := range []Claims{
		{Kind: Guest, ID: 7, Opening: "ABCDEFGHIJKLMNOPQRSTUVWXYZ", Lang: text.Hungarian, PlaceID: 3, ItemID: 9, Expires: exp},
		{Kind: Link, ID: 7, Opening: "ABCDEFGHIJKLMNOPQRSTUVWXYZ", PlaceID: 3, ItemID: 9, Expires: exp},
		{Kind: Link, ID: 7, Opening: NewOpening(), PlaceID: 3, ItemID: 9, Expires: exp},
		// Members whose user ids look like an outsider's token.
		{Kind: Member, UserID: "guest", PlaceID: 7, ItemID: 9, Expires: exp},
		{Kind: Member, UserID: "7", Lang: text.Hungarian, PlaceID: 3, ItemID: 9, Expires: exp},
	} {
		token, err := Issue(key, c)
		if err != nil || seen[token] {
			t.Fatalf("%+v: %q, %v", c, token, err)
		}
		seen[token] = true
		if got, err := Check(key, token, now); err != nil || got != c {
			t.Errorf("%+v was read back as %+v, %v", c, got, err)
		}
		if _, err := Check(key, token, exp); err == nil {
			t.Errorf("%+v was accepted at its expiry", c)
		}
		for i := range token {
			if _, err := Check(key, token[:i]+flip(token[i:]), now); err == nil {
				t.Errorf("%+v was accepted with character %d changed", c, i)
			}
		}
		if _, err := Check(key, token+"\n", now); err == nil {
			t.Errorf("%+v was accepted with a line end after it", c)
		}
	}
}

// Whoever has a file open while the Drive is updated goes on with the token they have, which does not say a language.
func TestAMembersTokenFromBefore(t *testing.T) {
	key := Key("header-secret-header-secret-000000")
	exp := time.Date(2026, 12, 8, 22, 0, 0, 0, time.UTC)
	c, err := Check(key, "dS1yZWthfDN8OXwxNzk2NzY3MjAw.wx50xlN-UTm1_0joxB82qJGr6JLaCDwyXaPg1ljwYps", exp.Add(-time.Hour))
	if want := (Claims{Kind: Member, UserID: "u-reka", PlaceID: 3, ItemID: 9, Expires: exp}); err != nil || c != want {
		t.Fatalf("it was read as %+v, %v", c, err)
	}
}

func TestTokensThatAreNotIssuedOrRead(t *testing.T) {
	key := Key("header-secret-header-secret-000000")
	exp := time.Date(2026, 12, 8, 22, 0, 0, 0, time.UTC)
	for _, c := range []Claims{
		{},
		{UserID: "u-reka", PlaceID: 3, ItemID: 9, Expires: exp},
		{Kind: Member, PlaceID: 3, ItemID: 9, Expires: exp},
		{Kind: Member, UserID: "u|reka", PlaceID: 3, ItemID: 9, Expires: exp},
		{Kind: Member, UserID: "guest|7", PlaceID: 3, ItemID: 9, Expires: exp},
		{Kind: Member, UserID: "u-reka", ID: 7, PlaceID: 3, ItemID: 9, Expires: exp},
		{Kind: Member, UserID: "u-reka", Opening: NewOpening(), PlaceID: 3, ItemID: 9, Expires: exp},
		{Kind: Guest, ID: 7, PlaceID: 3, ItemID: 9, Expires: exp},
		{Kind: Link, ID: 7, Opening: "a|b", PlaceID: 3, ItemID: 9, Expires: exp},
		{Kind: Guest, Opening: NewOpening(), PlaceID: 3, ItemID: 9, Expires: exp},
		{Kind: Guest, ID: -7, Opening: NewOpening(), PlaceID: 3, ItemID: 9, Expires: exp},
		{Kind: Link, ID: 7, Opening: NewOpening(), UserID: "u-reka", PlaceID: 3, ItemID: 9, Expires: exp},
		{Kind: "visitor", ID: 7, Opening: NewOpening(), PlaceID: 3, ItemID: 9, Expires: exp},
		{Kind: Link, ID: 7, Opening: NewOpening(), ItemID: 9, Expires: exp},
		{Kind: Link, ID: 7, Opening: NewOpening(), PlaceID: 3, Expires: exp},
		{Kind: Link, ID: 7, Opening: NewOpening(), PlaceID: 3, ItemID: 9},
	} {
		if token, err := Issue(key, c); err == nil {
			t.Errorf("%+v was issued as %s", c, token)
		}
	}
	// Signed with the right key all the same.
	const one = "|ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	for _, payload := range []string{"", "|3|9|1796767200", "|3|9|1796767200|en", "7|3|9|1796767200|", "7|3|9|1796767200|de", "7|3|9|1796767200|en|",
		"guest|7|3|9|1796767200|en", "guest|7|3|9|1796767200|en|", "guest|7|3|9|1796767200|en|x", "visitor|7|3|9|1796767200|en" + one, "guest|0|3|9|1796767200|en" + one,
		"guest|x|3|9|1796767200|en" + one, "guest|7|3|9|1796767200|" + one, "link|7|3|9|1796767200|de" + one, "link|7|0|9|1796767200|en" + one, "link|7|3|9|x|en" + one,
		"member|7|3|9|1796767200|en" + one, "link|7|3|9|1796767200|en" + one + "|more"} {
		body := base64.RawURLEncoding.EncodeToString([]byte(payload))
		if c, err := Check(key, body+"."+sign(key, body), exp.Add(-time.Hour)); err == nil {
			t.Errorf("%q was read as %+v", payload, c)
		}
	}
}

func flip(s string) string {
	if strings.HasPrefix(s, "a") {
		return "b" + s[1:]
	}
	return "a" + s[1:]
}
