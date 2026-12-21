package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/neonjelly-co/superit-drive/internal/index"
	"github.com/neonjelly-co/superit-drive/internal/members"
	"github.com/neonjelly-co/superit-drive/internal/nickname"
	"github.com/neonjelly-co/superit-drive/internal/office"
	"github.com/neonjelly-co/superit-drive/internal/text"
	"github.com/neonjelly-co/superit-drive/internal/transfers"
)

// An officeWorld is an editorWorld with Superit Office open to outsiders, at office-guests.example.com. Offer.docx is in the folder
// Clients, which the guest Anna may edit, the member Bence too, and which has a public link; Deep/Minutes.docx is further
// down in it, and Private.docx beside it, in Réka's My files.
type officeWorld struct {
	*editorWorld
	wopi             http.Handler
	private, minutes index.Item
	log              *syncBuffer
	answers          []*httptest.ResponseRecorder // every answer the editor had
}

const clients = "My files/reka@example.com/Clients/"

func newOfficeWorld(t *testing.T) *officeWorld {
	ctx := context.Background()
	w := &officeWorld{editorWorld: newEditorWorld(t, true), log: &syncBuffer{}}
	_, err := w.x.Give(ctx, w.place.ID, w.folder.ID, index.Grantee{Member: benceAsUser}, "editor", time.Now(), "u-reka", nil)
	w.must(err)
	when := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	file := func(in int64, path string) index.Item {
		name := path[strings.LastIndex(path, "/")+1:]
		w.dav.seed(path, []byte("the "+name), when)
		it, err := w.x.PutItem(ctx, w.place.ID, in, index.Seen{Name: name, Size: int64(len("the " + name)), Changed: when}, when, index.AddedBy{})
		w.must(err)
		return it
	}
	deep, err := w.x.PutItem(ctx, w.place.ID, w.folder.ID, index.Seen{Name: "Deep", Folder: true, Changed: when}, when, index.AddedBy{})
	w.must(err)
	w.offer = file(w.folder.ID, clients+"Offer.docx")
	w.minutes = file(deep.ID, clients+"Deep/Minutes.docx")
	w.private = file(0, "My files/reka@example.com/Private.docx")

	public, _ := url.Parse("https://office.example.com")
	wopi, _ := url.Parse("http://superit-drive:8081")
	disc, err := office.ParseDiscovery(strings.NewReader(`<wopi-discovery><net-zone name="external-https">
		<app name="writer"><action name="edit" ext="docx" urlsrc="https://office.example.com/browser/0a1b2c3d4e/cool.html?"/></app>
		</net-zone></wopi-discovery>`))
	w.must(err)
	inside, _ := url.Parse("http://superit-office:9980/hosting/discovery")
	outside, _ := url.Parse("https://office-guests.example.com")
	w.s.office = &OfficeConfig{Public: public, WOPI: wopi, Discovery: fixedDiscovery{disc}, Inside: inside, Outside: outside}
	w.s.log = slog.New(slog.NewTextHandler(w.log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	w.s.editors[0] = w.s.officeEditor()
	w.h, w.wopi = w.s.Handler(), w.s.WOPIHandler()
	return w
}

func (w *officeWorld) setMembers(who string) {
	l := projectOf(w.t, who)
	w.held.mu.Lock()
	defer w.held.mu.Unlock()
	w.held.l = l
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// opensOffice has who open the file in Superit Office, through the Drive's own routes.
func (w *officeWorld) opensOffice(who asker, it index.Item, headers ...string) officeOpen {
	w.t.Helper()
	if who == bence {
		return openOffice(w.t, w.h, benceAsUser, w.place.ID, it.ID, headers...)
	}
	rec := w.tryOffice(who, it, headers...)
	if rec.Code != http.StatusOK {
		w.t.Fatalf("opening %s: %d %s", it.Name, rec.Code, rec.Body)
	}
	var out officeOpen
	if who == anna {
		w.must(json.Unmarshal(rec.Body.Bytes(), &out))
		return out
	}
	m := visitorsForm.FindStringSubmatch(rec.Body.String())
	if m == nil {
		w.t.Fatalf("the visitor's page has no form: %s", rec.Body)
	}
	return officeOpen{EditorURL: html.UnescapeString(m[1]), AccessToken: html.UnescapeString(m[2])}
}

var visitorsForm = regexp.MustCompile(`(?s)<form id="open" method="post" action="([^"]*)".*name="access_token" value="([^"]*)"`)

// tryOffice is what the Drive answers a guest's page, or a visitor, that opens the file.
func (w *officeWorld) tryOffice(who asker, it index.Item, headers ...string) *httptest.ResponseRecorder {
	if who == visitor {
		return w.get(who, w.officePage(it), headers...)
	}
	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("%s/api/places/%d/items/%d/office", GuestPrefix, w.place.ID, it.ID), nil)
	req.AddCookie(&http.Cookie{Name: w.s.guestCookie(), Value: w.session})
	req.Header.Set("Origin", "https://files.example.com")
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	w.h.ServeHTTP(rec, req)
	return rec
}

// officePage is a visitor's page for the file.
func (w *officeWorld) officePage(it index.Item) string {
	return fmt.Sprintf("%s%s/items/%d/edit", PublicPrefix, w.token, it.ID)
}

// signed is a token this Drive could have made, for whatever it says.
func (w *officeWorld) signed(c office.Claims) string {
	w.t.Helper()
	if c.PlaceID == 0 {
		c.PlaceID = w.place.ID
	}
	if c.Expires.IsZero() {
		c.Expires = time.Now().Add(time.Hour)
	}
	token, err := office.Issue(w.s.officeKey, c)
	w.must(err)
	return token
}

// A wopiOp is one thing the editor can ask of the Drive.
type wopiOp struct {
	name, method, path string // path is after /wopi/files/{file}
	headers            map[string]string
}

var (
	wopiInfo   = wopiOp{name: "CheckFileInfo", method: "GET"}
	wopiGet    = wopiOp{name: "GetFile", method: "GET", path: "/contents"}
	wopiPut    = wopiOp{name: "PutFile", method: "POST", path: "/contents", headers: map[string]string{"X-WOPI-Override": "PUT"}}
	wopiNaming = wopiOp{name: "RenameFile", method: "POST", headers: map[string]string{"X-WOPI-Override": "RENAME_FILE", "X-WOPI-RequestedName": "Renamed"}}
)

// asks sends the operation for the file with the token, as the editor would, naming the time the file has now.
func (w *officeWorld) asks(op wopiOp, it index.Item, token string) *httptest.ResponseRecorder {
	w.t.Helper()
	return w.sends(op, wopiPath(w.place.ID, it.ID), it, token, strings.NewReader("changed"))
}

func (w *officeWorld) sends(op wopiOp, at string, it index.Item, token string, body io.Reader) *httptest.ResponseRecorder {
	w.t.Helper()
	headers := maps.Clone(op.headers)
	if headers == nil {
		headers = map[string]string{}
	}
	if now, err := w.x.Item(context.Background(), w.place.ID, it.ID); err == nil {
		headers["X-COOL-WOPI-Timestamp"] = now.Changed.UTC().Format(time.RFC3339)
	}
	rec := wopiDo(w.t, w.wopi, op.method, at+op.path, token, body, headers)
	w.answers = append(w.answers, rec)
	return rec
}

// answered fails unless the operation is answered with the status.
func (w *officeWorld) answered(who string, op wopiOp, it index.Item, token string, want int) *httptest.ResponseRecorder {
	w.t.Helper()
	rec := w.asks(op, it, token)
	if rec.Code != want {
		w.t.Errorf("%s: %s of %s is answered %d %s, want %d", who, op.name, it.Name, rec.Code, rec.Body, want)
	}
	return rec
}

// stored is every file on the storage, with what is in it.
func (w *officeWorld) stored() map[string]string {
	w.dav.mu.Lock()
	defer w.dav.mu.Unlock()
	out := map[string]string{}
	for path, f := range w.dav.files {
		out[path] = string(f.body)
	}
	return out
}

// The whole of what the Drive answers the editor, for every kind of person: docs/office.md has it as a table.
func TestWhatEachPersonMayDoInOffice(t *testing.T) {
	type person struct {
		name                  string
		token                 func(*officeWorld) string
		reads, saves, renames int
	}
	const (
		yes     = http.StatusOK
		no      = http.StatusNotFound
		unknown = http.StatusUnauthorized
	)
	lower := func(w *officeWorld) {
		w.must(w.x.ChangeInvitation(context.Background(), w.place.ID, w.folder.ID, w.guest.ID, "viewer", time.Time{}, "u-reka"))
	}
	for _, p := range []person{
		{name: "the owner", reads: yes, saves: yes, renames: yes, token: func(w *officeWorld) string {
			return openOffice(w.t, w.h, "u-reka", w.place.ID, w.offer.ID).AccessToken
		}},
		{name: "a member who edits", reads: yes, saves: yes, renames: yes, token: func(w *officeWorld) string {
			return w.opensOffice(bence, w.offer).AccessToken
		}},
		{name: "a member who views", reads: yes, saves: no, renames: no, token: func(w *officeWorld) string {
			_, err := w.x.Give(context.Background(), w.place.ID, w.folder.ID, index.Grantee{Member: benceAsUser}, "viewer", time.Now(), "u-reka", nil)
			w.must(err)
			return w.opensOffice(bence, w.offer).AccessToken
		}},
		{name: "a guest who edits", reads: yes, saves: yes, renames: yes, token: func(w *officeWorld) string {
			return w.opensOffice(anna, w.offer).AccessToken
		}},
		{name: "a guest who edits only the file", reads: yes, saves: yes, renames: no, token: func(w *officeWorld) string {
			_, _, err := w.x.Invite(context.Background(), w.place.ID, w.offer.ID, "anna@client.example", "editor", time.Time{}, time.Now(), "u-reka")
			w.must(err)
			lower(w)
			return w.opensOffice(anna, w.offer).AccessToken
		}},
		{name: "a guest who views", reads: yes, saves: no, renames: no, token: func(w *officeWorld) string {
			lower(w)
			return w.opensOffice(anna, w.offer).AccessToken
		}},
		{name: "a visitor", reads: yes, saves: no, renames: no, token: func(w *officeWorld) string {
			return w.opensOffice(visitor, w.offer).AccessToken
		}},
		{name: "a visitor with an upload-only link", reads: no, saves: no, renames: no, token: func(w *officeWorld) string {
			_, err := w.x.SetLinkKind(context.Background(), w.place.ID, w.folder.ID, index.UploadLink, "u-reka", false)
			w.must(err)
			if rec := w.tryOffice(visitor, w.offer); rec.Code != http.StatusNotFound {
				w.t.Errorf("an upload-only link opened a file: %d", rec.Code)
			}
			return w.signed(office.Claims{Kind: office.Link, ID: w.link.ID, Opening: office.NewOpening(), ItemID: w.offer.ID})
		}},
		{name: "nobody", reads: unknown, saves: unknown, renames: unknown, token: func(*officeWorld) string { return "" }},
	} {
		t.Run(p.name, func(t *testing.T) {
			t.Parallel()
			w := newOfficeWorld(t)
			token := p.token(w)
			before := w.stored()
			info := w.answered(p.name, wopiInfo, w.offer, token, p.reads)
			if p.reads == yes {
				var said struct{ UserCanWrite, UserCanRename, SupportsLocks, UserCanNotWriteRelative bool }
				w.must(json.Unmarshal(info.Body.Bytes(), &said))
				if said.UserCanWrite != (p.saves == yes) || said.UserCanRename != (p.renames == yes) || said.SupportsLocks || !said.UserCanNotWriteRelative {
					t.Errorf("the editor is told %s", info.Body)
				}
			}
			if got := w.answered(p.name, wopiGet, w.offer, token, p.reads); p.reads == yes && got.Body.String() != "the Offer.docx" {
				t.Errorf("the file holds %q", got.Body)
			}

			// What the Drive does for nobody. The editor is told so (SupportsLocks, UserCanNotWriteRelative).
			post := func(name string, headers ...string) wopiOp {
				op := wopiOp{name: name, method: "POST", headers: map[string]string{"X-WOPI-Override": name, "X-WOPI-Lock": "a", "X-WOPI-RequestedName": "Renamed"}}
				for i := 0; i < len(headers); i += 2 {
					op.headers[headers[i]] = headers[i+1]
				}
				return op
			}
			for _, name := range []string{"LOCK", "GET_LOCK", "REFRESH_LOCK", "UNLOCK", "PUT_RELATIVE", "DELETE", "PUT", "PUT_USER_INFO", "PUT_ACTIVITIES",
				"GET_SHARE_URL", "GET_RESTRICTED_LINK", "REVOKE_RESTRICTED_LINK", "READ_SECURE_STORE", "COBALT", "rename_file", "RENAME_FILE ", ""} {
				w.answered(p.name, post(name), w.offer, token, http.StatusNotImplemented)
				if name != "PUT" {
					put := post(name)
					put.path = "/contents"
					w.answered(p.name, put, w.offer, token, http.StatusNotImplemented)
				}
			}
			w.answered(p.name, post("LOCK", "X-WOPI-OldLock", "b"), w.offer, token, http.StatusNotImplemented) // unlock and lock again
			w.answered(p.name, post("PUT_RELATIVE", "X-WOPI-SuggestedTarget", "Mine.docx"), w.offer, token, http.StatusNotImplemented)
			for _, method := range []string{"PUT", "PATCH", "DELETE"} {
				w.answered(p.name, wopiOp{name: method, method: method}, w.offer, token, http.StatusMethodNotAllowed)
				w.answered(p.name, wopiOp{name: method, method: method, path: "/contents"}, w.offer, token, http.StatusMethodNotAllowed)
			}
			for _, path := range []string{"/ancestry", "/contents/x", "/enum_ancestry"} {
				w.answered(p.name, wopiOp{name: path, method: "GET", path: path}, w.offer, token, http.StatusNotFound)
			}
			for _, path := range []string{"/wopi/folders/1", "/wopi/folders/1/children", "/wopi/containers/1", "/wopi/ecosystem", "/wopi/settings", "/"} {
				if rec := wopiDo(t, w.wopi, "GET", path, token, nil, nil); rec.Code != http.StatusNotFound {
					t.Errorf("%s: %s is answered %d", p.name, path, rec.Code)
				}
			}
			if after := w.stored(); !maps.Equal(before, after) {
				t.Fatalf("something changed on the storage: %v", after)
			}

			w.answered(p.name, wopiPut, w.offer, token, p.saves)
			if p.saves == yes {
				before[clients+"Offer.docx"] = "changed"
			}
			w.answered(p.name, wopiNaming, w.offer, token, p.renames)
			if p.renames == yes {
				before[clients+"Renamed.docx"] = before[clients+"Offer.docx"]
				delete(before, clients+"Offer.docx")
			}
			if after := w.stored(); !maps.Equal(before, after) {
				t.Errorf("the storage holds %v, want %v", after, before)
			}
		})
	}
}

// Every way a guest's or a link's access ends, or gets less, holds for the token they have.
func TestAnOutsidersTokenIsWorthTheirAccessNow(t *testing.T) {
	ctx := context.Background()
	type may struct{ read, save int }
	var (
		all  = may{200, 200}
		view = may{200, 404}
		none = may{404, 404}
	)
	bencesLink := func(w *officeWorld) {
		w.must(w.x.RemoveLink(ctx, w.place.ID, w.folder.ID))
		_, err := w.x.MakeLink(ctx, w.place.ID, w.folder.ID, make([]byte, 32), "view", benceAsUser, time.Now(), false)
		w.must(err)
		w.link, err = w.x.LinkOn(ctx, w.folder.ID)
		w.must(err)
	}
	project := func(w *officeWorld, who string) { w.setMembers(who) }
	for name, c := range map[string]struct {
		before, change func(*officeWorld)
		guest, link    may
	}{
		"nothing": {change: func(*officeWorld) {}, guest: all, link: view},
		"the link removed": {change: func(w *officeWorld) { w.must(w.x.RemoveLink(ctx, w.place.ID, w.folder.ID)) },
			guest: all, link: none},
		"another link made in its place": {change: func(w *officeWorld) {
			_, err := w.x.MakeLink(ctx, w.place.ID, w.folder.ID, make([]byte, 32), "view", "u-reka", time.Now(), true)
			w.must(err)
		}, guest: all, link: none},
		"the link made upload-only": {change: func(w *officeWorld) {
			_, err := w.x.SetLinkKind(ctx, w.place.ID, w.folder.ID, index.UploadLink, "u-reka", false)
			w.must(err)
		}, guest: all, link: none},
		"the link's maker losing their access": {before: bencesLink, change: func(w *officeWorld) {
			w.must(w.x.TakeAway(ctx, w.place.ID, w.folder.ID, index.Grantee{Member: benceAsUser}, nil))
		}, guest: all, link: none},
		"the link's maker leaving the project": {before: bencesLink, change: func(w *officeWorld) { project(w, everybody) },
			guest: all, link: none},
		"the invitation removed": {change: func(w *officeWorld) {
			w.must(w.x.TakeAway(ctx, w.place.ID, w.folder.ID, index.Grantee{Guest: w.guest.ID}, nil))
		}, guest: none, link: view},
		"the invitation lowered to viewer": {change: func(w *officeWorld) {
			w.must(w.x.ChangeInvitation(ctx, w.place.ID, w.folder.ID, w.guest.ID, "viewer", time.Time{}, "u-reka"))
		}, guest: view, link: view},
		"the invitation ended": {change: func(w *officeWorld) {
			w.must(w.x.ChangeInvitation(ctx, w.place.ID, w.folder.ID, w.guest.ID, "editor", time.Now().Add(-time.Second), "u-reka"))
		}, guest: none, link: view},
		"the guest joining the project": {change: func(w *officeWorld) {
			project(w, everybody+benceToo+`,{"userId":"u-anna","email":"anna@client.example","displayName":"Anna","sessionVersion":1,"role":"member"}`)
		}, guest: none, link: view},
		"the owner leaving the project": {change: func(w *officeWorld) { project(w, strings.TrimPrefix(benceToo, ",")) },
			guest: none, link: none},
		"sharing outside switched off for the project": {change: func(w *officeWorld) {
			_, err := w.x.SwitchOutside(ctx, 0, true, time.Now(), "u-reka")
			w.must(err)
		}, guest: none, link: none},
		"sharing outside switched off, and on again": {change: func(w *officeWorld) {
			for _, off := range []bool{true, false} {
				_, err := w.x.SwitchOutside(ctx, 0, off, time.Now(), "u-reka")
				w.must(err)
			}
		}, guest: all, link: view},
		"outsiders kept from the editors":    {change: func(w *officeWorld) { w.s.outsideEditors = false }, guest: none, link: none},
		"outsiders kept from Superit Office": {change: func(w *officeWorld) { w.s.editors[0].outsiders = false }, guest: none, link: none},
		"the file moved to the trash": {change: func(w *officeWorld) {
			w.must(w.x.Trash(ctx, w.place.ID, w.offer.ID, time.Now(), "2026-12-21 0a0b0c0d", "u-reka"))
		}, guest: none, link: none},
		"the folder moved to the trash": {change: func(w *officeWorld) {
			w.must(w.x.Trash(ctx, w.place.ID, w.folder.ID, time.Now(), "2026-12-21 0a0b0c0d", "u-reka"))
		}, guest: none, link: none},
		"the file moved out of the folder": {change: func(w *officeWorld) {
			_, err := w.x.Relocate(ctx, w.place.ID, w.offer.ID, 0, "Offer.docx")
			w.must(err)
		}, guest: none, link: none},
		"the folder moved to another place": {change: func(w *officeWorld) {
			to, err := w.x.AddSharedFolder(ctx, "Finance", "Shared folders/Finance", "u-reka", time.Now())
			w.must(err)
			_, err = w.x.MoveToPlace(ctx, w.place.ID, w.folder.ID, to.ID, 0, "Clients", index.Left{})
			w.must(err)
		}, guest: none, link: none},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newOfficeWorld(t)
			if c.before != nil {
				c.before(w)
			}
			tokens := map[string]string{
				"the guest":   w.opensOffice(anna, w.offer).AccessToken,
				"the visitor": w.signed(office.Claims{Kind: office.Link, ID: w.link.ID, Opening: office.NewOpening(), ItemID: w.offer.ID}),
			}
			w.answered("before, the guest", wopiPut, w.offer, tokens["the guest"], 200)
			w.answered("before, the visitor", wopiGet, w.offer, tokens["the visitor"], 200)
			c.change(w)
			before := w.stored()
			for who, want := range map[string]may{"the guest": c.guest, "the visitor": c.link} {
				w.answered(who, wopiInfo, w.offer, tokens[who], want.read)
				w.answered(who, wopiGet, w.offer, tokens[who], want.read)
				w.answered(who, wopiPut, w.offer, tokens[who], want.save)
				if want.save != 200 {
					w.answered(who, wopiNaming, w.offer, tokens[who], want.save)
				}
			}
			if c.guest.save != 200 {
				if after := w.stored(); !maps.Equal(before, after) {
					t.Errorf("the storage holds %v, want %v", after, before)
				}
			}
		})
	}
}

