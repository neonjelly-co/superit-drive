package office

import (
	"strings"
	"testing"
	"time"
)

func TestTokens(t *testing.T) {
	key := Key("header-secret-header-secret-000000")
	other := Key("another-secret-another-secret-0000")
	exp := time.Date(2026, 12, 8, 22, 0, 0, 0, time.UTC)
	now := exp.Add(-time.Hour)

	token, err := Issue(key, "u-reka", 3, 9, exp)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Check(key, token, now)
	if err != nil || got.UserID != "u-reka" || got.PlaceID != 3 || got.ItemID != 9 || !got.Expires.Equal(exp) {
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
	if _, err := Issue(key, "u|reka", 3, 9, exp); err == nil {
		t.Fatal("a user id holding a bar was issued")
	}
}

func flip(s string) string {
	if strings.HasPrefix(s, "a") {
		return "b" + s[1:]
	}
	return "a" + s[1:]
}
