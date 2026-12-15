package test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/neonjelly-co/superit-drive/test/harness"
)

func TestAMemberWithTheSecretIsTreatedAsThatMember(t *testing.T) {
	t.Parallel()
	d := harness.Start(t, reka, bence)

	for _, m := range []harness.Member{reka, bence} {
		res := d.As(m).Get(t, "/api/me")
		if res.Status != http.StatusOK {
			t.Fatalf("%s: got %d %s", m.Email, res.Status, res.Body)
		}
		var got meJSON
		res.JSON(t, &got)
		want := meJSON{UserID: m.UserID, Email: m.Email, DisplayName: m.DisplayName, Role: m.Role, Project: "Kovács Accounting"}
		if got != want {
			t.Errorf("got %+v, want %+v", got, want)
		}
	}
}

// Every address the Drive answers, and some it does not.
var everyAddress = []string{
	"/", "/favicon.svg", "/assets/index.js", "/api/me", "/api/places", "/api/places/1/items", "/api/places/1/files?name=a.txt",
	"/api/places/1/items/1/download", "/settings", "/no/such/address",
}

func TestARequestWithoutTheRightSecretIsRefusedWhateverItsIdentityHeadersSay(t *testing.T) {
	t.Parallel()
	d := harness.Start(t, reka)

	identity := http.Header{
		"Remote-User-Id": {reka.UserID},
		"Remote-Email":   {reka.Email},
		"Remote-Name":    {reka.DisplayName},
		"Remote-Role":    {reka.Role},
	}
	secrets := map[string][]string{
		"no secret":            nil,
		"an empty secret":      {""},
		"a wrong secret":       {strings.Repeat("0", len(d.Secret))},
		"the secret and more":  {d.Secret + "0"},
		"part of the secret":   {d.Secret[:len(d.Secret)-1]},
		"the secret uppercase": {strings.ToUpper(d.Secret)},
		"two secrets":          {d.Secret, d.Secret},
	}
	for name, secret := range secrets {
		h := identity.Clone()
		if secret != nil {
			h["Drive-Secret"] = secret
		}
		for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete} {
			for _, path := range everyAddress {
				res := d.WithHeaders(h).Do(t, method, path, nil)
				if res.Status != http.StatusForbidden {
					t.Errorf("%s %s with %s: got %d, want 403", method, path, name, res.Status)
				}
				if strings.Contains(string(res.Body), reka.Email) {
					t.Errorf("%s %s with %s: the answer mentions the member", method, path, name)
				}
			}
		}
	}

	// Nothing happened on the storage either: Réka's "My files" was never made.
	if _, ok := d.Storage.List(t, "My files"); ok {
		t.Error("a refused request made folders on the storage")
	}
}

func TestAPersonNotInTheMemberListIsRefused(t *testing.T) {
	t.Parallel()
	d := harness.Start(t, reka)

	stranger := harness.Member{UserID: "u-stranger", Email: "stranger@example.com", DisplayName: "Stranger", Role: "admin"}
	// Someone using a member's email address with another user id is a stranger too: the user id is the identity.
	impostor := harness.Member{UserID: "u-impostor", Email: reka.Email, DisplayName: reka.DisplayName, Role: "admin"}

	for _, who := range []harness.Member{stranger, impostor} {
		for _, path := range everyAddress {
			if res := d.As(who).Get(t, path); res.Status != http.StatusForbidden {
				t.Errorf("%s as %s: got %d, want 403", path, who.UserID, res.Status)
			}
		}
	}
}