// A link or an invitation opens what it is on, at any depth, and nothing beside or above it, whatever a token says.
func TestATokenOpensNothingOutsideWhatWasShared(t *testing.T) {
	ctx := context.Background()
	w := newOfficeWorld(t)
	for _, who := range []asker{anna, visitor} {
		w.answered("deep in the folder", wopiGet, w.minutes, w.opensOffice(who, w.minutes).AccessToken, 200)
		if rec := w.tryOffice(who, w.private); rec.Code != http.StatusNotFound {
			t.Errorf("a file beside the folder was opened: %d", rec.Code)
		}
		if rec := w.tryOffice(who, w.folder); rec.Code != http.StatusNotFound {
			t.Errorf("a folder was opened: %d", rec.Code)
		}
		if rec := w.tryOffice(who, w.sketch); rec.Code != http.StatusConflict {
			t.Errorf("a file Superit Office does not open was opened: %d", rec.Code)
		}
	}
	other, err := w.x.AddMyFiles(ctx, benceAsUser, "My files/bence@example.com")
	w.must(err)
	before := w.stored()
	ids := map[office.Kind]int64{office.Guest: w.guest.ID, office.Link: w.link.ID}
	for kind, id := range ids {
		who := string(kind)
		for _, op := range []wopiOp{wopiInfo, wopiGet, wopiPut, wopiNaming} {
			// Its token, used for another file: also one it may open.
			token := w.signed(office.Claims{Kind: kind, ID: id, Opening: office.NewOpening(), ItemID: w.offer.ID})
			w.answered(who+", with another file's token", op, w.minutes, token, 401)
			w.answered(who+", with another file's token", op, w.private, token, 401)
			for _, at := range []string{"0-0", "x", "-1-2", fmt.Sprint(w.offer.ID), fmt.Sprintf("%d-%d", other.ID, w.offer.ID), fmt.Sprintf("%d-%d-1", w.place.ID, w.offer.ID)} {
				if rec := w.sends(op, "/wopi/files/"+at, w.offer, token, strings.NewReader("changed")); rec.Code != 401 {
					t.Errorf("%s: %s of file %s is answered %d", who, op.name, at, rec.Code)
				}
			}
			// A token for that file, signed with the right key.
			for _, it := range []index.Item{w.private, w.folder} {
				w.answered(who, op, it, w.signed(office.Claims{Kind: kind, ID: id, Opening: office.NewOpening(), ItemID: it.ID}), 404)
			}
			elsewhere := w.signed(office.Claims{Kind: kind, ID: id, Opening: office.NewOpening(), PlaceID: other.ID, ItemID: w.offer.ID})
			if rec := w.sends(op, wopiPath(other.ID, w.offer.ID), w.offer, elsewhere, strings.NewReader("changed")); rec.Code != 404 {
				t.Errorf("%s: %s of the file in another place is answered %d", who, op.name, rec.Code)
			}
		}
	}
	if after := w.stored(); !maps.Equal(before, after) {
		t.Errorf("the storage holds %v, want %v", after, before)
	}
}

