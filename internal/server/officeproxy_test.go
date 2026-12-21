package server

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/neonjelly-co/superit-drive/internal/index"
	"github.com/neonjelly-co/superit-drive/internal/office"
)

const (
	outsideHost = "office-guests.example.com"
	insideHost  = "office.example.com"
	driveOrigin = "https://files.example.com"
	version     = "0a1b2c3d4e"
)

// A guestsOffice is an officeWorld behind a real server, with a stand-in for Superit Office behind it, which keeps what
// it is asked.
type guestsOffice struct {
	*officeWorld
	front *httptest.Server

	mu    sync.Mutex
	asked []askedOffice
	heard chan string // the messages it gets over its connections
}

type askedOffice struct {
	method, uri, host, body string
	header                  http.Header
}

// officePageText is a page as the editor makes it, where addresses are concerned.
const officePageText = `<!DOCTYPE html><html><head><script src="/browser/` + version + `/global.js"></script>
<link rel="stylesheet" href="/browser/` + version + `/bundle.css"></head>
<body data-host="wss://office.example.com" data-service-root="" data-frame-ancestors="https://files.example.com">
<script src='/browser/` + version + `/bundle.js'></script></body></html>`

const officeOwnPolicy = "default-src 'none'; frame-src 'self' https://office.example.com blob:; connect-src 'self' wss://office.example.com https://office.example.com; " +
	"script-src 'self'; frame-ancestors office.example.com:* https://files.example.com; img-src 'self' https://office.example.com/"

func newGuestsOffice(t *testing.T) *guestsOffice {
	g := &guestsOffice{officeWorld: newOfficeWorld(t), heard: make(chan string, 100)}
	inside := httptest.NewServer(http.HandlerFunc(g.office))
	t.Cleanup(inside.CloseClientConnections)
	g.s.office.Inside, _ = url.Parse(inside.URL + "/hosting/discovery")
	g.s.ui = fstest.MapFS{"index.html": {Data: []byte("the members' page")}, "guest.html": {Data: []byte("the guests' page")}}
	g.front = httptest.NewServer(g.h)
	t.Cleanup(func() { g.front.CloseClientConnections(); g.front.Close(); inside.Close() })
	return g
}

func (g *guestsOffice) office(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	g.mu.Lock()
	g.asked = append(g.asked, askedOffice{r.Method, r.RequestURI, r.Host, string(body), r.Header.Clone()})
	g.mu.Unlock()
	h := w.Header()
	h.Set("Set-Cookie", "editor=1")
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Server", "the editor")
	switch {
	case r.URL.Path == "/cool/ws":
		g.connected(w, r)
	case strings.HasSuffix(r.URL.Path, "/cool.html"):
		h.Set("Content-Type", "text/html")
		h.Set("Content-Security-Policy", officeOwnPolicy)
		h.Set("Cache-Control", "max-age=1000")
		_, _ = io.WriteString(w, officePageText)
	case strings.HasSuffix(r.URL.Path, ".js"):
		h.Set("Content-Type", "application/javascript")
		h.Set("Cache-Control", "max-age=11059200")
		h.Set("ETag", `"1"`)
		_, _ = io.WriteString(w, "script")
	case strings.HasSuffix(r.URL.Path, "localizations.json"):
		h.Set("Content-Type", "application/json")
		h.Set("Content-Security-Policy", officeOwnPolicy)
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(officeLanguageList))
	case strings.HasSuffix(r.URL.Path, ".json"):
		h.Set("Content-Type", "application/json")
		h.Set("Content-Security-Policy", officeOwnPolicy)
		_, _ = io.WriteString(w, "{}")
	case strings.HasSuffix(r.URL.Path, "/moved"):
		http.Redirect(w, r, "https://office.example.com/elsewhere", http.StatusFound)
	case strings.Contains(r.URL.Path, "/download/"):
		h.Set("Content-Type", "image/svg+xml")
		h.Set("Content-Disposition", `attachment; filename="Offer.svg"`)
		h.Set("Cache-Control", "max-age=1000")
		_, _ = io.WriteString(w, "<svg/>")
	default:
		h.Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "done")
	}
}

// connected is the editor's end of a connection: it keeps what it hears, and says "welcome" first.
func (g *guestsOffice) connected(w http.ResponseWriter, r *http.Request) {
	sum := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	w.Header().Set("Sec-WebSocket-Accept", base64.StdEncoding.EncodeToString(sum[:]))
	w.Header().Set("Connection", "Upgrade")
	w.Header().Set("Upgrade", "websocket")
	w.WriteHeader(http.StatusSwitchingProtocols)
	c, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer c.Close()
	_, _ = c.Write(frameOf("welcome"))
	for {
		_, text, err := readMessage(rw.Reader)
		if err != nil {
			g.heard <- "(gone)"
			return
		}
		g.heard <- text
	}
}

func frameOf(text string) []byte { return append([]byte{0x81, byte(len(text))}, text...) }

// readMessage reads a frame, masked or not, that is a whole message of less than 64 KiB.
func readMessage(r *bufio.Reader) (op byte, text string, err error) {
	var start [2]byte
	if _, err = io.ReadFull(r, start[:]); err != nil {
		return 0, "", err
	}
	n := int(start[1] & 0x7f)
	if n == 126 {
		var long [2]byte
		if _, err = io.ReadFull(r, long[:]); err != nil {
			return 0, "", err
		}
		n = int(binary.BigEndian.Uint16(long[:]))
	}
	var key [4]byte
	if start[1]&0x80 != 0 {
		if _, err = io.ReadFull(r, key[:]); err != nil {
			return 0, "", err
		}
	}
	b := make([]byte, n)
	if _, err = io.ReadFull(r, b); err != nil {
		return 0, "", err
	}
	for i := range b {
		b[i] ^= key[i&3]
	}
	return start[0] & 0x0f, string(b), nil
}

// asks is what the editor was asked since the last time.
func (g *guestsOffice) wasAsked() []askedOffice {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := g.asked
	g.asked = nil
	return out
}

type answer struct {
	code   int
	header http.Header
	body   string
}

