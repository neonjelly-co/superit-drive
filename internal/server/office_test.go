package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/neonjelly-co/superit-drive/internal/drive"
	"github.com/neonjelly-co/superit-drive/internal/index"
	"github.com/neonjelly-co/superit-drive/internal/members"
	"github.com/neonjelly-co/superit-drive/internal/office"
	"github.com/neonjelly-co/superit-drive/internal/storage"
)

func TestOfficeEditing(t *testing.T) {
	ctx := context.Background()
	x, err := index.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	dav, store := newOfficeDAV(t)
	d := drive.New(x, store, drive.Options{})
	defer d.Stop()

	when := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	p, err := x.AddMyFiles(ctx, "u-reka", "My files/reka@example.com")
	if err != nil {
		t.Fatal(err)
	}
	dav.seed("My files/reka@example.com/Report.docx", []byte("old"), when)
	dav.seed("My files/reka@example.com/Other.docx", []byte("other"), when)
	report, err := x.PutItem(ctx, p.ID, 0, index.Seen{Name: "Report.docx", Size: 3, Changed: when}, when, index.AddedBy{})
	if err != nil {
		t.Fatal(err)
	}
	other, err := x.PutItem(ctx, p.ID, 0, index.Seen{Name: "Other.docx", Size: 5, Changed: when}, when, index.AddedBy{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := x.Give(ctx, p.ID, report.ID, index.Grantee{Member: "u-dora"}, "viewer", when, "u-reka", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := x.Give(ctx, p.ID, report.ID, index.Grantee{Member: "u-bence"}, "editor", when, "u-reka", nil); err != nil {
		t.Fatal(err)
	}

	list, err := members.Parse([]byte(`{"schemaVersion":1,"members":[
		{"userId":"u-reka","email":"reka@example.com","displayName":"Réka","sessionVersion":1,"role":"member"},
		{"userId":"u-dora","email":"dora@example.com","displayName":"Dóra","sessionVersion":1,"role":"member"},
		{"userId":"u-bence","email":"bence@example.com","displayName":"Bence","sessionVersion":1,"role":"member"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	held := &heldList{l: list}
	address, _ := url.Parse("https://files.example.com")
	wopi, _ := url.Parse("http://superit-drive:8081")
	public, _ := url.Parse("https://office.example.com")
	disc, err := office.ParseDiscovery(strings.NewReader(`<wopi-discovery><net-zone name="external-https">
		<app name="writer"><action name="edit" ext="docx" urlsrc="https://office.example.com/browser/cool.html?"/></app>
		</net-zone></wopi-discovery>`))
	if err != nil {
		t.Fatal(err)
	}
	s := New(Config{
		Address: address, HeaderSecret: secret, Members: held, Drive: d,
		Log:       slog.New(slog.DiscardHandler),
		Interface: fstest.MapFS{"index.html": {Data: []byte("the interface")}},
		Office:    &OfficeConfig{Public: public, WOPI: wopi, Discovery: fixedDiscovery{disc}},
	})
	main, wopiH := s.Handler(), s.WOPIHandler()

	// The editor page alone may frame Collabora and post to it.
	for path, want := range map[string]string{
		"/edit?place=1&item=1": "default-src 'self'; base-uri 'none'; form-action 'self' https://office.example.com; " +
			"frame-src https://office.example.com; frame-ancestors 'none'; object-src 'none'",
		"/": memberPolicy, "/api/office": memberPolicy, "/editor": memberPolicy,
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set(SecretHeader, secret)
		req.Header.Set(UserIDHeader, "u-dora")
		req.Header.Set(RoleHeader, "member")
		rec := httptest.NewRecorder()
		main.ServeHTTP(rec, req)
		if got := rec.Header().Get("Content-Security-Policy"); got != want {
			t.Errorf("the policy of %s is %q, want %q", path, got, want)
		}
	}

	viewer := openOffice(t, main, "u-dora", p.ID, report.ID)
	if viewer.CanWrite {
		t.Fatal("a viewer was told they may change the file")
	}
	if rec := wopiDo(t, wopiH, http.MethodPost, wopiPath(p.ID, report.ID)+"/contents", viewer.AccessToken, strings.NewReader("no"), map[string]string{
		"Content-Type": "application/octet-stream", "X-WOPI-Override": "PUT", "X-COOL-WOPI-Timestamp": time.Now().Format(time.RFC3339),
	}); rec.Code != http.StatusNotFound {
		t.Fatalf("a viewer's save: %d %s", rec.Code, rec.Body)
	}

	editor := openOffice(t, main, "u-bence", p.ID, report.ID)
	if !editor.CanWrite || !strings.Contains(editor.EditorURL, "WOPISrc=") {
		t.Fatalf("editor open: %+v", editor)
	}
	info := wopiDo(t, wopiH, http.MethodGet, wopiPath(p.ID, report.ID), editor.AccessToken, nil, nil)
	if info.Code != http.StatusOK || !strings.Contains(info.Body.String(), `"UserCanWrite":true`) {
		t.Fatalf("check file info: %d %s", info.Code, info.Body)
	}
	var checked struct {
		LastModifiedTime string
	}
	if err := json.Unmarshal(info.Body.Bytes(), &checked); err != nil {
		t.Fatal(err)
	}
	saved := wopiDo(t, wopiH, http.MethodPost, wopiPath(p.ID, report.ID)+"/contents", editor.AccessToken, strings.NewReader("newer"), map[string]string{
		"Content-Type": "application/octet-stream", "X-WOPI-Override": "PUT", "X-COOL-WOPI-Timestamp": checked.LastModifiedTime,
	})
	if saved.Code != http.StatusOK {
		t.Fatalf("save: %d %s", saved.Code, saved.Body)
	}
	got, err := x.Item(ctx, p.ID, report.ID)
	if err != nil || got.ID != report.ID || got.Size != 5 {
		t.Fatalf("item after save: %+v %v", got, err)
	}
	if body, ok := dav.file("My files/reka@example.com/Report.docx"); !ok || string(body) != "newer" {
		t.Fatalf("storage holds %q", body)
	}

	held.l, err = members.Parse([]byte(`{"schemaVersion":1,"members":[{"userId":"u-reka","email":"reka@example.com","displayName":"Réka","sessionVersion":1,"role":"member"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if rec := wopiDo(t, wopiH, http.MethodGet, wopiPath(p.ID, report.ID), editor.AccessToken, nil, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("a removed member: %d", rec.Code)
	}
	held.l = list

	if rec := wopiDo(t, wopiH, http.MethodGet, wopiPath(p.ID, other.ID), editor.AccessToken, nil, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("a token for another file: %d", rec.Code)
	}
	expired, err := office.Issue(office.Key(secret), office.Claims{Kind: office.Member, UserID: "u-bence", PlaceID: p.ID, ItemID: report.ID,
		Expires: time.Now().Add(-time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	if rec := wopiDo(t, wopiH, http.MethodGet, wopiPath(p.ID, report.ID), expired, nil, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("an expired token: %d", rec.Code)
	}

	info = wopiDo(t, wopiH, http.MethodGet, wopiPath(p.ID, report.ID), editor.AccessToken, nil, nil)
	if err := json.Unmarshal(info.Body.Bytes(), &checked); err != nil {
		t.Fatal(err)
	}
	dav.seed("My files/reka@example.com/Report.docx", []byte("on the storage"), when.Add(2*time.Hour))
	clash := wopiDo(t, wopiH, http.MethodPost, wopiPath(p.ID, report.ID)+"/contents", editor.AccessToken, strings.NewReader("mine"), map[string]string{
		"Content-Type": "application/octet-stream", "X-WOPI-Override": "PUT", "X-COOL-WOPI-Timestamp": checked.LastModifiedTime,
	})
	if clash.Code != http.StatusConflict || !strings.Contains(clash.Body.String(), `"COOLStatusCode":1010`) {
		t.Fatalf("a file changed meanwhile: %d %s", clash.Code, clash.Body)
	}

	// Renaming from the editor's title bar: only whoever may rename the file in the Drive. Bence edits the file but
	// may not add to Réka's My files, so he cannot rename it there or here.
	if !strings.Contains(info.Body.String(), `"SupportsRename":true`) || !strings.Contains(info.Body.String(), `"UserCanRename":false`) {
		t.Fatalf("an item editor's file info: %s", info.Body)
	}
	renameTo := func(token, requested string) *httptest.ResponseRecorder {
		return wopiDo(t, wopiH, http.MethodPost, wopiPath(p.ID, report.ID), token, strings.NewReader("the document"), map[string]string{
			"Content-Type": "application/octet-stream", "X-WOPI-Override": "RENAME_FILE", "X-WOPI-RequestedName": requested,
		})
	}
	if rec := renameTo(editor.AccessToken, "Mine"); rec.Code != http.StatusNotFound {
		t.Fatalf("an item editor's rename: %d %s", rec.Code, rec.Body)
	}
	owner := openOffice(t, main, "u-reka", p.ID, report.ID)
	if rec := wopiDo(t, wopiH, http.MethodGet, wopiPath(p.ID, report.ID), owner.AccessToken, nil, nil); !strings.Contains(rec.Body.String(), `"UserCanRename":true`) {
		t.Fatalf("the owner's file info: %s", rec.Body)
	}
	renamed := renameTo(owner.AccessToken, "Q3 +AOk-v")
	var answer struct{ Name, Url string }
	if err := json.Unmarshal(renamed.Body.Bytes(), &answer); err != nil || renamed.Code != http.StatusOK || answer.Name != "Q3 év" ||
		!strings.HasSuffix(answer.Url, wopiPath(p.ID, report.ID)) {
		t.Fatalf("rename: %d %s", renamed.Code, renamed.Body)
	}
	if got, err := x.Item(ctx, p.ID, report.ID); err != nil || got.Name != "Q3 év.docx" {
		t.Fatalf("item after rename: %+v %v", got, err)
	}
	if rec := renameTo(owner.AccessToken, "Final.DOCX"); rec.Code != http.StatusOK {
		t.Fatalf("a rename with the extension typed: %d %s", rec.Code, rec.Body)
	}
	if got, err := x.Item(ctx, p.ID, report.ID); err != nil || got.Name != "Final.docx" {
		t.Fatalf("the extension typed again: %+v %v", got, err)
	}
	taken := renameTo(owner.AccessToken, "Other")
	if taken.Code != http.StatusPreconditionRequired || !strings.Contains(taken.Body.String(), `"Message":"There is already something called “Other.docx” in that folder.`) {
		t.Fatalf("a name already there: %d %s", taken.Code, taken.Body)
	}
	if rec := renameTo(owner.AccessToken, " "); rec.Code != http.StatusPreconditionRequired {
		t.Fatalf("an empty name: %d %s", rec.Code, rec.Body)
	}
	if got, err := x.Item(ctx, p.ID, report.ID); err != nil || got.Name != "Final.docx" {
		t.Fatalf("a refused rename changed the name: %+v %v", got, err)
	}

	if rec := wopiDo(t, wopiH, http.MethodGet, "/api/office", editor.AccessToken, nil, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("the office listener answered a member route: %d", rec.Code)
	}
	req := httptest.NewRequest(http.MethodGet, "/wopi/files/"+wopiID(p.ID, report.ID), nil)
	req.Header.Set(SecretHeader, secret)
	req.Header.Set(UserIDHeader, "u-bence")
	req.Header.Set(RoleHeader, "member")
	rec := httptest.NewRecorder()
	main.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("the members' listener answered a WOPI route: %d %s", rec.Code, rec.Body)
	}
}

type heldList struct {
	mu sync.Mutex
	l  *members.List
}

func (h *heldList) Current() *members.List {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.l
}

type fixedDiscovery struct{ d *office.Discovery }

func (f fixedDiscovery) Current() *office.Discovery { return f.d }

type officeOpen struct {
	EditorURL   string `json:"editorUrl"`
	AccessToken string `json:"accessToken"`
	CanWrite    bool   `json:"canWrite"`
}

func openOffice(t *testing.T, h http.Handler, user string, place, item int64, headers ...string) officeOpen {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/places/%d/items/%d/office", place, item), nil)
	req.Header.Set(SecretHeader, secret)
	req.Header.Set(UserIDHeader, user)
	req.Header.Set(RoleHeader, "member")
	req.Header.Set("Origin", "https://files.example.com")
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("open %s: %d %s", user, rec.Code, rec.Body)
	}
	var out officeOpen
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func wopiPath(place, item int64) string {
	return "/wopi/files/" + wopiID(place, item)
}

func wopiID(place, item int64) string { return fmt.Sprintf("%d-%d", place, item) }

func wopiDo(t *testing.T, h http.Handler, method, path, token string, body io.Reader, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path+"?access_token="+url.QueryEscape(token), body)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if body != nil && req.Header.Get("Content-Type") != "" {
		// Content-Length is set by NewRequest when the body is a *strings.Reader.
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// An officeDAV is the little WebDAV a save and a download need.
type officeDAV struct {
	mu    sync.Mutex
	dirs  map[string]bool
	files map[string]officeFile
}

type officeFile struct {
	body    []byte
	changed time.Time
}

func newOfficeDAV(t *testing.T) (*officeDAV, *storage.Client) {
	t.Helper()
	m := &officeDAV{dirs: map[string]bool{"": true}, files: map[string]officeFile{}}
	srv := httptest.NewServer(m)
	t.Cleanup(srv.Close)
	base, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return m, storage.New(base, "u", "p", "/")
}

func (m *officeDAV) seed(path string, body []byte, changed time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for dir := officeParent(path); dir != ""; dir = officeParent(dir) {
		m.dirs[dir] = true
	}
	m.files[path] = officeFile{body: append([]byte(nil), body...), changed: changed.UTC().Truncate(time.Second)}
}

func (m *officeDAV) file(path string) ([]byte, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f, ok := m.files[path]
	return append([]byte(nil), f.body...), ok
}

func officeParent(key string) string {
	if i := strings.LastIndex(key, "/"); i >= 0 {
		return key[:i]
	}
	return ""
}

func (m *officeDAV) key(p string) string {
	p = strings.Trim(p, "/")
	if u, err := url.PathUnescape(p); err == nil {
		return u
	}
	return p
}

func (m *officeDAV) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key := m.key(r.URL.Path)
	switch r.Method {
	case http.MethodGet:
		m.mu.Lock()
		f, ok := m.files[key]
		m.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(f.body)))
		_, _ = w.Write(f.body)
	case "MKCOL":
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.dirs[key] {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if !m.dirs[officeParent(key)] {
			w.WriteHeader(http.StatusConflict)
			return
		}
		m.dirs[key] = true
		w.WriteHeader(http.StatusCreated)
	case http.MethodPut:
		body, _ := io.ReadAll(r.Body)
		m.mu.Lock()
		defer m.mu.Unlock()
		if !m.dirs[officeParent(key)] {
			w.WriteHeader(http.StatusConflict)
			return
		}
		if r.Header.Get("If-None-Match") == "*" {
			if _, ok := m.files[key]; ok {
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
		}
		m.files[key] = officeFile{body: body, changed: time.Now().UTC().Truncate(time.Second)}
		w.WriteHeader(http.StatusCreated)
	case "MOVE":
		dest, _ := url.Parse(r.Header.Get("Destination"))
		to := m.key(dest.Path)
		m.mu.Lock()
		defer m.mu.Unlock()
		f, ok := m.files[key]
		if !ok || !m.dirs[officeParent(to)] {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if _, exists := m.files[to]; exists && r.Header.Get("Overwrite") != "T" {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		f.changed = time.Now().UTC().Truncate(time.Second)
		m.files[to] = f
		delete(m.files, key)
		w.WriteHeader(http.StatusNoContent)
	case http.MethodDelete:
		m.mu.Lock()
		defer m.mu.Unlock()
		delete(m.files, key)
		w.WriteHeader(http.StatusNoContent)
	case "PROPFIND":
		m.mu.Lock()
		defer m.mu.Unlock()
		f, ok := m.files[key]
		if !ok && !m.dirs[key] {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		kind, length, when := "<D:resourcetype/>", "", time.Now().UTC()
		if ok {
			length = fmt.Sprintf("<D:getcontentlength>%d</D:getcontentlength>", len(f.body))
			when = f.changed
		} else {
			kind = "<D:resourcetype><D:collection/></D:resourcetype>"
		}
		w.WriteHeader(http.StatusMultiStatus)
		fmt.Fprintf(w, `<?xml version="1.0"?><D:multistatus xmlns:D="DAV:"><D:response><D:href>%s</D:href>`+
			`<D:propstat><D:prop>%s%s<D:getlastmodified>%s</D:getlastmodified></D:prop>`+
			`<D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response></D:multistatus>`,
			r.URL.Path, kind, length, when.Format(http.TimeFormat))
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}