func TestTheProxyMustSendOneMemberIDAndOneKnownRole(t *testing.T) {
	t.Parallel()
	d := harness.Start(t, reka)
	for name, h := range map[string]http.Header{
		"missing ID":     {"Remote-Role": {reka.Role}},
		"duplicate ID":   {"Remote-User-Id": {reka.UserID, reka.UserID}, "Remote-Role": {reka.Role}},
		"missing role":   {"Remote-User-Id": {reka.UserID}},
		"duplicate role": {"Remote-User-Id": {reka.UserID}, "Remote-Role": {reka.Role, reka.Role}},
		"unknown role":   {"Remote-User-Id": {reka.UserID}, "Remote-Role": {"owner"}},
	} {
		h.Set("Drive-Secret", d.Secret)
		h.Set("Remote-Email", reka.Email)
		if res := d.WithHeaders(h).Get(t, "/api/me"); res.Status != http.StatusForbidden {
			t.Errorf("%s: got %d, want 403", name, res.Status)
		}
	}
}

func TestTheMemberListIsReReadWhenItChanges(t *testing.T) {
	t.Parallel()
	d := harness.Start(t, reka)

	if res := d.As(bence).Get(t, "/api/me"); res.Status != http.StatusForbidden {
		t.Fatalf("Bence is not a member yet: got %d", res.Status)
	}

	// Bence joins.
	d.SetMembers(t, reka, bence)
	harness.Eventually(t, "Bence is let in", func() bool { return d.As(bence).Get(t, "/api/me").Status == http.StatusOK })

	// Réka leaves.
	d.SetMembers(t, bence)
	harness.Eventually(t, "Réka is refused", func() bool { return d.As(reka).Get(t, "/api/me").Status == http.StatusForbidden })

	// Bence becomes an admin once both readers see the promotion.
	promoted := bence
	promoted.Role = "admin"
	d.SetMembers(t, promoted)
	harness.Eventually(t, "Bence is an admin", func() bool {
		var me meJSON
		res := d.As(promoted).Get(t, "/api/me")
		res.JSON(t, &me)
		return me.Role == "admin"
	})
}

func TestProjectAdminAccessRequiresBothRolesDuringPromotionAndDemotion(t *testing.T) {
	t.Parallel()
	d := harness.Start(t, reka, bence)
	r := d.As(reka)
	payroll := madeSharedFolder(t, r, "Payroll")
	slip := uploadedInto(t, r, payroll.ID, 0, "November.txt", []byte("salaries"))
	path := downloadPath(payroll.ID, slip.ID)
	own, _ := myFiles(t, d, bence)
	note := uploadedInto(t, d.As(bence), own, 0, "notes.txt", []byte("notes"))

	promoted := bence
	promoted.Role = "admin"
	admin, member := d.As(promoted), d.As(bence)
	role := func(c *harness.Client) string {
		var me meJSON
		c.Get(t, "/api/me").JSON(t, &me)
		return me.Role
	}
	checkMember := func(c *harness.Client) {
		t.Helper()
		if got := role(c); got != "member" {
			t.Fatalf("Bence's role during a disagreement: %q", got)
		}
		if res := switchOutside(t, c, false); res.Status != http.StatusNotFound {
			t.Fatalf("switching sharing outside during a disagreement: %d %s", res.Status, res.Body)
		}
		if res := c.Get(t, downloadPath(own, note.ID)); res.Status != http.StatusOK || string(res.Body) != "notes" {
			t.Fatalf("My files during a disagreement: %d %s", res.Status, res.Body)
		}
		if role(r) != "admin" || !meOutside(t, r).SharingOutside.On {
			t.Fatal("Réka lost admin access or sharing outside changed")
		}
		if res := r.Get(t, path); res.Status != http.StatusOK || string(res.Body) != "salaries" {
			t.Fatalf("Réka opening Payroll during a disagreement: %d %s", res.Status, res.Body)
		}
		if res := c.Get(t, path); res.Status != http.StatusNotFound {
			t.Fatalf("Payroll during a disagreement: got %d, want 404", res.Status)
		}
	}

	// The gateway sees the promotion first.
	checkMember(admin)
	d.SetMembers(t, reka, promoted)
	harness.Eventually(t, "Drive sees the promotion", func() bool { return role(admin) == "admin" })
	if res := admin.Get(t, path); res.Status != http.StatusOK || string(res.Body) != "salaries" {
		t.Fatalf("Payroll after promotion: %d %s", res.Status, res.Body)
	}

	switchedOutside(t, admin, false)
	switchedOutside(t, admin, true)

	// The gateway sees the demotion first. A member request must not change Drive's directory.
	checkMember(member)
	if got := role(admin); got != "admin" {
		t.Fatalf("Drive's role changed before the directory update: %q", got)
	}
	d.SetMembers(t, reka, bence)
	harness.Eventually(t, "Drive sees the demotion", func() bool { return role(admin) == "member" })

	// Repeat with Drive seeing each change before the gateway.
	d.SetMembers(t, reka, promoted)
	harness.Eventually(t, "Drive sees the second promotion", func() bool { return role(admin) == "admin" })
	checkMember(member)
	switchedOutside(t, admin, false)
	switchedOutside(t, admin, true)
	d.SetMembers(t, reka, bence)
	harness.Eventually(t, "Drive sees the second demotion", func() bool { return role(admin) == "member" })
	checkMember(admin)
}