// do sends a request to the outsiders' host. uri goes as it is given.
func (g *guestsOffice) do(method, uri, body string, headers ...string) answer {
	g.t.Helper()
	c, err := net.Dial("tcp", g.front.Listener.Addr().String())
	g.must(err)
	defer c.Close()
	host, more := outsideHost, ""
	for i := 0; i < len(headers); i += 2 {
		if headers[i] == "Host" {
			host = headers[i+1]
			continue
		}
		more += headers[i] + ": " + headers[i+1] + "\r\n"
	}
	if body != "" || method == http.MethodPost {
		more += fmt.Sprintf("Content-Length: %d\r\n", len(body))
	}
	go func() { _, _ = io.WriteString(c, method+" "+uri+" HTTP/1.1\r\nHost: "+host+"\r\n"+more+"\r\n"+body) }()
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	res, err := http.ReadResponse(bufio.NewReader(c), &http.Request{Method: method})
	if err != nil {
		g.t.Fatalf("%s %s: %v", method, uri, err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	g.must(err)
	return answer{res.StatusCode, res.Header, string(b)}
}

// An editorAt is a file opened by an outsider: the addresses its page asks for.
type editorAt struct {
	base, src, token string // base is /s/office/<ticket>
}

func (g *guestsOffice) opened(who asker, it index.Item) editorAt {
	g.t.Helper()
	o := g.opensOffice(who, it)
	u, err := url.Parse(o.EditorURL)
	g.must(err)
	base, _, found := strings.Cut(u.Path, "/browser/")
	if u.Host != outsideHost || u.Scheme != "https" || !found || !strings.HasPrefix(base, OfficePrefix+"/") {
		g.t.Fatalf("the editor is at %s", o.EditorURL)
	}
	return editorAt{base: base, src: u.Query().Get("WOPISrc"), token: o.AccessToken}
}

func (e editorAt) escaped() string { return url.QueryEscape(e.src) }
func (e editorAt) page() string {
	return e.base + "/browser/" + version + "/cool.html?WOPISrc=" + e.escaped() + "&lang=en&closebutton=1"
}
func (e editorAt) form() string  { return "access_token=" + e.token + "&access_token_ttl=1797900000000" }
func (e editorAt) asset() string { return e.base + "/browser/" + version + "/bundle.js" }
func (e editorAt) socket() string {
	return e.base + "/cool/ws?WOPISrc=" + e.escaped() + "&access_token=" + e.token + "&access_token_ttl=1797900000000&no_auth_header=&compat="
}
func (e editorAt) download() string {
	return e.base + "/cool/" + e.escaped() + "/download/a1?WOPISrc=" + e.escaped() + "&compat=/download/a1"
}
func (e editorAt) insert() string {
	return e.base + "/cool/" + e.escaped() + "/insertfile?WOPISrc=" + e.escaped() + "&compat=/ws"
}
func (e editorAt) clipboard() string {
	return e.base + "/cool/clipboard?WOPISrc=" + e.escaped() + "&ServerId=ab&ViewId=1&Tag=c2"
}
func (e editorAt) media() string {
	return e.base + "/cool/media?WOPISrc=" + e.escaped() + "&ServerId=ab&ViewId=1&Tag=c2&MediaKey=m.mp4"
}

// A socketAt is the page's end of a connection to the editor.
type socketAt struct {
	c net.Conn
	r *bufio.Reader
}

func (g *guestsOffice) dial(uri string, headers ...string) (*socketAt, int, string) {
	g.t.Helper()
	c, err := net.Dial("tcp", g.front.Listener.Addr().String())
	g.must(err)
	g.t.Cleanup(func() { c.Close() })
	h := map[string]string{"Host": outsideHost, "Origin": "https://" + outsideHost, "Connection": "Upgrade", "Upgrade": "websocket",
		"Sec-WebSocket-Version": "13", "Sec-WebSocket-Key": "dGhlIHNhbXBsZSBub25jZQ==", "Sec-WebSocket-Extensions": "permessage-deflate",
		"Cookie": "a=b", SecretHeader: secret, UserIDHeader: "u-reka", "X-Forwarded-For": "192.0.2.1"}
	for i := 0; i < len(headers); i += 2 {
		h[headers[i]] = headers[i+1]
	}
	var b strings.Builder
	fmt.Fprintf(&b, "GET %s HTTP/1.1\r\n", uri)
	for k, v := range h {
		if v != "" {
			fmt.Fprintf(&b, "%s: %s\r\n", k, v)
		}
	}
	_, err = io.WriteString(c, b.String()+"\r\n")
	g.must(err)
	s := &socketAt{c, bufio.NewReader(c)}
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	res, err := http.ReadResponse(s.r, nil)
	g.must(err)
	if res.StatusCode != http.StatusSwitchingProtocols {
		body, _ := io.ReadAll(res.Body)
		return s, res.StatusCode, string(body)
	}
	if res.Header.Get("Sec-WebSocket-Accept") != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" || res.Header.Get("Sec-WebSocket-Extensions") != "" || res.Header.Get("Set-Cookie") != "" {
		g.t.Errorf("the connection was answered %v", res.Header)
	}
	return s, res.StatusCode, ""
}

// connects opens a connection that must be let in, and hears the editor's welcome.
func (g *guestsOffice) connects(e editorAt) *socketAt {
	g.t.Helper()
	s, code, body := g.dial(e.socket())
	if code != http.StatusSwitchingProtocols {
		g.t.Fatalf("connecting: %d %s", code, body)
	}
	if _, text, err := readMessage(s.r); err != nil || text != "welcome" {
		g.t.Fatalf("the page heard %q, %v", text, err)
	}
	return s
}

func (s *socketAt) say(text string) {
	b := []byte{0x81, 0x80 | 126, 0, 0, 1, 2, 3, 4}
	binary.BigEndian.PutUint16(b[2:], uint16(len(text)))
	for i := range len(text) {
		b = append(b, text[i]^b[4+i&3])
	}
	_, _ = s.c.Write(b)
}

// ends waits for the connection to end, and returns all that the page hears until then.
func (s *socketAt) ends(t *testing.T) (heard []string) {
	t.Helper()
	_ = s.c.SetReadDeadline(time.Now().Add(10 * time.Second))
	for {
		op, text, err := readMessage(s.r)
		if ne, ok := err.(net.Error); ok && ne.Timeout() {
			t.Fatal("the connection did not end")
		}
		if err != nil {
			return heard
		}
		if op == 8 {
			text = "(closed)"
		}
		heard = append(heard, text)
	}
}

func (g *guestsOffice) hears(want ...string) {
	g.t.Helper()
	for _, w := range want {
		select {
		case got := <-g.heard:
			if got != w {
				g.t.Fatalf("the editor heard %q, want %q", got, w)
			}
		case <-time.After(10 * time.Second):
			g.t.Fatalf("the editor did not hear %q", w)
		}
	}
}

// The editor's host has the editor's routes and nothing else of the Drive, whoever asks; and the Drive's address has none
// of the editor's.
func TestTheEditorsHostHasNothingElse(t *testing.T) {
	g := newGuestsOffice(t)
	e := g.opened(anna, g.offer)
	asMember := []string{SecretHeader, secret, UserIDHeader, "u-reka", RoleHeader, "admin", "Cookie", g.s.guestCookie() + "=" + g.session, "Origin", driveOrigin}
	names := regexp.MustCompile(`\{[a-z]+(\.\.\.)?\}|\{\$\}`)
	seen := 0
	for _, rt := range g.s.routes() {
		method, path, _ := strings.Cut(rt.pattern, " ")
		if rt.office != 0 {
			continue
		}
		seen++
		path = names.ReplaceAllStringFunc(path, func(n string) string {
			switch n {
			case "{token}":
				return g.token
			case "{place}":
				return fmt.Sprint(g.place.ID)
			case "{item}":
				return fmt.Sprint(g.offer.ID)
			case "{$}":
				return ""
			}
			return "1"
		})
		for _, host := range []string{outsideHost, "OFFICE-guests.example.com:443", outsideHost + "."} {
			got := g.do(method, path, "", append(asMember, "Host", host)...)
			if got.code != 404 || got.body != "" || got.header.Get("Set-Cookie") != "" {
				t.Errorf("%s %s on %s: %d %s", method, path, host, got.code, got.body)
			}
		}
	}
	if seen < 40 {
		t.Fatalf("only %d routes were tried", seen)
	}
	for _, path := range []string{"/", "/healthz", "/api/me", "/s/", "/s/office", "/s/office/", e.base, e.base + "/", "/s/guest/", "/assets/x.js", "/index.html", "*"} {
		if got := g.do("GET", path, "", asMember...); got.code != 404 && !(path == "*" && got.code == 400) {
			t.Errorf("%s: %d %s", path, got.code, got.body)
		}
	}
	for _, uri := range []string{e.asset(), e.page(), e.socket(), e.download(), "/s/office", "/s/office/", "/s/office/x", "/s%2Foffice/x", "/s/%6fffice/x"} {
		for _, host := range []string{"files.example.com", "localhost", "files.example.com:443"} {
			for _, method := range []string{"GET", "POST"} {
				if got := g.do(method, uri, "", append(asMember, "Host", host)...); got.code != 404 {
					t.Errorf("%s %s on %s: %d %s", method, uri, host, got.code, got.body)
				}
			}
		}
	}
	if asked := g.wasAsked(); len(asked) != 0 {
		t.Errorf("the editor was asked %+v", asked)
	}
	if got := g.do("GET", e.asset(), ""); got.code != 200 {
		t.Errorf("the editor's own file: %d", got.code)
	}
}

// Everything the editor answers but what is listed stays closed, however its address is written.
func TestWhatTheEditorIsNotAskedFor(t *testing.T) {
	g := newGuestsOffice(t)
	e := g.opened(anna, g.offer)
	other := g.opened(anna, g.minutes) // another file, which she may open too, and has not
	g.connects(e)
	g.wasAsked()
	in := func(path string) string { return e.base + path }
	src, v := e.escaped(), "/browser/"+version+"/"
	q := "?WOPISrc=" + src
	guestOrigin := []string{"Origin", "https://" + outsideHost}
	for _, uri := range []string{
		// What the editor has besides.
		in("/cool/convert-to"), in("/cool/convert-to/pdf"), in("/lool/convert-to/pdf"), in("/cool/extract-link-targets"), in("/cool/get-thumbnail"),
		in("/cool/transform-document-structure"), in("/cool/extract-doc-structure"), in("/cool/render-search-result"), in("/cool/adminws"), in("/lool/adminws"),
		in("/cool/getMetrics"), in("/cool/getMetrics/"), in("/metrics"), in("/hosting/discovery"), in("/hosting/capabilities"), in("/cool/signature"),
		in("/cool/config"), in("/wopi/files/1-1"), in("/wasm/x"), in("/favicon.ico"), in("/robots.txt"), in("/"), in("/cool"), in("/cool/"),
		in("/cool/ws/x"), in("/lool/ws"), in("/cool/" + src + "/ws"), in("/cool/" + src + "/ws" + q + "&access_token=" + e.token + "&compat=/ws"),
		in("/cool/" + src + "/writeback"), in("/cool/" + src + "/close"), in("/cool/" + src + "/exportslides" + q), in("/cool/insertfile" + q),
		in("/cool/" + src + "/download/a1/x" + q), in("/cool/" + src + "/download/" + q), in("/cool/" + src + "/download" + q), in("/cool/" + src + "/render" + q),
		in("/loleaflet/" + version + "/loleaflet.html"), in("/browser/dist/admin/admin.html"), in("/browser/dist/bundle.js"), in(v + "admin/admin.html"),
		in(v + "adminIntegratorSettings.html"), in(v + "admin-bundle.js"), in(v + "cool.html"), in(v + "cool.html" + q), in(v + "framed.doc.html"), in(v + "uno-localizations.json"),
		in(v + "welcome/welcome.html"), in(v + "wasm/online.js"), in(v), in(v + "images"), in(v + "images/"), in(v + "images/x.html"), in(v + "images/.svg"),
		in(v + "images/a/.x.svg"), in(v + "l10n/x.js"), in(v + "l10n/a/b.json"), in("/browser/x/bundle.js"), in("/browser/bundle.js"), in(v + "bundle.js.map"),
		// Written in other ways.
		in(v + "../../metrics"), in(v + "..%2f..%2fmetrics"), in(v + "%2e%2e/%2e%2e/metrics"), in(v + "images/../bundle.js"), in(v + "images/%2e%2e/bundle.js"),
		in(v + "./bundle.js"), in(v + "/bundle.js"), in("/" + v + "bundle.js"), in(v + "bundle%2ejs"), in(v + "%62undle.js"), in(v + "bundle.js%00"), in(v + "bundle.js;x"),
		in(v + "images%2fx.svg"), in(v + `images\x.svg`), in(v + `..\..\metrics`), in(v + "bundle.js%3fx"), in(v + "bundle.js/"), in(v + "images/x%2f..%2f..%2fmetrics.svg"),
		in("/cool/" + src + "%2f..%2f..%2fmetrics/download/a1" + q), in("/cool/" + src + "/download/..%2f..%2fx" + q), in("/cool/" + src + "/download/%61" + q),
		in("/cool/" + src + "/download/.." + q), in("/cool/..%2f../download/a1" + q), in("/cool%2Fmedia" + q), in("/cool/media/" + q),
		"//s/office" + strings.TrimPrefix(e.asset(), OfficePrefix), "/x/../" + e.asset()[1:], "/s/office/../office" + strings.TrimPrefix(e.asset(), OfficePrefix),
		// Queries that are not what the page sends.
		e.download() + "&WOPISrc=" + src, e.download() + "&WOPISrc=" + other.escaped(), in("/cool/" + src + "/download/a1"), in("/cool/" + src + "/download/a1?WOPISrc="),
		in("/cool/" + src + "/download/a1?wopisrc=" + src), in("/cool/" + src + "/download/a1?%57OPISrc=" + src), e.download() + "&wopisrc=" + src, e.download() + "&x=1",
		e.download() + "&access_token=" + e.token, e.download() + ";WOPISrc=" + src, e.download() + "&attachment=1%0d%0aX:1",
		in("/cool/" + src + "/download/a1" + q + "&compat=/metrics"), in("/cool/" + src + "/download/a1" + q + "&compat=/ws&compat=/ws"), in("/cool/" + src + "/download/a1?WOPISrc=%zz"),
		// Another file than the path says, one that is not open, and addresses that are not the Drive's.
		in("/cool/" + src + "/download/a1?WOPISrc=" + other.escaped()), in("/cool/" + other.escaped() + "/download/a1" + q), in(strings.TrimPrefix(other.download(), other.base)),
		in(strings.TrimPrefix(other.media(), other.base)), in(strings.TrimPrefix(other.clipboard(), other.base)),
		strings.ReplaceAll(e.download(), "superit-drive", "SUPERIT-drive"), strings.ReplaceAll(e.download(), "superit-drive", "evil.example"),
		strings.ReplaceAll(e.download(), "%2Ffiles%2F", "%2Ffiles%2F0"), strings.ReplaceAll(e.download(), src, src+"%3Fx"), strings.ReplaceAll(e.download(), src, strings.ToLower(src)+"%2F"),
		strings.ReplaceAll(e.media(), src, url.QueryEscape("http://169.254.169.254/")), strings.ReplaceAll(e.media(), src, url.QueryEscape("file:///etc/passwd")),
	} {
		for _, method := range []string{"GET", "POST"} {
			if got := g.do(method, uri, "", guestOrigin...); got.code != 404 && got.code != 403 && got.code != 400 {
				t.Errorf("%s %s: %d %s", method, uri, got.code, got.body)
			}
		}
	}
	// What is there, asked in another way than the page does.
	for uri, methods := range map[string][]string{
		e.asset(): {"POST", "PUT", "DELETE", "OPTIONS", "PATCH"}, e.page(): {"GET", "PUT", "OPTIONS"}, e.download(): {"POST", "PUT", "OPTIONS"},
		e.insert(): {"GET", "PUT", "OPTIONS"}, e.clipboard(): {"PUT", "DELETE", "OPTIONS"}, e.media(): {"POST", "PUT", "OPTIONS"}, e.socket(): {"GET", "POST"},
	} {
		for _, method := range methods {
			if got := g.do(method, uri, "", guestOrigin...); got.code != 404 && got.code != 403 {
				t.Errorf("%s %s: %d %s", method, uri, got.code, got.body)
			}
		}
	}
	if asked := g.wasAsked(); len(asked) != 0 {
		t.Errorf("the editor was asked %+v", asked)
	}
}

// What the page asks for goes on as the editor knows it, with nothing about who asks; and comes back without what is not
// for them.
func TestWhatGoesOnToTheEditor(t *testing.T) {
	g := newGuestsOffice(t)
	e := g.opened(anna, g.offer)
	g.connects(e)
	src := e.escaped()
	connected := g.wasAsked()
	if len(connected) != 1 || connected[0].uri != "/cool/ws?WOPISrc="+src+"&access_token="+e.token+"&access_token_ttl=1797900000000&no_auth_header=&compat=" {
		t.Fatalf("connecting asked the editor %+v", connected)
	}
	ownOrigin := "https://" + outsideHost
	for _, c := range []struct {
		method, uri, body, origin string
		asked                     string
		policy, cache             string
	}{
		{"GET", e.asset(), "", "", "/browser/" + version + "/bundle.js", "", "max-age=11059200"},
		{"GET", e.asset() + "?x=1&WOPISrc=y", "", "", "/browser/" + version + "/bundle.js", "", "max-age=11059200"},
		{"HEAD", e.asset(), "", "", "/browser/" + version + "/bundle.js", "", "max-age=11059200"},
		{"GET", e.base + "/browser/" + version + "/l10n/localizations.json", "", "", "/browser/" + version + "/l10n/localizations.json", "own", ""},
		{"GET", e.base + "/browser/" + version + "/images/a/lc_b-1.svg", "", "", "/browser/" + version + "/images/a/lc_b-1.svg", "default-src 'none'", ""},
		{"POST", e.page(), e.form(), driveOrigin, "/browser/" + version + "/cool.html?WOPISrc=" + src + "&lang=en&closebutton=1", "own", "no-store"},
		{"GET", e.download() + "&attachment=0", "", "", "/cool/" + src + "/download/a1?WOPISrc=" + src + "&compat=/download/a1&attachment=0", "sandbox", "no-store"},
		{"POST", e.insert(), "a picture", ownOrigin, "/cool/" + src + "/insertfile?WOPISrc=" + src + "&compat=/ws", "", "no-store"},
		{"GET", e.clipboard(), "", "", "/cool/clipboard?WOPISrc=" + src + "&ServerId=ab&ViewId=1&Tag=c2", "", "no-store"},
		{"GET", e.clipboard() + "&MimeType=text/html,text/plain;charset=utf-8", "", "",
			"/cool/clipboard?WOPISrc=" + src + "&ServerId=ab&ViewId=1&Tag=c2&MimeType=text%2Fhtml%2Ctext%2Fplain%3Bcharset%3Dutf-8", "", "no-store"},
		{"POST", e.clipboard(), "copied", ownOrigin, "/cool/clipboard?WOPISrc=" + src + "&ServerId=ab&ViewId=1&Tag=c2", "", "no-store"},
		{"GET", e.media(), "", "", "/cool/media?WOPISrc=" + src + "&ServerId=ab&ViewId=1&Tag=c2&MediaKey=m.mp4", "", "no-store"},
	} {
		headers := []string{"Cookie", "a=b", SecretHeader, secret, UserIDHeader, "u-reka", RoleHeader, "admin", "Remote-Email", "reka@example.com", "X-Forwarded-For", "192.0.2.1",
			"X-Forwarded-Host", "superit-drive", "X-Forwarded-Proto", "http", "Forwarded", "for=192.0.2.1", "X-Real-Ip", "192.0.2.1", "Authorization", "Bearer x", "Referer", driveOrigin + "/s/" + g.token,
			"X-HTTP-Method-Override", "DELETE", "X-WOPI-Override", "PUT", "User-Agent", "a browser", "Range", "bytes=0-9"}
		if c.origin != "" {
			headers = append(headers, "Origin", c.origin)
		}
		got := g.do(c.method, c.uri, c.body, headers...)
		if got.code != 200 {
			t.Errorf("%s %s: %d %s", c.method, c.uri, got.code, got.body)
			continue
		}
		asked := g.wasAsked()
		if len(asked) != 1 || asked[0].method != c.method || asked[0].uri != c.asked || asked[0].host != insideHost {
			t.Errorf("%s %s asked the editor\n%+v, want\n%s", c.method, c.uri, asked, c.asked)
			continue
		}
		for name, v := range asked[0].header {
			if !slices.Contains(append(officeAsks, "Origin", "Content-Length"), name) {
				t.Errorf("%s %s tells the editor %s: %s", c.method, c.uri, name, v)
			}
		}
		if ua := asked[0].header.Get("User-Agent"); ua != "a browser" {
			t.Errorf("the editor hears of the browser %q", ua)
		}
		if o := asked[0].header.Get("Origin"); o != "" && o != "https://"+insideHost {
			t.Errorf("the editor is told the origin %s", o)
		}
		if c.body != "" && !strings.Contains(c.uri, "cool.html") && asked[0].body != c.body {
			t.Errorf("the editor was sent %q", asked[0].body)
		}
		for _, name := range []string{"Set-Cookie", "Access-Control-Allow-Origin", "Server", "Location"} {
			if v := got.header.Get(name); v != "" {
				t.Errorf("%s %s comes back with %s: %s", c.method, c.uri, name, v)
			}
		}
		policies := got.header.Values("Content-Security-Policy")
		switch {
		case c.policy == "":
			if len(policies) != 0 {
				t.Errorf("%s has the policy %q", c.uri, policies)
			}
		case len(policies) != 1:
			t.Errorf("%s has %d policies: %q", c.uri, len(policies), policies)
		case c.policy == "own":
			p := policies[0]
			if strings.Contains(p, insideHost) || !strings.Contains(p, "wss://"+outsideHost+" ") || !strings.Contains(p, "frame-ancestors "+driveOrigin+";") {
				t.Errorf("%s has the policy %s", c.uri, p)
			}
		case !strings.Contains(policies[0], c.policy):
			t.Errorf("%s has the policy %s, want %s", c.uri, policies[0], c.policy)
		}
		if got.header.Get("Cache-Control") != c.cache && c.cache != "" {
			t.Errorf("%s may be kept: %q, want %q", c.uri, got.header.Get("Cache-Control"), c.cache)
		}
		if got.header.Get("X-Content-Type-Options") != "nosniff" || got.header.Get("Referrer-Policy") != "no-referrer" || got.header.Get("Cross-Origin-Resource-Policy") != "same-origin" {
			t.Errorf("%s comes with %v", c.uri, got.header)
		}
	}
}

const officeLanguageList = `{"en": false, "hu": "/browser/` + version + `/l10n/ui-hu.json"}`

// The page finds its words in another language by lists, whose addresses are under the person's own too.
func TestTheEditorsLanguages(t *testing.T) {
	g := newGuestsOffice(t)
	e := g.opened(anna, g.offer)
	want := strings.Replace(officeLanguageList, "/browser/", strings.TrimPrefix(e.base, "https://"+outsideHost)+"/browser/", 1)
	for _, name := range []string{"localizations", "help-localizations", "uno-localizations"} {
		at := e.base + "/browser/" + version + "/l10n/" + name + ".json"
		if got := g.do("GET", at, "", "Range", "bytes=0-9"); got.code != 200 || got.body != want || got.header.Get("Content-Length") != strconv.Itoa(len(want)) {
			t.Errorf("%s: %d %v\n%s\nwant\n%s", name, got.code, got.header, got.body, want)
		}
		if got := g.do("HEAD", at, ""); got.code != 200 || got.header.Get("Content-Length") != "" {
			t.Errorf("HEAD %s: %d %v", name, got.code, got.header)
		}
	}
	if got := g.do("GET", e.base+"/browser/"+version+"/l10n/ui-hu.json", ""); got.code != 200 || got.body != "{}" {
		t.Errorf("the words themselves: %d %s", got.code, got.body)
	}
}

// The editor's page has every address in it at the person's own, and is made from the token alone.
func TestTheEditorsPage(t *testing.T) {
	g := newGuestsOffice(t)
	e := g.opened(visitor, g.offer)
	got := g.do("POST", e.page(), e.form(), "Origin", driveOrigin)
	want := strings.ReplaceAll(officePageText, "/browser/", e.base+"/browser/")
	want = strings.Replace(want, "wss://office.example.com", "wss://"+outsideHost, 1)
	want = strings.Replace(want, `data-service-root=""`, `data-service-root="`+e.base+`"`, 1)
	if got.code != 200 || got.body != want {
		t.Fatalf("%d\n%s\nwant\n%s", got.code, got.body, want)
	}
	if asked := g.wasAsked(); len(asked) != 1 || asked[0].body != e.form() || asked[0].header.Get("Content-Type") != "application/x-www-form-urlencoded" {
		t.Fatalf("the editor was asked %+v", asked)
	}
	for name, form := range map[string]string{
		"nothing": "", "no token": "access_token_ttl=1", "two tokens": e.form() + "&access_token=" + e.token, "a header": e.form() + "&access_header=Authorization:x",
		"a theme": e.form() + "&ui_defaults=x", "another's token": "access_token=" + g.opened(anna, g.offer).token, "too long": e.form() + "&x=" + strings.Repeat("x", officeFormMost),
	} {
		if got := g.do("POST", e.page(), form, "Origin", driveOrigin); got.code != 400 && got.code != 404 {
			t.Errorf("%s: %d", name, got.code)
		}
	}
	if asked := g.wasAsked(); len(asked) != 0 {
		t.Errorf("the editor was asked %+v", asked)
	}
}

// The page is opened only from the Drive's own, and all that changes something or stays open only from the editor's.
func TestWhereRequestsComeFrom(t *testing.T) {
	g := newGuestsOffice(t)
	e := g.opened(anna, g.offer)
	g.connects(e)
	g.wasAsked()
	own := "https://" + outsideHost
	for _, origin := range []string{"", "null", driveOrigin, own, "https://" + insideHost, "https://evil.example", "http://" + outsideHost, own + ".evil.example", own + ":444"} {
		headers := []string{}
		if origin != "" {
			headers = []string{"Origin", origin}
		}
		for name, c := range map[string]struct{ uri, body, from string }{
			"the page": {e.page(), e.form(), driveOrigin}, "insertfile": {e.insert(), "x", own}, "the clipboard": {e.clipboard(), "x", own},
		} {
			want := 403
			if origin == c.from {
				want = 200
			}
			if got := g.do("POST", c.uri, c.body, headers...); got.code != want {
				t.Errorf("%s from %q: %d, want %d", name, origin, got.code, want)
			}
		}
		_, code, _ := g.dial(e.socket(), "Origin", origin)
		if want := map[bool]int{true: 101, false: 403}[origin == own]; code != want {
			t.Errorf("a connection from %q: %d, want %d", origin, code, want)
		}
	}
	// A connection anywhere else is none.
	for _, uri := range []string{e.asset(), e.download(), e.media(), e.clipboard()} {
		if _, code, _ := g.dial(uri); code != 404 {
			t.Errorf("a connection to %s: %d", uri, code)
		}
	}
}

// A ticket is one person's, and opens no file by itself; a token works at its own person's address only.
func TestTickets(t *testing.T) {
	g := newGuestsOffice(t)
	guest, link := g.opened(anna, g.offer), g.opened(visitor, g.offer)
	ticketFor := func(kind office.Kind, id int64, at time.Time) string {
		ticket, err := office.Ticket(g.s.ticketKey, kind, id, at)
		g.must(err)
		return OfficePrefix + "/" + ticket
	}
	g.connects(guest)
	g.connects(link)
	g.wasAsked()
	if again := g.opened(anna, g.minutes); again.base != guest.base && time.Now().Minute() != 0 {
		t.Error("a guest's documents are at two addresses, so their browser loads the editor twice")
	}
	for name, base := range map[string]string{
		"nothing": OfficePrefix + "/x", "the link's own secret": OfficePrefix + "/" + g.token, "a token": OfficePrefix + "/" + guest.token, "altered": guest.base + "x",
		"ended": ticketFor(office.Guest, g.guest.ID, time.Now().Add(-11*time.Hour)), "a guest there is not": ticketFor(office.Guest, 99, time.Now()),
		"a link there is not": ticketFor(office.Link, 99, time.Now()),
	} {
		for _, uri := range []string{guest.asset(), guest.download(), guest.media(), link.asset()} {
			at := base + strings.TrimPrefix(strings.TrimPrefix(uri, guest.base), link.base)
			if got := g.do("GET", at, ""); got.code != 404 {
				t.Errorf("%s, %s: %d %s", name, at, got.code, got.body)
			}
		}
	}
	mixed := editorAt{base: link.base, src: guest.src, token: guest.token}
	other := editorAt{base: guest.base, src: g.opened(anna, g.minutes).src, token: guest.token}
	for name, e := range map[string]editorAt{"another person's token": mixed, "another file's token": other, "no token": {guest.base, guest.src, ""},
		"a member's token": {guest.base, guest.src, g.opensOffice(bence, g.offer).AccessToken}, "a token made up": {guest.base, guest.src, flipped(guest.token)},
		"a token that ended": {guest.base, guest.src, g.signed(office.Claims{Kind: office.Guest, ID: g.guest.ID, Opening: office.NewOpening(), ItemID: g.offer.ID, Expires: time.Now()})}} {
		if got := g.do("POST", e.page(), e.form(), "Origin", driveOrigin); got.code != 404 {
			t.Errorf("the page with %s: %d", name, got.code)
		}
		if _, code, _ := g.dial(e.socket()); code != 404 {
			t.Errorf("a connection with %s: %d", name, code)
		}
	}
	if asked := g.wasAsked(); len(asked) != 0 {
		t.Errorf("the editor was asked %+v", asked)
	}
	// A visitor puts nothing into the document, though they have it open.
	for _, uri := range []string{link.insert(), link.clipboard()} {
		if got := g.do("POST", uri, "x", "Origin", "https://"+outsideHost); got.code != 404 {
			t.Errorf("a visitor's %s: %d", uri, got.code)
		}
	}
	if got := g.do("GET", link.download(), ""); got.code != 200 {
		t.Errorf("a visitor's download: %d", got.code)
	}
}

// What changes for an outsider holds at once: for every request, and for the connection that is open.
func TestAccessEndsInTheEditorAtOnce(t *testing.T) {
	ctx := context.Background()
	const (
		stays = iota
		lower
		gone
	)
	for name, c := range map[string]struct {
		change      func(*guestsOffice)
		guest, link int
		files       bool // the editor's own files stay too, for who else is gone
	}{
		"the link removed": {change: func(g *guestsOffice) { g.must(g.x.RemoveLink(ctx, g.place.ID, g.folder.ID)) }, link: gone},
		"the invitation removed": {change: func(g *guestsOffice) {
			g.must(g.x.TakeAway(ctx, g.place.ID, g.folder.ID, index.Grantee{Guest: g.guest.ID}, nil))
		}, guest: gone},
		"the invitation lowered": {change: func(g *guestsOffice) {
			g.must(g.x.ChangeInvitation(ctx, g.place.ID, g.folder.ID, g.guest.ID, "viewer", time.Time{}, "u-reka"))
		}, guest: lower},
		"the invitation ending": {change: func(g *guestsOffice) {
			g.must(g.x.ChangeInvitation(ctx, g.place.ID, g.folder.ID, g.guest.ID, "editor", time.Now().Add(time.Second), "u-reka"))
		}, guest: gone},
		"the guest signing out": {change: func(g *guestsOffice) {
			req := httptest.NewRequest(http.MethodPost, GuestPrefix+"/api/sign-out", nil)
			req.Header.Set("Origin", driveOrigin)
			req.AddCookie(&http.Cookie{Name: g.s.guestCookie(), Value: g.session})
			rec := httptest.NewRecorder()
			if g.h.ServeHTTP(rec, req); rec.Code != http.StatusNoContent {
				g.t.Fatalf("signing out: %d", rec.Code)
			}
		}, guest: gone},
		"the file in the trash": {change: func(g *guestsOffice) {
			g.must(g.x.Trash(ctx, g.place.ID, g.offer.ID, time.Now(), "2026-12-21 0a0b0c0d", "u-reka"))
		}, guest: gone, link: gone, files: true},
		"sharing outside switched off": {change: func(g *guestsOffice) {
			_, err := g.x.SwitchOutside(ctx, 0, true, time.Now(), "u-reka")
			g.must(err)
		}, guest: gone, link: gone, files: true},
		"the guest joining the project": {change: func(g *guestsOffice) {
			g.setMembers(everybody + benceToo + `,{"userId":"u-anna","email":"anna@client.example","displayName":"Anna","sessionVersion":1,"role":"member"}`)
		}, guest: gone},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newGuestsOffice(t)
			people := map[string]editorAt{"the guest": g.opened(anna, g.offer), "the visitor": g.opened(visitor, g.offer)}
			sockets := map[string]*socketAt{}
			for who, e := range people {
				sockets[who] = g.connects(e)
			}
			c.change(g)
			for who, e := range people {
				want := map[string]int{"the guest": c.guest, "the visitor": c.link}[who]
				if want == stays {
					sockets[who].say("ping")
					g.hears("ping")
					if got := g.do("GET", e.download(), ""); got.code != 200 {
						t.Errorf("%s keeps their access, and a download is %d", who, got.code)
					}
					continue
				}
				heard := sockets[who].ends(t)
				if want == lower && !slices.Equal(heard, []string{"(closed)"}) || want == gone && !slices.Equal(heard, []string{"close: ownertermination", "(closed)"}) {
					t.Errorf("%s heard %q", who, heard)
				}
				g.hears("(gone)")
				if want == lower {
					g.connects(e) // again, by itself, as someone who may only view
					if got := g.do("POST", e.insert(), "x", "Origin", "https://"+outsideHost); got.code != 404 {
						t.Errorf("%s may only view, and inserts: %d", who, got.code)
					}
					continue
				}
				for _, uri := range []string{e.download(), e.media(), e.clipboard()} {
					if got := g.do("GET", uri, ""); got.code != 404 {
						t.Errorf("%s after it: %s %d", who, uri, got.code)
					}
				}
				if _, code, _ := g.dial(e.socket()); code != 404 {
					t.Errorf("%s connects after it: %d", who, code)
				}
				if got := g.do("POST", e.page(), e.form(), "Origin", driveOrigin); got.code != 404 {
					t.Errorf("%s opens the page after it: %d", who, got.code)
				}
				if got := g.do("GET", e.asset(), ""); got.code != 404 && !c.files {
					t.Errorf("%s loads the editor's files after it: %d", who, got.code)
				}
			}
		})
	}
}

