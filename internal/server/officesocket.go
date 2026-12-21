package server

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/neonjelly-co/superit-drive/internal/access"
	"github.com/neonjelly-co/superit-drive/internal/office"
	"github.com/neonjelly-co/superit-drive/internal/sessions"
)

const (
	// officeQuiet is how long the editor's page may be silent before its connection is taken for lost. The editor pings it
	// every few seconds, and the browser answers whatever the page is doing.
	officeQuiet = 2 * time.Minute
	// officeStall is how long either side may take to take a message.
	officeStall = 30 * time.Second
	// officeFarewell is how long a session that has ended may take to finish the message on its way, and again to be told.
	officeFarewell = time.Second
	// officeJustOpened is how long after its page was made a connection is taken for that page's first.
	officeJustOpened = time.Minute
	// officeTold is how long a page that is told there is no room may take to hear it.
	officeTold = 5 * time.Second
)

// connectOffice passes on the connection between the editor's page and the editor, for as long as the person may open the
// file: it is in the register of open sessions (enterSession), which says when that ends.
//
// Of what the page sends, only what the person may send goes on (office.Sender). Whether they may change the file is
// settled as it starts; when that is taken away it ends, and the page connects again, and may then only view.
func (s *Server) connectOffice(w http.ResponseWriter, r *http.Request, a officeAsked, c call) {
	o := &officeConn{turn: make(chan struct{}, 1)}
	may := func(ctx context.Context) (sessions.May, time.Time, error) { return s.officeMay(ctx, a.claims) }
	entry, err := s.enterSessionOf(r.Context(), c, officeName, o.lost, may)
	if err != nil {
		switch {
		case errors.Is(err, sessions.ErrGuestFull), errors.Is(err, sessions.ErrLinkFull), errors.Is(err, sessions.ErrFull):
			// There was room as the page was made (officeHasRoom), and others took it. The page asks again by itself, which is
			// right for one that lost its connection; a new one would only say that the server is not set up right.
			if time.Until(a.claims.Expires) > office.TokenLifetime-officeJustOpened && tellNoRoom(w, r) {
				return
			}
			w.Header().Set("Retry-After", "10")
			w.WriteHeader(http.StatusServiceUnavailable)
		case errors.Is(err, sessions.ErrNoAccess):
			officeNothing(w)
		default:
			s.officeRefused(w, r, err)
		}
		return
	}
	defer entry.Leave()
	file := fileOf(a.claims)
	s.outside.open.add(file, 1)
	defer s.outside.open.add(file, -1)

	out, err := s.forOffice(r, a, nil)
	if err != nil {
		s.officeRefused(w, r, err)
		return
	}
	// No extension is asked for: one that packs messages would hide them from the Drive.
	key := r.Header.Values("Sec-Websocket-Key")
	if len(key) != 1 || r.Header.Get("Sec-Websocket-Version") != "13" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	out.Header.Set("Connection", "Upgrade")
	out.Header.Set("Upgrade", "websocket")
	out.Header.Set("Sec-Websocket-Version", "13")
	out.Header.Set("Sec-Websocket-Key", key[0])
	res, err := s.outside.transport.RoundTrip(out)
	if err != nil {
		s.officeSilent(w, r, err)
		return
	}
	defer res.Body.Close()
	editor, ok := res.Body.(io.ReadWriteCloser)
	if !ok || res.StatusCode != http.StatusSwitchingProtocols || res.Header.Get("Sec-Websocket-Extensions") != "" {
		s.officeSilent(w, r, errors.New("it did not open a connection"))
		return
	}
	page, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		s.officeRefused(w, r, err)
		return
	}
	defer page.Close()
	_ = page.SetDeadline(time.Now().Add(officeStall))
	if _, err := io.WriteString(page, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: "+
		res.Header.Get("Sec-Websocket-Accept")+"\r\n\r\n"); err != nil {
		return
	}
	o.begin(page, editor)
	// The Drive stopping ends it too.
	defer context.AfterFunc(r.Context(), o.end)()

	sender := office.Sender{Source: a.src, Change: entry.May() == sessions.Change, Rename: func() bool {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		now, err := s.wopiDecide(ctx, a.claims, wopiRenaming)
		return err == nil && access.Decide(now.person, now.action, now.access)
	}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer o.end()
		_ = office.FromPage(editor, bufio.NewReaderSize(pageReader{page, buffered.Reader}, 4<<10),
			func(message []byte, whole bool) bool { return !o.hasEnded() && sender.Passes(message, whole) })
	}()
	from, to := originOf(s.office.Public)+"/cool/", s.officeBase(r.PathValue("ticket"))+"/cool/"
	_ = office.ToPage(pageWriter{page}, bufio.NewReaderSize(editor, 4<<10), from, to, o.turn)
	o.end()
	<-done
}

