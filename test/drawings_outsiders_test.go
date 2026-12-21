package test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/coder/websocket"

	"github.com/neonjelly-co/superit-drive/internal/mail/mailtest"
	"github.com/neonjelly-co/superit-drive/test/harness"
)

// Drawings for guests and visitors, over the Drive's own HTTP and WebSockets, as their pages use them.

func guestDrawing(placeID, itemID int64) string { return guestItemPath(placeID, itemID, "/drawing") }

// asks is what an outsider's page is answered before it connects: the opening it brings along from then on.
func asks(t *testing.T, c *harness.Client, path, opening string) (string, harness.Response) {
	t.Helper()
	res := c.Get(t, path+"?opening="+url.QueryEscape(opening))
	var got struct{ Opening string }
	if res.Status == http.StatusOK {
		res.JSON(t, &got)
	}
	return got.Opening, res
}

// outside opens a drawing as an outsider's page does. The browser says which page it is from.
func outside(t *testing.T, d *harness.Drive, c *harness.Client, path string) *pen {
	t.Helper()
	opening, res := asks(t, c, path, "")
	if opening == "" {
		t.Fatalf("%s: got %d %s", path, res.Status, res.Body)
	}
	return connects(t, c.From(d.Address), path, opening)
}

func connects(t *testing.T, c *harness.Client, path, opening string) *pen {
	t.Helper()
	ws, status := c.WebSocket(t, path+"?opening="+url.QueryEscape(opening))
	if ws == nil {
		t.Fatalf("the drawing was refused: %d", status)
	}
	p := &pen{t: t, ws: ws}
	p.opened = p.next("open", "closed")
	return p
}

func (p *pen) names() (names []string) {
	for _, q := range p.next("people").People {
		names = append(names, q.Name)
	}
	return names
}