// What a person's page may send over its connection is what they may do, and a rename is asked about each time.
func TestWhatGoesOverTheConnection(t *testing.T) {
	ctx := context.Background()
	g := newGuestsOffice(t)
	guest, link := g.connects(g.opened(anna, g.offer)), g.connects(g.opened(visitor, g.offer))
	for _, m := range []string{"renamefile filename=x", "textinput id=0 text=x", "save dontTerminateEdit=1", "uno .uno:Bold", "load url=http%3A%2F%2Fx", "resetaccesstoken x", "mouse type=move"} {
		link.say(m)
	}
	g.hears("mouse type=move")
	for _, m := range []string{"resetaccesstoken x", "textinput id=0 text=x", "renamefile filename=x"} {
		guest.say(m)
	}
	g.hears("textinput id=0 text=x", "renamefile filename=x")
	// A guest who may change this file and not rename it: an editor of the file alone.
	_, _, err := g.x.Invite(ctx, g.place.ID, g.offer.ID, "anna@client.example", "editor", time.Time{}, time.Now(), "u-reka")
	g.must(err)
	g.must(g.x.ChangeInvitation(ctx, g.place.ID, g.folder.ID, g.guest.ID, "viewer", time.Time{}, "u-reka"))
	guest.say("renamefile filename=y")
	guest.say("textinput id=0 text=y")
	g.hears("textinput id=0 text=y")
	// What is no frame ends it.
	_, _ = guest.c.Write([]byte{0xff, 0xff, 0xff})
	guest.ends(t)
	g.hears("(gone)")
}