// A token is worth what it says only as this Drive signed it, for the kind of person it says, and until its end.
func TestForgedTokens(t *testing.T) {
	ctx := context.Background()
	w := newOfficeWorld(t)
	if w.guest.ID != w.link.ID {
		t.Fatalf("the test needs a guest and a link of one number, not %d and %d", w.guest.ID, w.link.ID)
	}
	guest, link := w.opensOffice(anna, w.offer).AccessToken, w.opensOffice(visitor, w.offer).AccessToken
	member := w.opensOffice(bence, w.offer).AccessToken
	before := w.stored()
	refused := func(what, token string, want int) {
		t.Helper()
		for _, op := range []wopiOp{wopiInfo, wopiGet, wopiPut, wopiNaming} {
			w.answered(what, op, w.offer, token, want)
		}
	}
	for i := range link {
		if token := link[:i] + flipped(link[i:]); w.asks(wopiInfo, w.offer, token).Code != 401 {
			t.Errorf("a token with character %d changed was accepted", i)
		}
	}
	// One token's words with another's signature, and words of one's own.
	words, signature := func(s string) string { a, _, _ := strings.Cut(s, "."); return a }, func(s string) string { _, b, _ := strings.Cut(s, "."); return b }
	refused("the guest's words, signed as the visitor's", words(guest)+"."+signature(link), 401)
	refused("a member's words, signed as the visitor's", words(member)+"."+signature(link), 401)
	said, err := base64.RawURLEncoding.DecodeString(words(link))
	w.must(err)
	asGuest := base64.RawURLEncoding.EncodeToString([]byte(strings.Replace(string(said), "link|", "guest|", 1)))
	refused("a visitor's token made a guest's", asGuest+"."+signature(link), 401)
	refused("a token without a signature", words(link), 401)
	refused("a token with an empty signature", words(link)+".", 401)
	otherKey, err := office.Issue(office.Key("another-secret-another-secret-0000"), office.Claims{Kind: office.Guest, ID: w.guest.ID, Opening: office.NewOpening(),
		PlaceID: w.place.ID, ItemID: w.offer.ID, Expires: time.Now().Add(time.Hour)})
	w.must(err)
	refused("a token of another Drive's", otherKey, 401)
	refused("a guest's token that has ended", w.signed(office.Claims{Kind: office.Guest, ID: w.guest.ID, Opening: office.NewOpening(), ItemID: w.offer.ID, Expires: time.Now()}), 401)
	refused("a visitor's token that has ended", w.signed(office.Claims{Kind: office.Link, ID: w.link.ID, Opening: office.NewOpening(), ItemID: w.offer.ID, Expires: time.Now()}), 401)
	refused("the link's own secret", w.token, 401)
	refused("the guest's own session", w.session, 401)

	// The sign-in headers and the cookie are not read here: the token alone says who it is.
	rec := wopiDo(t, w.wopi, http.MethodPost, wopiPath(w.place.ID, w.offer.ID)+"/contents", link, strings.NewReader("changed"), map[string]string{
		"X-WOPI-Override": "PUT", SecretHeader: secret, UserIDHeader: "u-reka", RoleHeader: "admin", "Cookie": w.s.guestCookie() + "=" + w.session,
	})
	if rec.Code != 404 {
		t.Errorf("a visitor's save with a member's headers: %d", rec.Code)
	}
	if rec := wopiDo(t, w.wopi, http.MethodGet, wopiPath(w.place.ID, w.offer.ID), "", nil, map[string]string{"Authorization": "Bearer " + member}); rec.Code != 401 {
		t.Errorf("a token in another place: %d", rec.Code)
	}
	if after := w.stored(); !maps.Equal(before, after) {
		t.Fatalf("the storage holds %v, want %v", after, before)
	}

	// The same number is another person in each kind. With the guest gone, theirs opens nothing though the link of that
	// number does; and the other way round.
	number := fmt.Sprint(w.guest.ID)
	refused("a member whose user id is the guest's number", w.signed(office.Claims{Kind: office.Member, UserID: number, ItemID: w.offer.ID}), 404)
	refused("a member whose user id is a kind", w.signed(office.Claims{Kind: office.Member, UserID: "link", ItemID: w.offer.ID}), 404)
	w.must(w.x.TakeAway(ctx, w.place.ID, w.folder.ID, index.Grantee{Guest: w.guest.ID}, nil))
	refused("the guest, taken away", guest, 404)
	w.answered("the link of the same number", wopiInfo, w.offer, link, 200)
	again, _, err := w.x.Invite(ctx, w.place.ID, w.folder.ID, "anna@client.example", "editor", time.Time{}, time.Now(), "u-reka")
	w.must(err)
	w.must(w.x.RemoveLink(ctx, w.place.ID, w.folder.ID))
	refused("the link, removed", link, 404)
	refused("the guest, invited again as another", guest, 404)
	w.answered("the guest as they are now", wopiPut, w.offer, w.signed(office.Claims{Kind: office.Guest, ID: again.ID, Opening: office.NewOpening(), ItemID: w.offer.ID}), 200)
}