// A guest who may edit and a member draw together, a visitor watches, and none of them can do more than that, whatever
// they send. Nobody is told an address, and each is told apart from a member.
func TestAGuestDrawsAndAVisitorWatches(t *testing.T) {
	t.Parallel()
	smtp := mailtest.Start(t, mailtest.Options{})
	d := harness.StartWith(t, harness.Options{Members: []harness.Member{reka}, Env: mailSettings(smtp)})
	placeID, _ := myFiles(t, d, reka)
	r := d.As(reka)
	work := madeFolder(t, r, placeID, 0, "Work")
	plan := uploadedInto(t, r, placeID, work.ID, "Plan.excalidraw", []byte(emptyDrawing))
	other := uploadedInto(t, r, placeID, 0, "Other.excalidraw", []byte(emptyDrawing))
	guest := invited(t, r, placeID, work.ID, anna, "editor", nil).Guest
	link, page := madeLink(t, d, r, placeID, work.ID, false)
	_ = link
	a, v := withCookie(d, signedIn(t, d, smtp, anna)), visitor(d)
	live := inLink(page, plan.ID, "/drawing/live")

	member := draws(t, r, placeID, plan.ID)
	annas := outside(t, d, a, guestDrawing(placeID, plan.ID))
	watching := outside(t, d, v, live)
	if annas.opened.May != "change" || watching.opened.May != "watch" {
		t.Fatalf("the guest may %q, the visitor %q", annas.opened.May, watching.opened.May)
	}
	names := watching.names()
	for len(names) < 3 {
		names = watching.names()
	}
	if len(names) != 3 || !strings.HasSuffix(names[1], " (guest)") || !strings.HasSuffix(names[2], " (visitor)") || strings.HasSuffix(names[0], ")") {
		t.Fatalf("they are called %q", names)
	}
	annas.draw("annas", "")
	for _, p := range []*pen{member, watching} {
		if m := p.next("change"); m.Elements[0]["id"] != "annas" {
			t.Fatalf("told %+v", m)
		}
	}
	member.draw("rekas", "")
	annas.next("change")
	watching.refused("theirs") // by a message made by hand
	watching.send(true, `{"id":"theirs","mimeType":"image/png","dataURL":"data:image/png;base64,AAAA"}`)
	// Where a visitor points is told to nobody; where the guest does, to everyone, the visitor too.
	watching.send(false, `{"type":"pointer","x":4711,"y":1}`)
	watching.send(false, `{"type":"pointer","x":4711,"y":2}`)
	annas.send(false, `{"type":"pointer","x":1,"y":1}`)
	for _, p := range []*pen{member, watching} {
		p.next("pointers")
	}
	holds(t, d, rekasTop+"/Work/Plan.excalidraw", "annas", "rekas")
	for _, p := range []*pen{member, annas, watching} {
		if all := strings.Join(p.heard, "\n"); strings.Contains(all, "@") || strings.Contains(all, reka.UserID) || strings.Contains(all, "theirs\",\"type") || strings.Contains(all, "4711") {
			t.Errorf("somebody is told %s", all)
		}
	}

	// Nothing else is reached, and nothing without the page having asked first, or from another site's page.
	opening, _ := asks(t, v, live, "")
	guests, _ := asks(t, a, guestDrawing(placeID, plan.ID), "")
	for _, x := range []struct {
		what string
		c    *harness.Client
		path string
	}{
		{"a visitor above the link", v.From(d.Address), inLink(page, other.ID, "/drawing/live") + "?opening=" + url.QueryEscape(opening)},
		{"a guest above their folder", a, guestDrawing(placeID, other.ID) + "?opening=" + url.QueryEscape(guests)},
		{"a visitor who did not ask", v.From(d.Address), live},
		{"a visitor with a made-up opening", v.From(d.Address), live + "?opening=AAAA.BBBB"},
		{"a visitor with a guest's opening", v.From(d.Address), live + "?opening=" + url.QueryEscape(guests)},
		{"another site's page, with a link", v.From("https://elsewhere.example"), live + "?opening=" + url.QueryEscape(opening)},
		{"another site's page, with a guest's cookie", a.From("https://elsewhere.example"), guestDrawing(placeID, plan.ID) + "?opening=" + url.QueryEscape(guests)},
		{"a visitor at the guests' address", v.From(d.Address), guestDrawing(placeID, plan.ID)},
	} {
		if ws, status := x.c.WebSocket(t, x.path); ws != nil || status < 400 {
			t.Errorf("%s: let in (%d)", x.what, status)
		}
	}

	// Taken away, it is over at once for them, and nobody else.
	ok(t, "removing the guest", uninvite(t, r, placeID, work.ID, guest.ID))
	if m := annas.next("closed"); m.Why != "no-access" {
		t.Fatalf("the guest is told %+v", m)
	}
	if res := removeLink(t, r, placeID, work.ID); res.Status != http.StatusNoContent {
		t.Fatalf("removing the link: %d", res.Status)
	}
	if m := watching.next("closed"); m.Why != "no-access" {
		t.Fatalf("the visitor is told %+v", m)
	}
	member.draw("after", "")
	for _, p := range []*pen{annas, watching} {
		if slices.ContainsFunc(p.heard, func(m string) bool { return strings.Contains(m, `"after"`) }) {
			t.Error("told of what came after")
		}
	}
	for path, c := range map[string]*harness.Client{live: v, guestDrawing(placeID, plan.ID): a} {
		if _, res := asks(t, c, path, opening); res.Status != http.StatusNotFound && res.Status != http.StatusUnauthorized {
			t.Errorf("%s: got %d", path, res.Status)
		}
	}
}