// So many for each guest, each link and all of them (officeOutside); a member's opening is not counted. What is refused
// says why.
func TestHowManyOutsidersHaveFilesOpen(t *testing.T) {
	ctx := context.Background()
	g := newGuestsOffice(t)
	most := g.s.outsidersLimits(officeName)
	if most != officeOutside || most.Guest+most.Link > most.Outsiders {
		t.Fatalf("the limits are %+v", most)
	}
	says := func(rec *httptest.ResponseRecorder, want string) {
		t.Helper()
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), want) || rec.Header().Get("Retry-After") == "" {
			t.Errorf("one too many is answered %d %s, want %q", rec.Code, rec.Body, want)
		}
	}
	guest, link := g.opened(anna, g.offer), g.opened(visitor, g.offer)
	var open []*socketAt
	for range most.Guest {
		open = append(open, g.connects(guest))
	}
	says(g.tryOffice(anna, g.minutes), "documents open in as many windows as you may")
	// The page was made while there was room: it is told that its session is over, loads again, and then says why.
	told := func(who string, at editorAt) {
		t.Helper()
		page, code, _ := g.dial(at.socket())
		if code != http.StatusSwitchingProtocols {
			t.Fatalf("%s is answered %d", who, code)
		}
		defer page.c.Close() // as a browser does once it was told
		page.say("load url=" + at.src)
		_, first, err := readMessage(page.r)
		g.must(err)
		if then, _, err := readMessage(page.r); first != "close: ownertermination" || then != 8 || err != nil {
			t.Errorf("%s hears %q, then %d %v", who, first, then, err)
		}
	}
	told("one connection of the guest too many", guest)
	// One whose page is older had a connection, and lost it: it tries again by itself until there is room.
	before := guest
	before.token = g.signed(office.Claims{Kind: office.Guest, ID: g.guest.ID, Opening: office.NewOpening(), ItemID: g.offer.ID,
		Expires: time.Now().Add(office.TokenLifetime - 2*officeJustOpened)})
	if _, code, _ := g.dial(before.socket()); code != 503 {
		t.Errorf("a connection that comes back when it is full: %d", code)
	}
	for range most.Link {
		g.connects(link)
	}
	full := g.tryOffice(visitor, g.minutes)
	says(full, "documents open through this link now")
	if p := full.Header().Values("Content-Security-Policy"); len(p) != 1 || p[0] != visitorPolicy {
		t.Errorf("a visitor's page when it is full has the policy %q, under which its style must load", p)
	}
	for _, offered := range []string{"/download\" download>Download</a>", "/edit\">Try again</a>"} {
		if !strings.Contains(full.Body.String(), fmt.Sprintf(`href="%s%s/items/%d%s`, PublicPrefix, g.token, g.minutes.ID, offered)) {
			t.Errorf("a visitor's page when it is full lacks %s: %s", offered, full.Body)
		}
	}
	// Another link, for the rest.
	_, err := g.x.MakeLink(ctx, g.place.ID, g.minutes.ID, make([]byte, 32), "view", "u-reka", time.Now(), false)
	g.must(err)
	l, err := g.x.LinkOn(ctx, g.minutes.ID)
	g.must(err)
	ticket, err := office.Ticket(g.s.ticketKey, office.Link, l.ID, time.Now())
	g.must(err)
	second := editorAt{base: OfficePrefix + "/" + ticket, src: wopiSrc(g.s.office.WOPI, g.place.ID, g.minutes.ID),
		token: g.signed(office.Claims{Kind: office.Link, ID: l.ID, Opening: office.NewOpening(), ItemID: g.minutes.ID, Expires: time.Now().Add(office.TokenLifetime)})}
	for range most.Outsiders - most.Guest - most.Link {
		g.connects(second)
	}
	told("one connection of all outsiders too many", second)
	g.answered("a member, with outsiders at their limit", wopiPut, g.offer, g.opensOffice(bence, g.offer).AccessToken, 200)
	open[0].c.Close()
	g.hears("(gone)")
	for range 100 { // the place is free soon after
		if g.tryOffice(anna, g.minutes).Code == 200 {
			g.connects(guest)
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Error("a file closed makes no room for another")
}

// A file larger than 20 MB is not opened for an outsider, who may download it; a member opens it.
func TestALargeFileForOutsiders(t *testing.T) {
	ctx := context.Background()
	g := newGuestsOffice(t)
	size := func(n int64) index.Item {
		it, err := g.x.PutItem(ctx, g.place.ID, g.folder.ID, index.Seen{Name: "Offer.docx", Size: n, Changed: g.offer.Changed}, time.Now(), index.AddedBy{})
		g.must(err)
		return it
	}
	it := size(20_000_000)
	guest, link := g.opened(anna, it), g.opened(visitor, it)
	size(20_000_001)
	for _, who := range []asker{anna, visitor} {
		if rec := g.tryOffice(who, it); rec.Code != 409 || !strings.Contains(rec.Body.String(), "download it instead") {
			t.Errorf("a large file: %d %s", rec.Code, rec.Body)
		}
	}
	// A visitor's page offers the download, and no trying again: it stays too large.
	page := g.get(visitor, g.officePage(it)+"?lang=hu").Body.String()
	at := fmt.Sprintf("%s%s/items/%d", PublicPrefix, g.token, it.ID)
	if !strings.Contains(page, `href="`+at+`/download?lang=hu" download>Letöltés</a>`) || strings.Contains(page, at+"/edit") || !strings.Contains(page, "Offer.docx") {
		t.Errorf("a visitor's page for a large file: %s", page)
	}
	for _, e := range []editorAt{guest, link} {
		if got := g.do("POST", e.page(), e.form(), "Origin", driveOrigin); got.code != 409 {
			t.Errorf("the page of a file that grew: %d", got.code)
		}
		if _, code, _ := g.dial(e.socket()); code != 409 {
			t.Errorf("a connection to a file that grew: %d", code)
		}
	}
	g.opensOffice(bence, it)
}

// The Drive's pages that hold the editor let it be framed, and nothing else; their address goes no further.
func TestThePagesThatHoldTheEditor(t *testing.T) {
	g := newGuestsOffice(t)
	page := g.get(visitor, g.officePage(g.offer)+"?lang=hu")
	policy := page.Header().Get("Content-Security-Policy")
	at := "https://" + outsideHost
	for _, want := range []string{"default-src 'none'", "frame-src " + at, "form-action " + at, "frame-ancestors 'none'", styleHash(visitorOfficeStyle), styleHash(visitorOfficeScript)} {
		if !strings.Contains(policy, want) {
			t.Errorf("a visitor's page has the policy %s, without %s", policy, want)
		}
	}
	body := page.Body.String()
	for _, want := range []string{`<html lang="hu">`, "<title>Offer.docx</title>", "&amp;lang=hu", "JavaScript kell", fmt.Sprintf(`data-back="/s/%s/items/%d?lang=hu"`, g.token, g.offer.ID),
		`allow="clipboard-read ` + at + `; clipboard-write ` + at + `; fullscreen ` + at + `"`, "<style>" + visitorOfficeStyle + "</style>", "<script>" + visitorOfficeScript + "</script>"} {
		if !strings.Contains(body, want) {
			t.Errorf("a visitor's page has no %s:\n%s", want, body)
		}
	}
	if strings.Contains(body, insideHost) || page.Header().Get("Referrer-Policy") != "strict-origin" || page.Header().Get("Cache-Control") != "no-store" || page.Header().Get("Set-Cookie") != "" {
		t.Errorf("a visitor's page: %v\n%s", page.Header(), body)
	}
	if got := g.s.guestOfficePolicy(); got != "default-src 'self'; base-uri 'none'; form-action 'self' "+at+"; frame-src "+at+"; frame-ancestors 'none'; object-src 'none'" {
		t.Errorf("the guests' page has the policy %s", got)
	}
	if rec := g.get(anna, GuestPrefix+"/edit?place=1&item=1"); rec.Header().Get("Referrer-Policy") != "strict-origin" || rec.Header().Get("Content-Security-Policy") != g.s.guestOfficePolicy() {
		t.Errorf("the guests' page: %v", rec.Header())
	}
	// A refusal has the policy every visitor's page has.
	if rec := g.get(visitor, g.officePage(g.private)); rec.Code != 404 || rec.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Errorf("a refusal: %d %v", rec.Code, rec.Header())
	}
}

