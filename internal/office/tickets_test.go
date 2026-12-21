package office

import (
	"encoding/base64"
	"testing"
	"time"
)

func TestTickets(t *testing.T) {
	const secret = "header-secret-header-secret-000000"
	key := TicketKey(secret)
	now := time.Date(2026, 12, 21, 9, 59, 0, 0, time.UTC)
	made := map[string]bool{}
	for _, kind := range []Kind{Guest, Link} {
		ticket, err := Ticket(key, kind, 7, now)
		if err != nil || made[ticket] {
			t.Fatalf("%s: %q, %v", kind, ticket, err)
		}
		made[ticket] = true
		c, err := CheckTicket(key, ticket, now)
		if want := (Claims{Kind: kind, ID: 7, Expires: time.Date(2026, 12, 21, 19, 0, 0, 0, time.UTC)}); err != nil || c != want {
			t.Errorf("%s: read back as %+v, %v", kind, c, err)
		}
		if c.Expires.After(now.Add(TokenLifetime)) {
			t.Error("a ticket outlasts a token made with it")
		}
		if again, _ := Ticket(key, kind, 7, now.Add(-59*time.Minute)); again != ticket {
			t.Error("two tickets made within the hour are not the same, so the browser loads the editor twice")
		}
		if later, _ := Ticket(key, kind, 7, now.Add(time.Minute)); later == ticket {
			t.Error("a ticket made in the next hour ends no later")
		}
		if other, _ := Ticket(key, kind, 8, now); other == ticket {
			t.Error("two people have one ticket")
		}
		if _, err := CheckTicket(key, ticket, c.Expires); err == nil {
			t.Error("a ticket is read at its end")
		}
		if _, err := CheckTicket(key, ticket, c.Expires.Add(-time.Second)); err != nil {
			t.Error("a ticket is not read before its end")
		}
		for i := range ticket {
			if _, err := CheckTicket(key, ticket[:i]+flip(ticket[i:]), now); err == nil {
				t.Errorf("a ticket with character %d changed is read", i)
			}
		}
		if _, err := CheckTicket(TicketKey("another-secret-another-secret-0000"), ticket, now); err == nil {
			t.Error("a ticket of another Drive's is read")
		}
		// A ticket is no token, nor a token a ticket, whichever key.
		for _, k := range [][]byte{key, Key(secret)} {
			if _, err := Check(k, ticket, now); err == nil {
				t.Error("a ticket is read as a token")
			}
			token, err := Issue(k, Claims{Kind: kind, ID: 7, Opening: NewOpening(), PlaceID: 1, ItemID: 1, Expires: now.Add(time.Hour)})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := CheckTicket(key, token, now); err == nil {
				t.Error("a token is read as a ticket")
			}
		}
	}
	for _, c := range []Claims{{Kind: Member, ID: 7}, {Kind: Guest}, {Kind: Link, ID: -1}, {}} {
		if ticket, err := Ticket(key, c.Kind, c.ID, now); err == nil {
			t.Errorf("%+v has the ticket %s", c, ticket)
		}
	}
	for _, said := range []string{"", "member|7|1797900000", "guest|7", "guest|0|1797900000", "guest|7|x", "guest|7|1797900000|1", "|7|1797900000"} {
		body := base64.RawURLEncoding.EncodeToString([]byte(said))
		if c, err := CheckTicket(key, body+"."+sign(key, body), now); err == nil {
			t.Errorf("%q is read as %+v", said, c)
		}
	}
}

func TestPersonID(t *testing.T) {
	key := PersonKey("header-secret-header-secret-000000")
	ids := map[string]bool{}
	for _, who := range []struct {
		kind Kind
		id   string
	}{{Member, "u-reka"}, {Member, "7"}, {Guest, "7"}, {Link, "7"}, {Guest, "8"}, {Member, "guest|7"}} {
		id := PersonID(key, who.kind, who.id)
		if len(id) != 32 || ids[id] || PersonID(key, who.kind, who.id) != id {
			t.Errorf("%+v has the id %q", who, id)
		}
		ids[id] = true
	}
	if ids[PersonID(PersonKey("another-secret-another-secret-0000"), Member, "u-reka")] {
		t.Error("a person has one id in two Drives")
	}
}