// flipped is s with its first character another one.
func flipped(s string) string {
	if s[0] == 'a' {
		return "b" + s[1:]
	}
	return "a" + s[1:]
}

// A save is decided on again once the whole file is there: it can take a while.
func TestAnOutsidersSaveIsDecidedAgain(t *testing.T) {
	ctx := context.Background()
	w := newOfficeWorld(t)
	token := w.opensOffice(anna, w.offer).AccessToken
	before := w.stored()
	body := strings.NewReader("changed")
	req := httptest.NewRequest(http.MethodPost, wopiPath(w.place.ID, w.offer.ID)+"/contents?access_token="+token, body)
	req.Header.Set("X-WOPI-Override", "PUT")
	req.Header.Set("X-COOL-WOPI-Timestamp", w.offer.Changed.UTC().Format(time.RFC3339))
	var once sync.Once
	req.Body = io.NopCloser(readerFunc(func(p []byte) (int, error) {
		once.Do(func() { w.must(w.x.TakeAway(ctx, w.place.ID, w.folder.ID, index.Grantee{Guest: w.guest.ID}, nil)) })
		return body.Read(p)
	}))
	rec := httptest.NewRecorder()
	w.wopi.ServeHTTP(rec, req)
	if after := w.stored(); rec.Code != http.StatusNotFound || !maps.Equal(before, after) {
		t.Fatalf("a save by a guest removed meanwhile: %d, and the storage holds %v", rec.Code, after)
	}
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// The editor reads a file for an outsider in the outsiders' own line, which keeps no member waiting; and what waited
// there is decided on again.
func TestAnOutsidersFileWaitsInTheOutsidersLine(t *testing.T) {
	ctx := context.Background()
	w := newOfficeWorld(t)
	link, member := w.opensOffice(visitor, w.offer).AccessToken, w.opensOffice(bence, w.offer).AccessToken
	var releases []func()
	for range transfers.OutsiderSlots {
		release, err := w.s.slots.Wait(ctx, transfers.Outsiders, time.Second)
		w.must(err)
		releases = append(releases, release)
	}
	short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if _, err := w.s.slots.Wait(short, transfers.Outsiders, time.Minute); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the outsiders' line is not full: %v", err)
	}
	w.answered("a member", wopiGet, w.offer, member, 200)
	got := make(chan int)
	go func() {
		rec := httptest.NewRecorder()
		w.wopi.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, wopiPath(w.place.ID, w.offer.ID)+"/contents?access_token="+link, nil))
		got <- rec.Code
	}()
	select {
	case code := <-got:
		t.Fatalf("the visitor's file did not wait: %d", code)
	case <-time.After(200 * time.Millisecond):
	}
	w.must(w.x.RemoveLink(ctx, w.place.ID, w.folder.ID))
	releases[0]()
	if code := <-got; code != http.StatusNotFound {
		t.Fatalf("a file that waited, its link removed meanwhile: %d", code)
	}
}