// An editor that does not answer, or not as it should, is no way out either.
func TestAnEditorThatAnswersBadly(t *testing.T) {
	g := newGuestsOffice(t)
	e := g.opened(anna, g.offer)
	g.connects(e)
	moved := strings.ReplaceAll(e.download(), "a1", "moved")
	if got := g.do("GET", moved, "", "Accept-Language", "hu"); got.code != 502 || got.header.Get("Location") != "" || !strings.Contains(got.body, "A szerkesztő most nem válaszol") {
		t.Errorf("an answer that leads elsewhere: %d %v %s", got.code, got.header, got.body)
	}
	g.s.office.Inside, _ = url.Parse("http://127.0.0.1:1")
	for _, uri := range []string{e.asset(), e.download()} {
		if got := g.do("GET", uri, ""); got.code != 502 {
			t.Errorf("without the editor: %d", got.code)
		}
	}
	if _, code, _ := g.dial(e.socket()); code != 502 {
		t.Errorf("a connection without the editor: %d", code)
	}
	if n := strings.Count(g.log.String(), "did not answer a guest"); n != 1 {
		t.Errorf("it is logged %d times", n)
	}
	// A place in the register is given back.
	g.must(func() error { g.s.office.Inside, _ = url.Parse(g.front.URL); return nil }())
	if got := g.tryOffice(anna, g.offer); got.Code != 200 {
		t.Errorf("after it: %d", got.Code)
	}
}

