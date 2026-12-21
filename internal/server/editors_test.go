package server

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neonjelly-co/superit-drive/internal/access"
	"github.com/neonjelly-co/superit-drive/internal/drive"
	"github.com/neonjelly-co/superit-drive/internal/index"
	"github.com/neonjelly-co/superit-drive/internal/members"
	"github.com/neonjelly-co/superit-drive/internal/sessions"
)

// sketchPolicy is the policy of the test editor's page.
const sketchPolicy = "default-src 'self'; connect-src 'self' wss:"

// An editorWorld is a Drive with a test editor, Sketches, in the list beside Superit Office: it opens .sketch files,
// takes outsiders, and registers a session for every page it opens. Réka's My files has a folder Clients with
// Plan.sketch and Offer.docx in it; the guest Anna may edit Clients, and there is a public link on it.
type editorWorld struct {
	t       *testing.T
	x       *index.Index
	d       *drive.Drive
	dav     *officeDAV // the storage
	s       *Server
	h       http.Handler
	held    *heldList
	place   index.Place
	folder  index.Item
	sketch  index.Item
	offer   index.Item
	guest   index.Guest
	link    index.Link
	token   string // the link's
	session string // Anna's, in this browser's cookie

	mu   sync.Mutex
	open []*openSketch // every session the test editor registered
	errs []error       // what it was refused with
}

// openSketch is a session as the test editor sees it.
type openSketch struct {
	entry *sessions.Entry
	lost  chan sessions.May
}

const (
	everybody   = `{"userId":"u-reka","email":"reka@example.com","displayName":"Réka","sessionVersion":1,"role":"member"}`
	benceToo    = `,{"userId":"u-bence","email":"bence@example.com","displayName":"Bence","sessionVersion":1,"role":"member"}`
	benceAsUser = "u-bence"
)

func projectOf(t *testing.T, who string) *members.List {
	t.Helper()
	l, err := members.Parse([]byte(`{"schemaVersion":1,"members":[` + who + `]}`))
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func newEditorWorld(t *testing.T, outside bool) *editorWorld {
	ctx := context.Background()
	x, err := index.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { x.Close() })
	dav, store := newOfficeDAV(t)
	d := drive.New(x, store, drive.Options{})
	t.Cleanup(d.Stop)
	w := &editorWorld{t: t, x: x, d: d, dav: dav, held: &heldList{l: projectOf(t, everybody+benceToo)}}

	now := time.Now()
	w.place, err = x.AddMyFiles(ctx, "u-reka", "My files/reka@example.com")
	w.must(err)
	put := func(in int64, name string, folder bool) index.Item {
		it, err := x.PutItem(ctx, w.place.ID, in, index.Seen{Name: name, Folder: folder, Size: 3, Changed: now}, now, index.AddedBy{})
		w.must(err)
		return it
	}
	w.folder = put(0, "Clients", true)
	w.sketch = put(w.folder.ID, "Plan.sketch", false)
	w.offer = put(w.folder.ID, "Offer.docx", false)

	random := func(n int, fill byte) (string, []byte) {
		token := base64.RawURLEncoding.EncodeToString([]byte(strings.Repeat(string(rune(fill)), n)))
		hash := sha256.Sum256([]byte(token))
		return token, hash[:]
	}
	w.guest, _, err = x.Invite(ctx, w.place.ID, w.folder.ID, "anna@client.example", "editor", time.Time{}, now, "u-reka")
	w.must(err)
	session, sessionHash := random(32, 'a')
	w.session = session
	w.must(x.StartSession(ctx, w.guest.ID, sessionHash, now, now.Add(time.Hour), 5))
	token, tokenHash := random(drive.TokenBytes, 'b')
	w.token = token
	w.link, err = x.MakeLink(ctx, w.place.ID, w.folder.ID, tokenHash, "view", "u-reka", now, false)
	w.must(err)

	address, _ := url.Parse("https://files.example.com")
	w.s = New(Config{Address: address, HeaderSecret: secret, Members: w.held, Drive: d, OutsideEditors: outside,
		Log: slog.New(slog.DiscardHandler)})
	w.s.editors = append(w.s.editors, w.editor())
	w.h = w.s.Handler()
	keeping, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); w.s.KeepSessions(keeping) }()
	t.Cleanup(func() { stop(); <-done })
	return w
}