// What the editor is told of whoever opens a file, and shows everyone who has it open: a name that is never an email
// address, in the language each opened it in, and an id that is made up. No answer about the file holds an address, a
// member's user id or a number of the index in any of its fields.
func TestNamesInTheEditor(t *testing.T) {
	w := newOfficeWorld(t)
	named := func(name string) string {
		b, err := json.Marshal(name)
		w.must(err)
		return strings.Replace(benceToo, `"Bence"`, string(b), 1)
	}
	made := func(who string, in text.Lang) string { return nickname.For(nameKey(secret), who, in) }
	guest := "guest|" + strconv.FormatInt(w.guest.ID, 10)
	ids := map[string]asker{}
	for _, c := range []struct {
		who          asker
		member, lang string
		name         string
	}{
		{bence, "Bence", "en", "Bence"},
		{bence, " Bence Kiss ", "hu", "Bence Kiss"},
		{bence, "Bence @ sales", "en", "Bence @ sales"},
		{bence, "bence@example.com", "en", made("member|u-bence", text.English)},
		{bence, "other@example.org", "hu", made("member|u-bence", text.Hungarian)},
		{bence, "Bence <bence@example.com>", "en", made("member|u-bence", text.English)},
		{bence, "Bence (bence@example.com)", "en", made("member|u-bence", text.English)},
		{anna, "", "en", made(guest, text.English) + " (guest)"},
		{anna, "", "hu-HU,hu;q=0.9,en;q=0.5", made(guest, text.Hungarian) + " (vendég)"},
	} {
		if c.who == bence {
			w.setMembers(everybody + named(c.member))
		}
		token := w.opensOffice(c.who, w.offer, "Accept-Language", c.lang).AccessToken
		rec := w.answered(c.name, wopiInfo, w.offer, token, 200)
		var all map[string]any
		w.must(json.Unmarshal(rec.Body.Bytes(), &all))
		if all["UserFriendlyName"] != c.name {
			t.Errorf("a person called %q is shown in %q as %q, want %q", c.member, c.lang, all["UserFriendlyName"], c.name)
		}
		for field, v := range all {
			said := fmt.Sprint(v)
			for _, private := range []string{"example.com", "example.org", "client.example", "u-bence", "u-reka", "anna", "guest|", "link|", w.token} {
				if field != "PostMessageOrigin" && strings.Contains(strings.ToLower(said), private) {
					t.Errorf("%s holds %q: %q", field, private, said)
				}
			}
		}
		id, _ := all["UserId"].(string)
		if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(id) {
			t.Errorf("the id is %q", id)
		}
		if other, known := ids[id]; known && other != c.who {
			t.Errorf("two people have the id %s", id)
		}
		ids[id] = c.who
	}
	if len(ids) != 2 { // the same person, the same id, whatever they are called
		t.Errorf("two people have %d ids", len(ids))
	}
	// The owner's id, for a member, is the one they have themselves when they open the file.
	var owner, asked struct{ UserID, OwnerID string }
	w.must(json.Unmarshal(w.answered("the owner", wopiInfo, w.offer, openOffice(t, w.h, "u-reka", w.place.ID, w.offer.ID).AccessToken, 200).Body.Bytes(), &owner))
	w.must(json.Unmarshal(w.answered("a member", wopiInfo, w.offer, w.opensOffice(bence, w.offer).AccessToken, 200).Body.Bytes(), &asked))
	if owner.UserID != asked.OwnerID || owner.UserID != owner.OwnerID || owner.UserID == asked.UserID {
		t.Errorf("the owner is %+v, and for a member %+v", owner, asked)
	}
	// Why a name is not taken is said in the guest's language too.
	op := wopiNaming
	op.headers = map[string]string{"X-WOPI-Override": "RENAME_FILE", "X-WOPI-RequestedName": " "}
	rec := w.answered("an empty name", op, w.offer, w.opensOffice(anna, w.offer, "Accept-Language", "hu").AccessToken, http.StatusPreconditionRequired)
	if !strings.Contains(rec.Body.String(), "Adj meg egy nevet.") {
		t.Errorf("a name refused in Hungarian: %s", rec.Body)
	}
	// A guest's names are held to what an outsider may call a file: "+ICo-" is U+202A, which turns the direction of text.
	op.headers["X-WOPI-RequestedName"] = "Invoice+ICo-"
	w.answered("a name that turns the text", op, w.offer, w.opensOffice(anna, w.offer).AccessToken, http.StatusPreconditionRequired)
}