// Neither the log nor an answer holds a ticket, a token, a link's address or a guest's session.
func TestNoSecretInTheLogOfTheEditorsHost(t *testing.T) {
	g := newGuestsOffice(t)
	guest, link := g.opened(anna, g.offer), g.opened(visitor, g.offer)
	var answers []answer
	try := func() {
		for _, e := range []editorAt{guest, link} {
			for _, uri := range []string{e.asset(), e.download(), e.media(), e.clipboard(), e.page(), e.socket(), e.base + "/cool/convert-to"} {
				for _, origin := range []string{"https://evil.example", driveOrigin, "https://" + outsideHost} {
					answers = append(answers, g.do("GET", uri, "", "Origin", origin))
					if !strings.Contains(uri, "cool.html") {
						answers = append(answers, g.do("POST", uri, "x", "Origin", origin))
					}
				}
			}
			for _, origin := range []string{"https://evil.example", "https://" + outsideHost} {
				_, code, body := g.dial(e.socket(), "Origin", origin)
				answers = append(answers, answer{code: code, body: body})
			}
		}
	}
	try()
	inside := g.s.office.Inside
	g.s.office.Inside, _ = url.Parse("http://127.0.0.1:1")
	try()
	g.s.office.Inside = inside
	g.must(g.x.Close())
	try()
	said := g.log.String()
	for _, line := range []string{"refused a change that did not come", "did not answer a guest", "a request failed"} {
		if !strings.Contains(said, line) {
			t.Errorf("the log has no %q, so this tests less than it says:\n%s", line, said)
		}
	}
	for _, a := range answers {
		said += fmt.Sprint(a.header) + a.body
	}
	for name, secret := range map[string]string{"the guest's ticket": strings.TrimPrefix(guest.base, OfficePrefix+"/"), "the visitor's ticket": strings.TrimPrefix(link.base, OfficePrefix+"/"),
		"the guest's token": guest.token, "the visitor's token": link.token, "the link's address": g.token, "the guest's session": g.session} {
		if strings.Contains(said, strings.SplitN(secret, ".", 2)[0]) {
			t.Errorf("the log or an answer holds %s", name)
		}
	}
}