// editor is the test editor: the one entry that puts it everywhere.
func (w *editorWorld) editor() editor {
	page := func(rw http.ResponseWriter, r *http.Request, c call) {
		o := &openSketch{lost: make(chan sessions.May, 10)}
		var err error
		o.entry, err = w.s.enterSession(r, c, "sketches", func(now sessions.May) { o.lost <- now })
		w.mu.Lock()
		defer w.mu.Unlock()
		if err != nil {
			w.errs = append(w.errs, err)
			rw.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.open = append(w.open, o)
		_, _ = rw.Write([]byte("the editor"))
	}
	return editor{
		name: "sketches", page: "sketch", extensions: func() []string { return []string{"sketch"} }, outsiders: true,
		limits: sessions.Limits{Guest: 2, Link: 3, Outsiders: 4},
		routes: []route{
			{pattern: "GET /api/places/{place}/items/{item}/sketch", action: access.Download, place: "place", item: "item", policy: sketchPolicy, serve: page},
			{pattern: "GET " + GuestPrefix + "/api/places/{place}/items/{item}/sketch", action: access.OpenAsGuest, guest: true, place: "place", item: "item", policy: sketchPolicy, serve: page},
			{pattern: "GET " + PublicPrefix + "{token}/items/{item}/sketch", action: access.OpenThroughLink, link: "token", item: "item", policy: sketchPolicy, long: true, serve: page},
		},
	}
}

func (w *editorWorld) must(err error) {
	w.t.Helper()
	if err != nil {
		w.t.Fatal(err)
	}
}

// Who asks: the member Bence, the guest Anna, or a visitor.
type asker int

const (
	bence asker = iota
	anna
	visitor
)

// get is a request by who for an address: a member's, a guest's with their cookie, or a visitor's.
func (w *editorWorld) get(who asker, path string, headers ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	switch who {
	case bence:
		req.Header.Set(SecretHeader, secret)
		req.Header.Set(UserIDHeader, benceAsUser)
		req.Header.Set(RoleHeader, "member")
	case anna:
		req.AddCookie(&http.Cookie{Name: w.s.guestCookie(), Value: w.session})
	}
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	w.h.ServeHTTP(rec, req)
	return rec
}

func (w *editorWorld) page(who asker) string {
	switch who {
	case bence:
		return fmt.Sprintf("/api/places/%d/items/%d/sketch", w.place.ID, w.sketch.ID)
	case anna:
		return fmt.Sprintf("%s/api/places/%d/items/%d/sketch", GuestPrefix, w.place.ID, w.sketch.ID)
	}
	return fmt.Sprintf("%s%s/items/%d/sketch", PublicPrefix, w.token, w.sketch.ID)
}

// opens has who open Plan.sketch in the test editor, which lets them do may.
func (w *editorWorld) opens(who asker, may sessions.May) *openSketch {
	w.t.Helper()
	rec := w.get(who, w.page(who))
	if rec.Code != http.StatusOK {
		w.t.Fatalf("opening the sketch: %d %s %v", rec.Code, rec.Body, w.errs)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	o := w.open[len(w.open)-1]
	if got := o.entry.May(); got != may {
		w.t.Fatalf("the session may %v, want %v", got, may)
	}
	return o
}

// hears waits for the session to be told what is left of its access. Nothing in the test asks the register to look: it
// must notice by itself, well before it looks at every session anyway (sessions.Every).
func (o *openSketch) hears(t *testing.T, want sessions.May) {
	t.Helper()
	select {
	case got := <-o.lost:
		if got != want {
			t.Fatalf("the session was told %v, want %v", got, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("the session was told nothing, want %v", want)
	}
}

func (o *openSketch) hearsNothing(t *testing.T) {
	t.Helper()
	select {
	case got := <-o.lost:
		t.Fatalf("the session was told %v, and nothing it should hear of happened", got)
	default:
	}
}

// Every way access ends closes what is open because of it, and leaves alone what is not.
func TestWhatClosesAnOpenFile(t *testing.T) {
	ctx := context.Background()
	member := func(id string) index.Grantee { return index.Grantee{Member: id} }
	give := func(w *editorWorld, item int64, role string) {
		_, err := w.x.Give(ctx, w.place.ID, item, member(benceAsUser), role, time.Now(), "u-reka", nil)
		w.must(err)
	}
	const (
		gone   = sessions.Nothing
		view   = sessions.View
		change = sessions.Change
	)
	stays := sessions.May(-1)
	for name, c := range map[string]struct {
		before              func(*editorWorld)
		change              func(*editorWorld)
		member, guest, link sessions.May
	}{
		"the link removed": {change: func(w *editorWorld) { w.must(w.x.RemoveLink(ctx, w.place.ID, w.folder.ID)) },
			member: stays, guest: stays, link: gone},
		"another link made in its place": {change: func(w *editorWorld) {
			_, err := w.x.MakeLink(ctx, w.place.ID, w.folder.ID, make([]byte, 32), "view", "u-reka", time.Now(), true)
			w.must(err)
		}, member: stays, guest: stays, link: gone},
		"the link made upload-only": {change: func(w *editorWorld) {
			_, err := w.x.SetLinkKind(ctx, w.place.ID, w.folder.ID, index.UploadLink, "u-reka", false)
			w.must(err)
		}, member: stays, guest: stays, link: gone},
		"the invitation removed": {change: func(w *editorWorld) {
			w.must(w.x.TakeAway(ctx, w.place.ID, w.folder.ID, index.Grantee{Guest: w.guest.ID}, nil))
		}, member: stays, guest: gone, link: stays},
		"the invitation lowered to viewer": {change: func(w *editorWorld) {
			w.must(w.x.ChangeInvitation(ctx, w.place.ID, w.folder.ID, w.guest.ID, "viewer", time.Time{}, "u-reka"))
		}, member: stays, guest: view, link: stays},
		"the invitation ending": {change: func(w *editorWorld) {
			w.must(w.x.ChangeInvitation(ctx, w.place.ID, w.folder.ID, w.guest.ID, "editor", time.Now().Add(1500*time.Millisecond), "u-reka"))
		}, member: stays, guest: gone, link: stays},
		"the guest signing out": {change: func(w *editorWorld) {
			req := httptest.NewRequest(http.MethodPost, GuestPrefix+"/api/sign-out", nil)
			req.Header.Set("Origin", "https://files.example.com")
			req.AddCookie(&http.Cookie{Name: w.s.guestCookie(), Value: w.session})
			rec := httptest.NewRecorder()
			w.h.ServeHTTP(rec, req)
			if rec.Code != http.StatusNoContent {
				w.t.Fatalf("signing out: %d %s", rec.Code, rec.Body)
			}
		}, member: stays, guest: gone, link: stays},
		"the share removed": {change: func(w *editorWorld) {
			w.must(w.x.TakeAway(ctx, w.place.ID, w.folder.ID, member(benceAsUser), nil))
		}, member: gone, guest: stays, link: stays},
		"the share lowered to viewer": {change: func(w *editorWorld) { give(w, w.folder.ID, "viewer") },
			member: view, guest: stays, link: stays},
		"one of two shares removed": {before: func(w *editorWorld) { give(w, w.sketch.ID, "editor") }, change: func(w *editorWorld) {
			w.must(w.x.TakeAway(ctx, w.place.ID, w.sketch.ID, member(benceAsUser), nil))
		}, member: stays, guest: stays, link: stays},
		"the member removed from the project": {change: func(w *editorWorld) {
			l := projectOf(w.t, everybody)
			w.held.mu.Lock()
			defer w.held.mu.Unlock()
			w.held.l = l
		}, member: gone, guest: stays, link: stays},
		"sharing outside switched off for the project": {change: func(w *editorWorld) {
			_, err := w.x.SwitchOutside(ctx, 0, true, time.Now(), "u-reka")
			w.must(err)
		}, member: stays, guest: gone, link: gone},
		"the file moved to the trash": {change: func(w *editorWorld) {
			w.must(w.x.Trash(ctx, w.place.ID, w.sketch.ID, time.Now(), "2026-12-21 0a0b0c0d", "u-reka"))
		}, member: gone, guest: gone, link: gone},
		"the folder above it moved to the trash": {change: func(w *editorWorld) {
			w.must(w.x.Trash(ctx, w.place.ID, w.folder.ID, time.Now(), "2026-12-21 0a0b0c0d", "u-reka"))
		}, member: gone, guest: gone, link: gone},
		"the file moved out of the folder that was shared": {change: func(w *editorWorld) {
			_, err := w.x.Relocate(ctx, w.place.ID, w.sketch.ID, 0, "Plan.sketch")
			w.must(err)
		}, member: gone, guest: gone, link: gone},
		"the file renamed": {change: func(w *editorWorld) {
			_, err := w.x.Relocate(ctx, w.place.ID, w.sketch.ID, w.folder.ID, "Plan B.sketch")
			w.must(err)
		}, member: stays, guest: stays, link: stays},
		"the folder moved to another place, with what was given on it": {change: func(w *editorWorld) {
			to, err := w.x.AddSharedFolder(ctx, "Finance", "Shared folders/Finance", "u-reka", time.Now())
			w.must(err)
			_, err = w.x.MoveToPlace(ctx, w.place.ID, w.folder.ID, to.ID, 0, "Clients", index.Left{})
			w.must(err)
		}, member: gone, guest: gone, link: gone},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newEditorWorld(t, true)
			give(w, w.folder.ID, "editor")
			if c.before != nil {
				c.before(w)
			}
			open := map[string]*openSketch{"the member": w.opens(bence, change), "the guest": w.opens(anna, change), "the visitor": w.opens(visitor, view)}
			c.change(w)
			want := map[string]sessions.May{"the member": c.member, "the guest": c.guest, "the visitor": c.link}
			for who, o := range open {
				if want[who] != stays {
					t.Log(who)
					o.hears(t, want[who])
				}
			}
			// Whoever keeps their access: the register has looked once more by the time a session of its own is lowered.
			w.settled()
			for who, o := range open {
				if want[who] == stays {
					t.Log(who)
					o.hearsNothing(t)
				}
			}
		})
	}
}

// settled returns once the register has asked about every session since the call.
func (w *editorWorld) settled() {
	asked := make(chan struct{}, 100)
	e, err := w.s.sessions.Enter(context.Background(), sessions.Session{Editor: "sketches", Lost: func(sessions.May) {},
		Check: func(context.Context) (sessions.May, time.Time, error) {
			asked <- struct{}{}
			return sessions.Change, time.Time{}, nil
		}})
	w.must(err)
	defer e.Leave()
	<-asked // by Enter
	for range 2 {
		// The first round may have begun with another session and before the call; the second is all after it.
		w.s.sessions.Again()
		<-asked
	}
}

// A shared folder's own switch, and a whole shared folder in the trash.
func TestWhatClosesAnOpenFileInASharedFolder(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		change  func(*editorWorld, index.Place)
		members bool
	}{
		"sharing outside switched off for the shared folder": {change: func(w *editorWorld, p index.Place) {
			_, err := w.x.SwitchOutside(ctx, p.ID, true, time.Now(), "u-reka")
			w.must(err)
		}},
		"the shared folder deleted": {members: true, change: func(w *editorWorld, p index.Place) {
			w.must(w.x.DeleteSharedFolder(ctx, p.ID, time.Now(), "2026-12-21 0a0b0c0d"))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newEditorWorld(t, true)
			p, err := w.x.AddSharedFolder(ctx, "Finance", "Shared folders/Finance", "u-reka", time.Now())
			w.must(err)
			_, err = w.x.MoveToPlace(ctx, w.place.ID, w.folder.ID, p.ID, 0, "Clients", index.Left{})
			w.must(err)
			w.place = p
			_, err = w.x.Give(ctx, p.ID, 0, index.Grantee{Member: benceAsUser}, "editor", time.Now(), "u-reka", nil)
			w.must(err)
			member, guest, link := w.opens(bence, sessions.Change), w.opens(anna, sessions.Change), w.opens(visitor, sessions.View)
			c.change(w, p)
			guest.hears(t, sessions.Nothing)
			link.hears(t, sessions.Nothing)
			if c.members {
				member.hears(t, sessions.Nothing)
				return
			}
			w.settled()
			member.hearsNothing(t)
		})
	}
}

// The editor's limits hold for whoever comes from outside, and for no member.
func TestAnEditorsLimits(t *testing.T) {
	w := newEditorWorld(t, true)
	_, err := w.x.Give(context.Background(), w.place.ID, w.folder.ID, index.Grantee{Member: benceAsUser}, "viewer", time.Now(), "u-reka", nil)
	w.must(err)
	refused := func(who asker, want error) {
		t.Helper()
		if rec := w.get(who, w.page(who)); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("one too many was answered %d %s", rec.Code, rec.Body)
		}
		if got := w.errs[len(w.errs)-1]; !errors.Is(got, want) {
			t.Fatalf("refused with %v, want %v", got, want)
		}
	}
	first := w.opens(anna, sessions.Change)
	w.opens(anna, sessions.Change)
	refused(anna, sessions.ErrGuestFull)
	w.opens(visitor, sessions.View)
	w.opens(visitor, sessions.View)
	refused(visitor, sessions.ErrFull)
	for range 6 {
		w.opens(bence, sessions.View)
	}
	first.entry.Leave()
	w.opens(visitor, sessions.View)
	refused(visitor, sessions.ErrLinkFull)
}