// A guest is the same person in every document. Two people who came with one link are two, and each stays the same for as
// long as they have the document open: the editor asks again and again, with one token.
func TestWhoOutsidersAreInOffice(t *testing.T) {
	w := newOfficeWorld(t)
	type shown struct{ UserId, UserFriendlyName string }
	ask := func(it index.Item, token string) (p shown) {
		t.Helper()
		rec := w.answered("a file", wopiInfo, it, token, 200)
		w.must(json.Unmarshal(rec.Body.Bytes(), &p))
		for _, private := range []string{w.token, "link|", "guest|", "example"} {
			if strings.Contains(p.UserId+p.UserFriendlyName, private) {
				t.Errorf("shown as %+v", p)
			}
		}
		return p
	}
	if a, b := ask(w.offer, w.opensOffice(anna, w.offer).AccessToken), ask(w.minutes, w.opensOffice(anna, w.minutes).AccessToken); a != b {
		t.Errorf("a guest is %+v in one document and %+v in another", a, b)
	}
	ids, names := map[string]bool{}, map[string]bool{}
	for range 8 {
		token := w.opensOffice(visitor, w.offer).AccessToken
		p := ask(w.offer, token)
		if again := ask(w.offer, token); again != p {
			t.Errorf("a visitor is %+v, and then %+v", p, again)
		}
		if !strings.HasSuffix(p.UserFriendlyName, " (visitor)") {
			t.Errorf("a visitor is shown as %q", p.UserFriendlyName)
		}
		ids[p.UserId], names[p.UserFriendlyName] = true, true
	}
	if len(ids) != 8 || len(names) < 6 { // two of eight have one name about once in sixty times
		t.Errorf("eight visitors have %d ids and %d names", len(ids), len(names))
	}
	hu := w.opensOffice(visitor, w.offer, "Accept-Language", "hu").AccessToken
	if p := ask(w.offer, hu); !strings.HasSuffix(p.UserFriendlyName, " (látogató)") {
		t.Errorf("a visitor is shown in Hungarian as %q", p.UserFriendlyName)
	}
}