func TestABrokenDirectoryKeepsMembersOnlyUntilAnEmptyDirectoryOrRestart(t *testing.T) {
	t.Parallel()
	d := harness.Start(t, reka, bence)
	d.SetMembers(t, dora, dora)
	harness.Eventually(t, "Drive refuses the duplicate member", func() bool {
		return strings.Contains(d.Logs(), "in the list twice")
	})
	for _, m := range []harness.Member{reka, bence} {
		if res := d.As(m).Get(t, "/api/me"); res.Status != http.StatusOK {
			t.Fatalf("previous member %s: %d %s", m.Email, res.Status, res.Body)
		}
	}
	if res := d.As(dora).Get(t, "/api/me"); res.Status != http.StatusForbidden {
		t.Fatalf("member from rejected directory: %d %s", res.Status, res.Body)
	}
	d.SetMembers(t)
	harness.Eventually(t, "an empty directory denies every member", func() bool {
		return d.As(reka).Get(t, "/api/me").Status == http.StatusForbidden &&
			d.As(bence).Get(t, "/api/me").Status == http.StatusForbidden
	})

	d.SetMembers(t, dora, dora)
	if logs := d.RestartFailing(t, nil); !strings.Contains(logs, "in the list twice") {
		t.Fatalf("unexpected startup error: %s", logs)
	}
	d.SetMembers(t, dora)
	d.Restart(t, nil)
	if res := d.As(dora).Get(t, "/api/me"); res.Status != http.StatusOK {
		t.Fatalf("after repairing the directory: %d %s", res.Status, res.Body)
	}
}

func TestReusingAnEmailDoesNotTransferMyFiles(t *testing.T) {
	t.Parallel()
	d := harness.Start(t, bence)
	own, _ := myFiles(t, d, bence)
	note := uploadedInto(t, d.As(bence), own, 0, "notes.txt", []byte("notes"))
	path := downloadPath(own, note.ID)
	changed, newcomer := bence, dora
	changed.Email, newcomer.Email = "new@example.com", bence.Email
	d.SetMembers(t, changed, newcomer)
	harness.Eventually(t, "the new member joins", func() bool {
		return d.As(newcomer).Get(t, "/api/me").Status == http.StatusOK
	})
	var me meJSON
	d.As(bence).Get(t, "/api/me").JSON(t, &me)
	if me.Email != changed.Email || me.UserID != bence.UserID {
		t.Fatalf("identity with the old email header: %+v", me)
	}
	if res := d.As(changed).Get(t, path); res.Status != http.StatusOK || string(res.Body) != "notes" {
		t.Fatalf("original member opening notes: %d %s", res.Status, res.Body)
	}
	if id, items := myFiles(t, d, newcomer); id == own || len(items) != 0 {
		t.Fatalf("new member's My files: %d %v", id, items)
	}
	if res := d.As(newcomer).Get(t, path); res.Status != http.StatusNotFound {
		t.Fatalf("new member opening notes: %d %s", res.Status, res.Body)
	}
}
