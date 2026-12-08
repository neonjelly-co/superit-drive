package drive

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neonjelly-co/superit-drive/internal/index"
	"github.com/neonjelly-co/superit-drive/internal/storage"
)

// A small WebDAV server: the folders and files a save needs, and nothing else.
type memDAV struct {
	mu    sync.Mutex
	dirs  map[string]bool
	files map[string]memFile
	full  bool
}

type memFile struct {
	body    []byte
	changed time.Time
}

func newMemDAV(t *testing.T) (*memDAV, *storage.Client) {
	t.Helper()
	m := &memDAV{dirs: map[string]bool{"": true}, files: map[string]memFile{}}
	srv := httptest.NewServer(m)
	t.Cleanup(srv.Close)
	base, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return m, storage.New(base, "u", "p", "/")
}

func (m *memDAV) key(p string) string {
	p = strings.Trim(p, "/")
	if u, err := url.PathUnescape(p); err == nil {
		p = u
	}
	return p
}

func (m *memDAV) parent(key string) string {
	if i := strings.LastIndex(key, "/"); i >= 0 {
		return key[:i]
	}
	return ""
}

func (m *memDAV) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key := m.key(r.URL.Path)
	switch r.Method {
	case "MKCOL":
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.dirs[key] || m.hasFile(key) {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if !m.dirs[m.parent(key)] {
			w.WriteHeader(http.StatusConflict)
			return
		}
		m.dirs[key] = true
		w.WriteHeader(http.StatusCreated)
	case http.MethodPut:
		body, _ := io.ReadAll(r.Body)
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.full {
			w.WriteHeader(http.StatusInsufficientStorage)
			return
		}
		if !m.dirs[m.parent(key)] {
			w.WriteHeader(http.StatusConflict)
			return
		}
		if r.Header.Get("If-None-Match") == "*" && m.hasFile(key) {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		m.files[key] = memFile{body: body, changed: time.Now().UTC().Truncate(time.Second)}
		w.WriteHeader(http.StatusCreated)
	case "MOVE":
		dest, err := url.Parse(r.Header.Get("Destination"))
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		to := m.key(dest.Path)
		m.mu.Lock()
		defer m.mu.Unlock()
		f, ok := m.files[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if !m.dirs[m.parent(to)] {
			w.WriteHeader(http.StatusConflict)
			return
		}
		if m.hasFile(to) && r.Header.Get("Overwrite") != "T" {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		if m.dirs[to] {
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
		if _, ok := m.files[key]; !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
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
		kind := "<D:resourcetype/>"
		length := ""
		when := time.Now().UTC()
		if ok {
			length = fmt.Sprintf("<D:getcontentlength>%d</D:getcontentlength>", len(f.body))
			when = f.changed
		} else {
			kind = "<D:resourcetype><D:collection/></D:resourcetype>"
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusMultiStatus)
		fmt.Fprintf(w, `<?xml version="1.0"?><D:multistatus xmlns:D="DAV:"><D:response><D:href>%s</D:href>`+
			`<D:propstat><D:prop>%s%s<D:getlastmodified>%s</D:getlastmodified></D:prop>`+
			`<D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response></D:multistatus>`,
			r.URL.Path, kind, length, when.Format(http.TimeFormat))
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (m *memDAV) hasFile(key string) bool {
	_, ok := m.files[key]
	return ok
}

func (m *memDAV) seed(path string, body []byte, changed time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for dir := m.parent(path); dir != ""; dir = m.parent(dir) {
		m.dirs[dir] = true
	}
	m.files[path] = memFile{body: append([]byte(nil), body...), changed: changed.UTC().Truncate(time.Second)}
}

func (m *memDAV) file(path string) (memFile, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f, ok := m.files[path]
	return f, ok
}

func (m *memDAV) uploadsLeft() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for k := range m.files {
		if strings.HasPrefix(k, ".superit-drive/uploads/") {
			n++
		}
	}
	return n
}

func TestSaveKeepsTheItemAndItsShare(t *testing.T) {
	ctx := context.Background()
	x, err := index.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	dav, store := newMemDAV(t)
	d := New(x, store, Options{})
	defer d.Stop()

	p, err := x.AddMyFiles(ctx, "u-reka", "My files/reka@example.com")
	if err != nil {
		t.Fatal(err)
	}
	when := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	dav.seed("My files/reka@example.com/Report.docx", []byte("old"), when)
	it, err := x.PutItem(ctx, p.ID, 0, index.Seen{Name: "Report.docx", Size: 3, Changed: when}, when, index.AddedBy{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := x.Give(ctx, p.ID, it.ID, index.Grantee{Member: "u-dora"}, "editor", when, "u-reka", nil); err != nil {
		t.Fatal(err)
	}
	it, err = x.Item(ctx, p.ID, it.ID)
	if err != nil {
		t.Fatal(err)
	}

	saved, err := d.Save(ctx, p, it, strings.NewReader("new text"), 8, when, By{Member: "u-reka"}, func(context.Context) (index.Place, index.Item, error) {
		return p, it, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if saved.ID != it.ID || saved.Name != "Report.docx" || saved.Size != 8 {
		t.Fatalf("saved %+v, want the same item with the new size", saved)
	}
	got, ok := dav.file("My files/reka@example.com/Report.docx")
	if !ok || string(got.body) != "new text" {
		t.Fatalf("storage holds %q, %v", got.body, ok)
	}
	grants, err := x.GrantsOn(ctx, p.ID, []int64{it.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(grants) != 1 || grants[0].Member != "u-dora" || grants[0].Role != "editor" {
		t.Fatalf("the share is %+v", grants)
	}
	if dav.uploadsLeft() != 0 {
		t.Fatal("a partial was left in the uploads folder")
	}
}

func TestSaveRefusesAFileChangedOnTheStorage(t *testing.T) {
	ctx := context.Background()
	x, err := index.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	dav, store := newMemDAV(t)
	d := New(x, store, Options{})
	defer d.Stop()
	p, it, when := seededReport(t, x, dav)

	dav.seed("My files/reka@example.com/Report.docx", []byte("elsewhere"), when.Add(time.Hour))
	_, err = d.Save(ctx, p, it, strings.NewReader("mine"), 4, when, By{Member: "u-reka"}, func(context.Context) (index.Place, index.Item, error) {
		return p, it, nil
	})
	if !errors.Is(err, ErrChanged) {
		t.Fatalf("got %v, want ErrChanged", err)
	}
	got, _ := dav.file("My files/reka@example.com/Report.docx")
	if string(got.body) != "elsewhere" {
		t.Fatalf("the newer file was replaced with %q", got.body)
	}
	if dav.uploadsLeft() != 0 {
		t.Fatal("a partial was left behind")
	}
}

func TestSaveWhoseDecisionRefusesLeavesTheFile(t *testing.T) {
	ctx := context.Background()
	x, err := index.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	dav, store := newMemDAV(t)
	d := New(x, store, Options{})
	defer d.Stop()
	p, it, when := seededReport(t, x, dav)

	refused := errors.New("no longer allowed")
	_, err = d.Save(ctx, p, it, strings.NewReader("mine"), 4, when, By{Member: "u-reka"}, func(context.Context) (index.Place, index.Item, error) {
		return index.Place{}, index.Item{}, refused
	})
	if !errors.Is(err, refused) {
		t.Fatalf("got %v, want the decision's error", err)
	}
	got, _ := dav.file("My files/reka@example.com/Report.docx")
	if string(got.body) != "old" {
		t.Fatalf("the file is %q", got.body)
	}
	if dav.uploadsLeft() != 0 {
		t.Fatal("a partial was left behind")
	}
}

func TestSaveOnAFullStorage(t *testing.T) {
	ctx := context.Background()
	x, err := index.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	dav, store := newMemDAV(t)
	d := New(x, store, Options{})
	defer d.Stop()
	p, it, when := seededReport(t, x, dav)
	dav.full = true

	_, err = d.Save(ctx, p, it, strings.NewReader("mine"), 4, when, By{Member: "u-reka"}, func(context.Context) (index.Place, index.Item, error) {
		return p, it, nil
	})
	if !errors.Is(err, ErrFull) {
		t.Fatalf("got %v, want ErrFull", err)
	}
	got, _ := dav.file("My files/reka@example.com/Report.docx")
	if string(got.body) != "old" {
		t.Fatalf("the file is %q", got.body)
	}
}

func seededReport(t *testing.T, x *index.Index, dav *memDAV) (index.Place, index.Item, time.Time) {
	t.Helper()
	ctx := context.Background()
	when := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	p, err := x.AddMyFiles(ctx, "u-reka", "My files/reka@example.com")
	if err != nil {
		t.Fatal(err)
	}
	dav.seed("My files/reka@example.com/Report.docx", []byte("old"), when)
	it, err := x.PutItem(ctx, p.ID, 0, index.Seen{Name: "Report.docx", Size: 3, Changed: when}, when, index.AddedBy{})
	if err != nil {
		t.Fatal(err)
	}
	it, err = x.Item(ctx, p.ID, it.ID)
	if err != nil {
		t.Fatal(err)
	}
	return p, it, when
}