// One entry in the list is all it takes: its routes answer with its own policy, and only there; the link's page and the
// guests' list have it.
func TestAnEditorInTheList(t *testing.T) {
	w := newEditorWorld(t, true)
	_, err := w.x.Give(context.Background(), w.place.ID, w.folder.ID, index.Grantee{Member: benceAsUser}, "editor", time.Now(), "u-reka", nil)
	w.must(err)
	editorsOf := func(who asker, path string) map[string][]string {
		t.Helper()
		rec := w.get(who, path)
		var out struct {
			Editors []struct {
				Name       string
				Extensions []string
			}
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
		list := map[string][]string{}
		for _, e := range out.Editors {
			list[e.Name] = e.Extensions
		}
		return list
	}
	// Superit Office is not available here (no Collabora), and Sketches is all the same.
	want := map[string][]string{"sketches": {"sketch"}}
	if got := editorsOf(bence, "/api/editors"); !reflect.DeepEqual(got, want) {
		t.Fatalf("a member's editors are %v", got)
	}
	if got := editorsOf(anna, GuestPrefix+"/api/editors"); !reflect.DeepEqual(got, want) {
		t.Fatalf("a guest's editors are %v", got)
	}
	open := fmt.Sprintf(`href="%s%s/items/%d/sketch"`, PublicPrefix, w.token, w.sketch.ID)
	if body := w.get(visitor, PublicPrefix+w.token).Body.String(); !strings.Contains(body, open) {
		t.Fatalf("the link's page has no Open for the sketch:\n%s", body)
	}
	for _, who := range []asker{bence, anna, visitor} {
		rec := w.get(who, w.page(who))
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Security-Policy") != sketchPolicy {
			t.Errorf("the editor's page: %d, policy %q", rec.Code, rec.Header().Get("Content-Security-Policy"))
		}
	}
	if got := w.get(bence, "/api/editors").Header().Get("Content-Security-Policy"); got != memberPolicy {
		t.Errorf("another answer has the policy %q", got)
	}
	// Refused, it is an answer like any other.
	w.session = strings.Repeat("x", 43)
	if rec := w.get(anna, w.page(anna)); rec.Code != http.StatusUnauthorized || rec.Header().Get("Content-Security-Policy") != memberPolicy {
		t.Errorf("refused: %d, policy %q", rec.Code, rec.Header().Get("Content-Security-Policy"))
	}
}