// A guest who may only see watches; a guest made a viewer goes on watching; and all end when sharing outside the project
// is switched off, or the guest signs out.
func TestAGuestsRoleInADrawing(t *testing.T) {
	t.Parallel()
	smtp := mailtest.Start(t, mailtest.Options{})
	d := harness.StartWith(t, harness.Options{Members: []harness.Member{reka}, Env: mailSettings(smtp)})
	placeID, _ := myFiles(t, d, reka)
	r := d.As(reka)
	plan := uploadedInto(t, r, placeID, 0, "Plan.excalidraw", []byte(emptyDrawing))
	guest := invited(t, r, placeID, plan.ID, anna, "editor", nil).Guest
	invited(t, r, placeID, plan.ID, bob, "viewer", nil)
	cookie := signedIn(t, d, smtp, bob)
	a, b := withCookie(d, signedIn(t, d, smtp, anna)), withCookie(d, cookie)
	path := guestDrawing(placeID, plan.ID)
	draws(t, r, placeID, plan.ID) // who may still save what the guest drew before
	annas, bobs := outside(t, d, a, path), outside(t, d, b, path)
	if bobs.opened.May != "watch" {
		t.Fatalf("a viewer may %q", bobs.opened.May)
	}
	bobs.refused("bobs")
	annas.draw("annas", "")
	ok(t, "making the guest a viewer", changeInvitation(t, r, placeID, plan.ID, guest.ID, "viewer", nil))
	if m := annas.next("may", "closed"); m.May != "watch" {
		t.Fatalf("told %+v", m)
	}
	annas.refused("late")
	holds(t, d, rekasTop+"/Plan.excalidraw", "annas")

	if res := b.Do(t, http.MethodPost, guestAPI+"/sign-out", nil); res.Status >= 300 {
		t.Fatalf("signing out: %d", res.Status)
	}
	bobs.next("closed")
	switchedOutside(t, r, false)
	if m := annas.next("closed"); m.Why != "no-access" {
		t.Fatalf("told %+v", m)
	}
}

// Opening a drawing through a link counts as one use, and connecting again as none. A visitor has the same name all that
// time, and the next one another.
func TestOpeningADrawingThroughALinkIsOneUse(t *testing.T) {
	t.Parallel()
	d := harness.Start(t, reka)
	placeID, _ := myFiles(t, d, reka)
	r := d.As(reka)
	plan := uploadedInto(t, r, placeID, 0, "Plan.excalidraw", []byte(emptyDrawing))
	_, page := madeLink(t, d, r, placeID, plan.ID, false)
	v, live := visitor(d), inLink(page, plan.ID, "/drawing/live")
	uses := func(want int64) {
		t.Helper()
		harness.Eventually(t, fmt.Sprintf("%d uses", want), func() bool { return linkOn(t, r, placeID, plan.ID).Uses == want })
	}
	if res := v.Get(t, inLink(page, plan.ID, "/drawing")); res.Status == http.StatusServiceUnavailable && strings.Contains(string(res.Body), "make build") {
		t.Log("the interface is not built (make build): its page was not looked at")
	} else if res.Status != http.StatusOK || !strings.Contains(string(res.Body), `src="/s/guest/assets/visitor-`) ||
		strings.Contains(string(res.Body), `="./`) || !strings.Contains(res.Header.Get("Content-Security-Policy"), "script-src 'self'") {
		t.Fatalf("the page: %d %s", res.Status, res.Body)
	}
	uses(0)
	opening, _ := asks(t, v, live, "")
	uses(1)
	var names []string
	for range 3 {
		if again, _ := asks(t, v, live, opening); again != opening {
			t.Fatalf("the opening %q became %q", opening, again)
		}
		p := connects(t, v.From(d.Address), live, opening)
		names = append(names, p.names()...)
		p.leave()
	}
	if len(names) != 3 || names[0] != names[1] || names[1] != names[2] {
		t.Errorf("a visitor is called %q", names)
	}
	uses(1)
	next, _ := asks(t, v, live, "")
	uses(2)
	if name := connects(t, v.From(d.Address), live, next).names(); name[len(name)-1] == names[0] {
		t.Errorf("two visitors are called %q", names[0])
	}
}