func TestShownName(t *testing.T) {
	s := &Server{nameKey: nameKey(secret)}
	made := nickname.For(s.nameKey, "member|u-reka", text.English)
	for name, want := range map[string]string{
		"": made, " \t ": made, "Réka": "Réka", " Réka Nagy ": "Réka Nagy", "reka@example.com": made, " reka@example.com ": made,
		"Réka <reka@example.com>": made, "Réka, reka@example.com.": made, `"reka@example.com"`: made, "<reka@example.com>": made,
		"@reka": "@reka", "Réka @ Sales": "Réka @ Sales", "Réka@": "Réka@",
	} {
		c := call{member: members.Member{UserID: "u-reka", Email: "reka@example.com", DisplayName: name}}
		if got := s.shownName(c, "", text.English); got != want {
			t.Errorf("%q is shown as %q, want %q", name, got, want)
		}
	}
	if made == nickname.For(nameKey("another secret"), "member|u-reka", text.English) {
		t.Error("the name does not depend on the secret")
	}
}

// Opening a file is one use of the link, or of the invitation. What the editor asks for after that is none, nor is
// connecting again.
func TestOpeningAFileInOfficeIsOneUse(t *testing.T) {
	w := newOfficeWorld(t)
	uses := func() (link, invitation int64) {
		l, err := w.d.LinkByID(context.Background(), w.link.ID)
		w.must(err)
		grants, err := w.d.GrantsOn(context.Background(), w.place, []int64{w.folder.ID})
		w.must(err)
		for _, g := range w.d.WithUses(grants) {
			if g.Guest == w.guest.ID {
				invitation = g.Uses
			}
		}
		return l.Uses, invitation
	}
	for n := int64(1); n <= 2; n++ {
		tokens := []string{w.opensOffice(visitor, w.offer).AccessToken, w.opensOffice(anna, w.offer).AccessToken}
		for range 3 { // connecting, and connecting again
			for _, token := range tokens {
				w.answered("an outsider", wopiInfo, w.offer, token, 200)
				w.answered("an outsider", wopiGet, w.offer, token, 200)
			}
			w.answered("the guest", wopiPut, w.offer, tokens[1], 200)
			w.answered("the visitor", wopiPut, w.offer, tokens[0], 404)
		}
		w.opensOffice(bence, w.offer)
		if link, invitation := uses(); link != n || invitation != n {
			t.Fatalf("opened %d times, the link has %d uses and the invitation %d", n, link, invitation)
		}
	}
	// Refused, or only asked about, it is no use.
	w.tryOffice(visitor, w.private)
	w.tryOffice(visitor, w.sketch)
	req := httptest.NewRequest(http.MethodHead, w.officePage(w.offer), nil)
	w.h.ServeHTTP(httptest.NewRecorder(), req)
	if link, _ := uses(); link != 2 {
		t.Fatalf("the link has %d uses", link)
	}
}