// With DRIVE_OUTSIDE_EDITORS off, or for an editor that takes none, outsiders have nothing of it, and members all.
func TestEditorsKeptFromOutsiders(t *testing.T) {
	w := newEditorWorld(t, false)
	_, err := w.x.Give(context.Background(), w.place.ID, w.folder.ID, index.Grantee{Member: benceAsUser}, "editor", time.Now(), "u-reka", nil)
	w.must(err)
	w.opens(bence, sessions.Change)
	for _, who := range []asker{anna, visitor} {
		if rec := w.get(who, w.page(who)); rec.Code != http.StatusNotFound {
			t.Errorf("an outsider's page: %d", rec.Code)
		}
	}
	if body := w.get(anna, GuestPrefix+"/api/editors").Body.String(); strings.TrimSpace(body) != `{"editors":[]}` {
		t.Errorf("a guest's editors are %s", body)
	}
	if body := w.get(visitor, PublicPrefix+w.token).Body.String(); strings.Contains(body, "/sketch\"") || !strings.Contains(body, "Plan.sketch") {
		t.Errorf("the link's page:\n%s", body)
	}
	if got := w.s.outsidersLimits("sketches"); got != (sessions.Limits{}) {
		t.Errorf("outsiders may have %+v open", got)
	}

	on := newEditorWorld(t, true)
	if on.s.takesOutsiders(on.s.editors[0]) {
		t.Fatal("Superit Office takes outsiders")
	}
	if got := on.s.outsidersLimits("office"); got != (sessions.Limits{}) {
		t.Errorf("outsiders may have %+v open in Superit Office", got)
	}
}

