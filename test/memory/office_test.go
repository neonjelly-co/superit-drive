//go:build memory

package memory

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Outsiders in Superit Office while everything else goes on: as many as may be, passed on by the Drive. The editor is a
// stand-in that runs with the test, and sends more than the real one does: parts of the document's picture, one after the other, as
// fast as the Drive takes them. Two of five pages are on slow lines, so that whatever the Drive keeps for them is full.
const (
	officePages = 5
	officeSlow  = 200 << 10 // bytes a second
	officeTile  = 300 << 10
	officeFile  = 4 << 20 // the largest of the editor's own files: its program

	officeHost   = "office.test"
	officeGuests = "office-guests.test"
)

// standInOffice starts the editor, and returns the settings of a Drive in Docker that uses it, as docker run has them.
func standInOffice(t *testing.T) []string {
	host := "127.0.0.1" // in Docker Desktop a container reaches this computer's own
	if runtime.GOOS == "linux" {
		host = "0.0.0.0"
	}
	l, err := net.Listen("tcp", host+":0")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /hosting/discovery", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `<wopi-discovery><net-zone name="external-https"><app name="writer"><action name="edit" ext="docx" urlsrc="https://%s/browser/0a1b2c3d4e/cool.html?"/></app></net-zone></wopi-discovery>`, officeHost)
	})
	mux.HandleFunc("GET /browser/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		_, _ = w.Write(make([]byte, officeFile))
	})
	mux.HandleFunc("GET /cool/", func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		go func() { _, _ = io.Copy(io.Discard, conn) }()
		_, _ = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: s3pPLMBiTxaQ9kYGzzhZRbK+xOo=\r\n\r\n")
		tile := binary.BigEndian.AppendUint64([]byte{0x82, 127}, officeTile)
		tile = append(tile, "tile: nviewid=0 part=0 width=256 height=256\n"...)
		tile = append(tile, make([]byte, officeTile+10-len(tile))...)
		for err == nil {
			_, err = conn.Write(tile)
		}
	})
	s := &http.Server{Handler: mux}
	go func() { _ = s.Serve(l) }()
	t.Cleanup(func() { _ = s.Close() })
	_, port, _ := net.SplitHostPort(l.Addr().String())
	return []string{"--add-host", "stand-in:host-gateway", "-e", "DRIVE_OFFICE_URL=https://" + officeHost,
		"-e", "DRIVE_OFFICE_DISCOVERY_URL=http://stand-in:" + port + "/hosting/discovery", "-e", "DRIVE_WOPI_LISTEN=:8081",
		"-e", "DRIVE_WOPI_ADDRESS=http://superit-drive:8081", "-e", "DRIVE_OUTSIDE_OFFICE_URL=https://" + officeGuests}
}

// officePage is a visitor's page with a document open.
type officePage struct {
	conn net.Conn
	got  atomic.Int64
	err  atomic.Pointer[error]
	stop atomic.Bool
}

var (
	formAction = regexp.MustCompile(`action="([^"]+)"`)
	formToken  = regexp.MustCompile(`name="access_token" value="([^"]+)"`)
)

// opensOffice opens a document through each of enough links, two pages to a link, and reads what comes.
func (c *client) opensOffice(t *testing.T, place, folder int64) (pages []*officePage) {
	var link string
	var item int64
	for i := range officePages {
		if i%2 == 0 {
			var it struct{ ID int64 }
			content := "a document"
			if status, err := c.json(http.MethodPost, fmt.Sprintf("/api/places/%d/items/%d/files?name=Offer+%d.docx", place, folder, i), strings.NewReader(content), int64(len(content)), &it); err != nil || status != http.StatusCreated {
				t.Fatalf("a document: %d %v", status, err)
			}
			var got struct{ Link struct{ Address string } }
			if status, err := c.json(http.MethodPost, fmt.Sprintf("/api/places/%d/items/%d/link", place, it.ID), nil, 0, &got); err != nil || status != http.StatusCreated {
				t.Fatalf("a link: %d %v", status, err)
			}
			item, link = it.ID, strings.TrimPrefix(got.Link.Address, driveAddress)
		}
		var body []byte
		for wait := time.Now(); ; time.Sleep(300 * time.Millisecond) { // until the Drive has read what the editor opens
			res, err := http.Get(fmt.Sprintf("%s%s/items/%d/edit", c.base, link, item))
			if err != nil {
				t.Fatal(err)
			}
			body, _ = io.ReadAll(res.Body)
			res.Body.Close()
			if res.StatusCode == http.StatusOK {
				break
			}
			if time.Since(wait) > 30*time.Second {
				t.Fatalf("a visitor opening a document: %d %s", res.StatusCode, body)
			}
		}
		action, token := formAction.FindSubmatch(body), formToken.FindSubmatch(body)
		if action == nil || token == nil {
			t.Fatalf("a visitor's page: %s", body)
		}
		u, err := url.Parse(strings.ReplaceAll(string(action[1]), "&amp;", "&"))
		if err != nil {
			t.Fatal(err)
		}
		base, _, _ := strings.Cut(u.Path, "/browser/")
		// The page loads the editor's program first.
		req, _ := http.NewRequest(http.MethodGet, c.base+base+"/browser/0a1b2c3d4e/bundle.js", nil)
		req.Host = officeGuests
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if n, _ := io.Copy(io.Discard, res.Body); res.StatusCode != http.StatusOK || n != officeFile {
			t.Fatalf("the editor's program: %d, %d bytes", res.StatusCode, n)
		}
		res.Body.Close()

		p := &officePage{}
		if p.conn, err = net.Dial("tcp", strings.TrimPrefix(c.base, "http://")); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = p.conn.Close() })
		src := u.Query().Get("WOPISrc")
		fmt.Fprintf(p.conn, "GET %s/cool/ws?WOPISrc=%s&access_token=%s&access_token_ttl=%d&no_auth_header=&compat= HTTP/1.1\r\nHost: %s\r\nOrigin: https://%s\r\n"+
			"Upgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n",
			base, url.QueryEscape(src), url.QueryEscape(string(token[1])), time.Now().Add(time.Hour).UnixMilli(), officeGuests, officeGuests)
		r := bufio.NewReaderSize(p.conn, 4<<10)
		answer, err := http.ReadResponse(r, nil)
		if err != nil || answer.StatusCode != http.StatusSwitchingProtocols {
			t.Fatalf("a visitor's connection to the editor: %v %v", answer, err)
		}
		var from io.Reader = r
		if i >= officePages-2 {
			from = &throttled{r: r, rate: officeSlow, start: time.Now()}
		}
		go p.read(from)
		// A page that says nothing for long is taken for lost. A browser's answers the editor's pings by itself.
		go func() {
			for !p.stop.Load() {
				if _, err := p.conn.Write([]byte{0x8a, 0x80, 1, 2, 3, 4}); err != nil {
					return
				}
				time.Sleep(20 * time.Second)
			}
		}()
		pages = append(pages, p)
	}
	return pages
}

func (p *officePage) read(r io.Reader) {
	buf := make([]byte, 16<<10)
	for {
		n, err := r.Read(buf)
		p.got.Add(int64(n))
		if err != nil {
			if !p.stop.Load() {
				p.err.Store(&err)
			}
			return
		}
	}
}

// closes says whether the page was there until now, and got what the editor sent.
func (p *officePage) closes() error {
	p.stop.Store(true)
	_ = p.conn.Close()
	if err := p.err.Load(); err != nil {
		return *err
	}
	if p.got.Load() < officeTile {
		return errors.New("it got next to nothing")
	}
	return nil
}