// Neither the log nor an answer to the editor holds a token, a link's address or a guest's session, and a token holds no
// other secret.
func TestNoSecretInTheLogOrAnAnswer(t *testing.T) {
	w := newOfficeWorld(t)
	guest, link := w.opensOffice(anna, w.offer).AccessToken, w.opensOffice(visitor, w.offer).AccessToken
	for _, token := range []string{guest, link} {
		said, err := base64.RawURLEncoding.DecodeString(token[:strings.Index(token, ".")])
		w.must(err)
		for _, secret := range []string{w.token, w.session, "anna"} {
			if strings.Contains(string(said), secret) || strings.Contains(token, secret) {
				t.Errorf("the token says %q", said)
			}
		}
	}
	try := func() {
		for _, token := range []string{guest, link, link + "x", w.token} {
			for _, op := range []wopiOp{wopiInfo, wopiGet, wopiPut, wopiNaming, {name: "LOCK", method: "POST"}, {name: "nothing", method: "GET", path: "/x"}} {
				w.asks(op, w.offer, token)
				w.asks(op, w.private, token)
			}
		}
	}
	try()
	// From another site's page, and with the storage and the index failing, which is logged.
	w.get(visitor, w.page(visitor), "Connection", "Upgrade", "Upgrade", "websocket", "Origin", "https://evil.example")
	delete(w.dav.files, clients+"Renamed.docx")
	try()
	w.must(w.x.Close())
	try()
	w.tryOffice(visitor, w.offer)
	w.tryOffice(anna, w.offer)
	log := w.log.String()
	for _, line := range []string{"an office request failed", "refused a change that did not come", "a request failed"} {
		if !strings.Contains(log, line) {
			t.Errorf("the log has no %q, so this tests less than it says:\n%s", line, log)
		}
	}
	all := map[string]string{"the log": log}
	for i, rec := range w.answers {
		all[fmt.Sprintf("answer %d", i)] = fmt.Sprint(rec.Header(), rec.Body)
	}
	for where, said := range all {
		for name, secret := range map[string]string{"the guest's token": guest, "the visitor's token": link, "the link's address": w.token, "the guest's session": w.session} {
			if strings.Contains(said, secret) || strings.Contains(said, url.QueryEscape(secret)) || strings.Contains(said, strings.SplitN(secret, ".", 2)[0]) {
				t.Errorf("%s holds %s: %s", where, name, said)
			}
		}
	}
}

// A guest starts a new file from the same blank ones as a member, at an address they can reach: only when signed in, and
// only these.
func TestAGuestsBlankFiles(t *testing.T) {
	w := newOfficeWorld(t)
	w.s.ui = fstest.MapFS{"templates/blank.docx": {Data: []byte("a blank document")}, "templates/blank.xlsx": {Data: []byte("a blank sheet")},
		"templates/other.docx": {Data: []byte("x")}, "index.html": {Data: []byte("the members' page")}}
	if rec := w.get(anna, GuestPrefix+"/templates/blank.docx"); rec.Code != 200 || rec.Body.String() != "a blank document" {
		t.Errorf("a guest's blank document: %d %s", rec.Code, rec.Body)
	}
	for _, name := range []string{"other.docx", "..%2Findex.html", "blank.docx/x", ""} {
		if rec := w.get(anna, GuestPrefix+"/templates/"+name); rec.Code == 200 {
			t.Errorf("a guest was given %q: %s", name, rec.Body)
		}
	}
	if rec := w.get(visitor, GuestPrefix+"/templates/blank.docx"); rec.Code == 200 {
		t.Errorf("a blank document for nobody: %d %s", rec.Code, rec.Body)
	}
}

// Superit Office takes outsiders only where it has an address for them, and they are not kept from the editors: otherwise nothing of it is there
// for them, and a token for one does nothing.
func TestOfficeTakesNoOutsidersWithoutAnAddressForThem(t *testing.T) {
	for name, without := range map[string]func(*officeWorld){
		"without an address":        func(w *officeWorld) { w.s.office.Outside = nil },
		"DRIVE_OUTSIDE_EDITORS off": func(w *officeWorld) { w.s.outsideEditors = false },
	} {
		t.Run(name, func(t *testing.T) {
			w := newOfficeWorld(t)
			guests := w.opensOffice(anna, w.offer).EditorURL
			without(w)
			w.s.editors[0] = w.s.officeEditor()
			w.h = w.s.Handler()
			for _, c := range []office.Claims{{Kind: office.Guest, ID: w.guest.ID, Opening: office.NewOpening()}, {Kind: office.Link, ID: w.link.ID, Opening: office.NewOpening()}} {
				c.ItemID = w.offer.ID
				for _, op := range []wopiOp{wopiInfo, wopiGet, wopiPut, wopiNaming} {
					w.answered(string(c.Kind), op, w.offer, w.signed(c), 404)
				}
			}
			w.answered("a member", wopiPut, w.offer, w.opensOffice(bence, w.offer).AccessToken, 200)
			for _, who := range []asker{anna, visitor} {
				if rec := w.tryOffice(who, w.offer); rec.Code != 404 {
					t.Errorf("opening the file: %d %s", rec.Code, rec.Body)
				}
			}
			if rec := w.get(visitor, fmt.Sprintf("%s%s/items/%d", PublicPrefix, w.token, w.offer.ID)); rec.Code != 200 || strings.Contains(rec.Body.String(), "/edit") {
				t.Errorf("a visitor's page offers the editor: %d %s", rec.Code, rec.Body)
			}
			if rec := w.get(anna, GuestPrefix+"/api/editors"); rec.Code != 200 || strings.Contains(rec.Body.String(), "office") {
				t.Errorf("the guests' interface is offered the editor: %d %s", rec.Code, rec.Body)
			}
			if rec := w.get(anna, GuestPrefix+"/templates/blank.docx"); rec.Code != 404 {
				t.Errorf("a guest's blank document: %d %s", rec.Code, rec.Body)
			}
			for _, rt := range w.s.editorRoutes() {
				if rt.office != 0 || strings.HasSuffix(rt.pattern, "/edit") && (rt.guest || rt.link != "") {
					t.Errorf("Superit Office has the outsiders' route %s", rt.pattern)
				}
			}
			at := strings.Replace(guests, "cool.html", "bundle.js", 1)
			for _, host := range []string{"office-guests.example.com", "files.example.com"} {
				req := httptest.NewRequest(http.MethodGet, at, nil)
				req.Host = host
				rec := httptest.NewRecorder()
				if w.h.ServeHTTP(rec, req); rec.Code != 404 {
					t.Errorf("the editor's file at %s: %d", host, rec.Code)
				}
			}
		})
	}
}