// A page on another site can have a browser open a WebSocket to the Drive, with its cookies: it must come from the
// Drive's own page, though it is a GET.
func TestAWebSocketMustComeFromTheDrivesOwnPages(t *testing.T) {
	w := newEditorWorld(t, true)
	_, err := w.x.Give(context.Background(), w.place.ID, w.folder.ID, index.Grantee{Member: benceAsUser}, "editor", time.Now(), "u-reka", nil)
	w.must(err)
	for _, who := range []asker{bence, anna, visitor} {
		for origin, want := range map[string]int{"": 403, "https://evil.example": 403, "https://files.example.com": 200} {
			headers := []string{"Connection", "Upgrade", "Upgrade", "WebSocket"}
			if origin != "" {
				headers = append(headers, "Origin", origin)
			}
			if rec := w.get(who, w.page(who), headers...); rec.Code != want {
				t.Errorf("asker %d, a WebSocket from %q: %d, want %d", who, origin, rec.Code, want)
			}
		}
	}
}

// A visitor's address is the link's secret: a refused WebSocket is logged with its route instead.
func TestTheLogNamesNoPublicLinksAddress(t *testing.T) {
	w := newEditorWorld(t, true)
	var log strings.Builder
	w.s.log = slog.New(slog.NewTextHandler(&log, nil))
	w.get(visitor, w.page(visitor), "Connection", "Upgrade", "Upgrade", "websocket", "Origin", "https://evil.example")
	if got := log.String(); strings.Contains(got, w.token) || !strings.Contains(got, `path="GET /s/{token}/items/{item}/sketch"`) {
		t.Fatalf("the log says %s", got)
	}
}