// An upload-only link opens no drawing, nor says that there is one; nor does a link while editors are for members only.
func TestWhereNoOutsiderOpensADrawing(t *testing.T) {
	t.Parallel()
	d := harness.Start(t, reka)
	placeID, _ := myFiles(t, d, reka)
	r := d.As(reka)
	in := madeFolder(t, r, placeID, 0, "In")
	plan := uploadedInto(t, r, placeID, in.ID, "Plan.excalidraw", []byte(emptyDrawing))
	_, page := madeUploadOnly(t, d, r, placeID, in.ID, false)
	nothing := func(page string) {
		t.Helper()
		for _, what := range []string{"/drawing", "/drawing/live"} {
			if res := visitor(d).Get(t, inLink(page, plan.ID, what)); res.Status != http.StatusNotFound || strings.Contains(string(res.Body), "Plan") {
				t.Errorf("%s: got %d %s", what, res.Status, res.Body)
			}
		}
	}
	nothing(page)

	plain := uploadedInto(t, r, placeID, in.ID, "Notes.txt", []byte("notes"))
	removeLink(t, r, placeID, in.ID)
	_, page = madeLink(t, d, r, placeID, in.ID, false)
	if res := visitor(d).Get(t, inLink(page, plain.ID, "/drawing")); res.Status != http.StatusNotFound {
		t.Errorf("a text file as a drawing: got %d", res.Status)
	}
	if res := visitor(d).Get(t, page); !strings.Contains(string(res.Body), fmt.Sprintf("/items/%d/drawing", plan.ID)) {
		t.Errorf("the link's page does not open the drawing: %s", res.Body)
	}
	d.Restart(t, map[string]string{"DRIVE_OUTSIDE_EDITORS": "off"})
	nothing(page)
	if res := visitor(d).Get(t, page); strings.Contains(string(res.Body), "/drawing") {
		t.Errorf("the link's page offers it: %s", res.Body)
	}
	draws(t, d.As(reka), placeID, plan.ID).draw("mine", "")
}

// With as many drawings open as outsiders may have, one more is told to wait, in words, and a member opens them all.
func TestMembersOpenDrawingsAtTheOutsidersLimit(t *testing.T) {
	t.Parallel()
	d := harness.Start(t, reka)
	placeID, _ := myFiles(t, d, reka)
	r, v := d.As(reka), visitor(d)
	work := madeFolder(t, r, placeID, 0, "Work")
	var plans []itemJSON
	for i := range 9 {
		plans = append(plans, uploadedInto(t, r, placeID, work.ID, fmt.Sprintf("Plan %d.excalidraw", i), []byte(emptyDrawing)))
	}
	_, page := madeLink(t, d, r, placeID, work.ID, false)
	_, second := madeLink(t, d, r, placeID, plans[0].ID, false)
	live := func(i int) string { return inLink(page, plans[i].ID, "/drawing/live") }
	var pens []*pen
	for i := range 8 {
		pens = append(pens, outside(t, d, v, live(i)))
	}
	if p := outside(t, d, v, live(8)); p.opened.Why != "busy" {
		t.Fatalf("a ninth drawing: %+v", p.opened)
	} else if _, _, err := p.ws.Read(t.Context()); err == nil {
		t.Fatal("it goes on")
	}
	for range 7 {
		pens = append(pens, outside(t, d, v, live(0)))
	}
	_, res := asks(t, v, live(0), "")
	var why struct{ Error string }
	if err := json.Unmarshal(res.Body, &why); err != nil || res.Status != http.StatusServiceUnavailable || !strings.Contains(why.Error, "through this link") {
		t.Fatalf("a sixteenth window: %d %s", res.Status, res.Body)
	}
	pens = append(pens, outside(t, d, v, inLink(second, plans[0].ID, "/drawing/live"))) // another link has places
	for i, p := range pens {
		if p.opened.Type != "open" {
			t.Fatalf("window %d: %+v", i, p.opened)
		}
	}
	for i := range plans {
		draws(t, r, placeID, plans[i].ID).draw("mine", "")
	}
	pens[0].next("change")
	_ = pens[1].ws.Close(websocket.StatusGoingAway, "")
	harness.Eventually(t, "a place is free again", func() bool { o, _ := asks(t, v, live(0), ""); return o != "" })
}