// The Drive stopping ends every connection, so the editor's pages connect again to the one that starts.
func TestTheDriveStoppingEndsConnections(t *testing.T) {
	g := newGuestsOffice(t)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	front := httptest.NewUnstartedServer(g.h)
	front.Config.BaseContext = func(net.Listener) context.Context { return ctx }
	front.Start()
	defer front.Close()
	g.front = front
	s := g.connects(g.opened(anna, g.offer))
	stop()
	s.ends(t)
	g.hears("(gone)")
}

// Every one of the editor's routes is of a kind officeParams and guardOffice know, and each is asked for in the tests above.
func TestTheEditorsRoutes(t *testing.T) {
	want := map[string]officeRoute{
		"POST /s/office/{ticket}/browser/{version}/cool.html": officePage, "GET /s/office/{ticket}/browser/{version}/{file...}": officeAsset,
		"GET /s/office/{ticket}/cool/ws": officeSocket, "GET /s/office/{ticket}/cool/{src}/download/{id}": officeDownload,
		"POST /s/office/{ticket}/cool/{src}/insertfile": officeInsert, "GET /s/office/{ticket}/cool/clipboard": officeCopied,
		"POST /s/office/{ticket}/cool/clipboard": officePasted, "GET /s/office/{ticket}/cool/media": officeMedia, "GET /s/office/{ticket}/cool/mediavtt": officeMedia,
	}
	got := map[string]officeRoute{}
	for _, rt := range officeRoutes() {
		got[rt.pattern] = rt.office
	}
	if !maps.Equal(got, want) {
		t.Errorf("the editor's routes are %v, want %v: whoever adds one checks what the editor answers there", got, want)
	}
}