// tellNoRoom answers a connection only to say that the session is over, so that the page around the editor loads again and
// says why the file does not open. It reports whether the request was answered.
func tellNoRoom(w http.ResponseWriter, r *http.Request) bool {
	key := r.Header.Values("Sec-Websocket-Key")
	if len(key) != 1 || r.Header.Get("Sec-Websocket-Version") != "13" {
		return false
	}
	page, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return false
	}
	defer page.Close()
	_ = page.SetDeadline(time.Now().Add(officeTold))
	accept := sha1.Sum([]byte(key[0] + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11")) // as RFC 6455 has it
	if _, err := io.WriteString(page, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: "+
		base64.StdEncoding.EncodeToString(accept[:])+"\r\n\r\n"+string(office.SessionOver())); err != nil {
		return true
	}
	// What the page sends meanwhile is read, and dropped: a connection closed with something unread in it may lose what was
	// said last.
	_, _ = io.Copy(io.Discard, buffered)
	return true
}

// officeMay is what the person of a token may do with its file now, and until when at most: a session does not outlast the
// token it was opened with.
func (s *Server) officeMay(ctx context.Context, claims office.Claims) (sessions.May, time.Time, error) {
	left := time.Until(claims.Expires)
	if left <= 0 {
		return sessions.Nothing, time.Time{}, nil
	}
	c, err := s.wopiDecide(ctx, claims, wopiRead)
	if err == nil {
		err = s.stillSignedIn(ctx, c.guest)
	}
	if officeGone(err) {
		return sessions.Nothing, time.Time{}, nil
	}
	if err != nil {
		return sessions.Nothing, time.Time{}, err
	}
	may, until := mayWith(c)
	if ends := s.drive.Now().Add(left); until.IsZero() || ends.Before(until) {
		until = ends
	}
	return may, until, nil
}

// An officeConn is a connection between the editor's page and the editor.
type officeConn struct {
	turn chan struct{} // held by whoever sends the page a message

	mu     sync.Mutex
	over   bool // it ended, or is not to begin: nothing more from the page goes on
	page   net.Conn
	editor io.Closer
	said   chan struct{} // closed when the page was told that it has ended, if it is being told
}

// begin gives the connection its two ends, and ends it at once if its person lost their access meanwhile.
func (o *officeConn) begin(page net.Conn, editor io.Closer) {
	o.mu.Lock()
	o.page, o.editor = page, editor
	over := o.over
	o.mu.Unlock()
	if over {
		o.end()
	}
}

func (o *officeConn) hasEnded() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.over
}

// lost ends the session when its person may do less (sessions.Session.Lost). Whoever may still view connects again by
// themselves, as a new session; whoever may do nothing is told that it is over. The editor gets nothing more from them
// from here on, and they get no more than what the editor sends until its message on its way is whole, or officeFarewell
// has passed.
func (o *officeConn) lost(now sessions.May) {
	o.mu.Lock()
	if o.over || o.page == nil { // begin sees it
		o.over = true
		o.mu.Unlock()
		return
	}
	o.over = true
	o.said = make(chan struct{})
	page := o.page
	o.mu.Unlock()
	say := office.Goodbye()
	if now == sessions.Nothing {
		say = office.SessionOver()
	}
	select {
	case o.turn <- struct{}{}: // never given back: nothing is sent after it
		_ = page.SetWriteDeadline(time.Now().Add(officeFarewell))
		_, _ = page.Write(say)
	case <-time.After(officeFarewell):
	}
	close(o.said)
	o.end()
}

// end closes both ends, once the page was told if it is being told.
func (o *officeConn) end() {
	o.mu.Lock()
	o.over = true
	page, editor, said := o.page, o.editor, o.said
	o.mu.Unlock()
	if said != nil {
		<-said
	}
	if page != nil {
		_ = editor.Close()
		_ = page.Close()
	}
}

// pageReader reads from the page's connection, with what the server had read of it already first; the page must send
// something within officeQuiet.
type pageReader struct {
	conn net.Conn
	r    io.Reader
}

func (p pageReader) Read(b []byte) (int, error) {
	_ = p.conn.SetReadDeadline(time.Now().Add(officeQuiet))
	return p.r.Read(b)
}

type pageWriter struct{ conn net.Conn }

func (p pageWriter) Write(b []byte) (int, error) {
	_ = p.conn.SetWriteDeadline(time.Now().Add(officeStall))
	return p.conn.Write(b)
}
