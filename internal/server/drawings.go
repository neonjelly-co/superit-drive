package server

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/neonjelly-co/superit-drive/internal/access"
	"github.com/neonjelly-co/superit-drive/internal/drawings"
	"github.com/neonjelly-co/superit-drive/internal/drive"
	"github.com/neonjelly-co/superit-drive/internal/index"
	"github.com/neonjelly-co/superit-drive/internal/sessions"
	"github.com/neonjelly-co/superit-drive/internal/text"
	"github.com/neonjelly-co/superit-drive/internal/transfers"
)

// Drawings: .excalidraw files, drawn in the Drive's own page (web/src/drawings) and kept by a room in the Drive for as
// long as somebody has one open (internal/drawings, which says how they are put together and saved). This file is what
// is HTTP about them, and who may do what: each person joins a drawing's room over a WebSocket, that guard let in as it
// does any request, and the room reads and saves the file through what is decided here again each time.

// drawingsName is Drawings in the list of editors.
const drawingsName = "drawings"

// drawingsEditor is Drawings in the list of editors (editors.go).
func (s *Server) drawingsEditor() editor {
	return editor{
		name: drawingsName,
		page: "drawing",
		extensions: func() []string {
			if s.drawings == nil {
				return nil
			}
			return []string{"excalidraw"}
		},
		outsiders: true,
		limits:    drawingsOutside,
		routes: []route{
			// The page, for the file in its query, as Superit Office's is.
			{pattern: "GET /drawing", action: access.Enter, policy: s.drawingsPolicy(), serve: s.serveInterface},
			{pattern: "GET /api/places/{place}/items/{item}/drawing", action: access.Download, place: "place", item: "item", serve: s.openDrawing},

			// The same for a guest, and for a visitor (drawingsoutside.go).
			{pattern: "GET " + GuestPrefix + "/drawing", action: access.SignInAsGuest, guest: true, policy: s.drawingsPolicy(), serve: s.guestPage},
			{pattern: "GET " + GuestPrefix + "/api/places/{place}/items/{item}/drawing", action: access.OpenAsGuest, guest: true, place: "place", item: "item", long: true, serve: s.openDrawing},
			{pattern: "GET /s/{token}/items/{item}/drawing", action: access.OpenThroughLink, link: "token", item: "item", policy: s.drawingsPolicy(), serve: s.visitorDrawing},
			{pattern: "GET /s/{token}/items/{item}/drawing/live", action: access.OpenThroughLink, link: "token", item: "item", long: true, serve: s.openDrawing},
		},
	}
}

// drawingsPolicy is the Content-Security-Policy of the drawing page: nothing but the Drive's own files, and
//
//   - images from data: and blob: addresses. The images of a drawing are in it, and are shown from there;
//   - the WebSocket by its address, because not every browser takes 'self' for it.
//
// Nothing may be framed: a page of another site in a drawing is shown as its address. Excalidraw needs no more: what of
// it would, WebAssembly and code made as it runs, is left out of the interface (web/vite-excalidraw.ts). And no other
// host is ever reached, whatever is in a drawing: an address in one tells nobody who looks at it.
func (s *Server) drawingsPolicy() string {
	socket := ""
	if s.address != nil {
		if o := originOf(s.address); len(o) > 4 && o[:4] == "http" {
			socket = " ws" + o[4:]
		}
	}
	return "default-src 'none'; script-src 'self'; style-src 'self'; font-src 'self'; " +
		"img-src 'self' data: blob:; connect-src 'self'" + socket + "; worker-src 'none'; frame-src 'none'; " +
		"base-uri 'none'; form-action 'none'; frame-ancestors 'none'; object-src 'none'"
}

// openDrawing is a drawing's file as its page opens it. As a WebSocket it joins the drawing's room, and the messages of
// internal/drawings/message.go go over it until either side ends it. A browser keeps the answer to a WebSocket that was
// refused from its page, so the page asks first without one, and gets any refusal with its reason.
//
//	GET /api/places/{place}/items/{item}/drawing
//	GET /s/guest/api/places/{place}/items/{item}/drawing[?opening=…]
//	GET /s/{token}/items/{item}/drawing/live[?opening=…]
//	200 {"name": "Plan.excalidraw", "canWrite": true[, "opening": "…"]}
func (s *Server) openDrawing(w http.ResponseWriter, r *http.Request, c call) {
	opening := ""
	if c.isOutsider() {
		opening = s.drawingOpening(r, c)
	}
	if s.drawings == nil || c.item == nil || c.item.Folder {
		s.refuse(w, r, http.StatusNotFound, notHere)
		return
	}
	if e, ok := s.editorFor(c.item.Name, c.isOutsider()); !ok || e.name != drawingsName {
		s.refuse(w, r, http.StatusConflict, noEditor)
		return
	}
	if !opensWebSocket(r) {
		out := map[string]any{"name": c.item.Name, "canWrite": mayChange(c.person, c.access)}
		if c.isOutsider() {
			if !s.drawingHasRoom(w, r, c) {
				return
			}
			if out["opening"] = r.URL.Query().Get("opening"); opening == "" {
				out["opening"] = s.newDrawingOpening(c)
				s.used(r, c)
			}
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	if c.isOutsider() && opening == "" {
		s.refuse(w, r, http.StatusForbidden, askFirst)
		return
	}
	// guard saw that it comes from the Drive's own page (fromOwnPage): what the library would compare the Origin with
	// is the Host, which a proxy may change. Messages go as they are: compressing them takes memory for each connection.
	ws, err := websocket.Accept(narrow{w}, r, &websocket.AcceptOptions{InsecureSkipVerify: true, CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return // it was answered
	}
	defer ws.CloseNow()
	conn := &socket{ws}
	ws.SetReadLimit(max(drawings.DefaultLimits.Image, int64(drawings.DefaultLimits.Message)) + 64<<10)
	// The connection is the session's from here on, and its end the context's: Go's server no longer watches it.
	ctx := context.WithoutCancel(r.Context())
	ses := s.drawings.Session(s.drawingPerson(r, c, opening), conn)
	entry, err := s.enterSession(r, c, drawingsName, func(now sessions.May) {
		if now == sessions.Nothing {
			// Whoever lost it because it is in the trash is told that. drawingAgain tells the two apart.
			if _, err := s.drawingAgain(ctx, r, c); errors.Is(err, drawings.ErrGone) {
				ses.Gone()
				return
			}
		}
		ses.Lost(now)
	})
	if err != nil {
		why := drawings.Broken
		switch {
		case errors.Is(err, sessions.ErrNoAccess):
			why = drawings.NoAccess
		case errors.Is(err, sessions.ErrFull), errors.Is(err, sessions.ErrGuestFull), errors.Is(err, sessions.ErrLinkFull):
			why = drawings.Busy
		default:
			s.log.Error("a drawing's session could not be registered", "error", err)
		}
		conn.Close(why)
		return
	}
	defer entry.Leave()
	defer s.drawers.enter(s.slots)()
	ses.Run(ctx, drawings.Key{Place: c.place.ID, Item: c.item.ID}, entry.May())
}

// drawers counts the people who have a drawing open. While there are any, transfers have fewer slots.
type drawers struct {
	mu      sync.Mutex
	n       int
	release func()
}

func (d *drawers) enter(slots *transfers.Gate) (leave func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.n++; d.n == 1 {
		d.release = slots.Spare(transfers.SpareForDrawings)
	}
	return func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.n--; d.n == 0 {
			d.release()
		}
	}
}

// drawingPerson is whoever made the call c, an outsider with the opening given, as the room of their drawing knows
// them. Each time the room reads or saves the file as them, it is decided again.
func (s *Server) drawingPerson(r *http.Request, c call, opening string) drawings.Person {
	id := "member|" + c.member.UserID
	switch {
	case c.link != nil:
		id = "opening|" + opening
	case c.guest != nil:
		id = "guest|" + strconv.FormatInt(c.guest.ID, 10)
	}
	return drawings.Person{
		File:     c.item.Name,
		ID:       id,
		Outsider: c.isOutsider(),
		Visitor:  c.link != nil,
		Name:     func(lang text.Lang) string { return s.shownName(c, opening, lang) },
		Lang:     text.Of(r),
		Load: func(ctx context.Context) (io.ReadCloser, time.Time, error) {
			now, err := s.drawingAgain(ctx, r, c)
			if err != nil {
				return nil, time.Time{}, err
			}
			release, err := s.slots.Wait(ctx, classOf(c), turnWait)
			if err != nil {
				return nil, time.Time{}, drawings.ErrBusy
			}
			f, err := s.drive.Download(ctx, *now.place, *now.item, nil, "")
			if err != nil {
				release()
				return nil, time.Time{}, drawingError(err)
			}
			// What the storage says with the bytes, not what the index last saw: a save compares it with the storage's.
			changed, err := http.ParseTime(f.Modified)
			if err != nil {
				changed = now.item.Changed
			}
			return &slotted{f.Body, release}, changed, nil
		},
		Save: func(ctx context.Context, body io.Reader, size int64, unchanged time.Time) (time.Time, error) {
			decide := func(ctx context.Context) (index.Place, index.Item, error) {
				now, err := s.drawingAgain(ctx, r, c)
				if err != nil {
					return index.Place{}, index.Item{}, err
				}
				if !mayChange(now.person, now.access) {
					return index.Place{}, index.Item{}, drawings.ErrMayNot
				}
				return *now.place, *now.item, nil
			}
			// Once before anything is sent to the storage, and by Save once more when all of it is there.
			p, it, err := decide(ctx)
			if err != nil {
				return time.Time{}, err
			}
			saved, err := s.drive.Save(ctx, p, it, body, size, unchanged, c.by(), decide)
			return saved.Changed, drawingError(err)
		},
		Look: func(ctx context.Context) (drawings.Seen, error) {
			now, err := s.drawingAgain(ctx, r, c)
			if err != nil {
				return drawings.Seen{}, err
			}
			seen, err := s.drive.Look(ctx, *now.place, *now.item)
			return drawings.Seen{Name: seen.Name, Changed: seen.Changed, Size: seen.Size}, drawingError(err)
		},
		Beside: func(ctx context.Context, body io.Reader, size int64, at time.Time) (string, error) {
			return s.saveBeside(ctx, r, c, body, size, at)
		},
	}
}

// saveBeside saves body, which a drawing's room had when something else wrote its file, as another file in the same
// folder, where the person who opened it with the call c must be allowed to put one. The time in its name is UTC, as the
// Drive does not know anybody's time zone.
func (s *Server) saveBeside(ctx context.Context, r *http.Request, c call, body io.Reader, size int64, at time.Time) (string, error) {
	var name string
	decide := func(ctx context.Context) (index.Place, *index.Item, error) {
		now, err := s.drawingAgain(ctx, r, c)
		if err != nil {
			return index.Place{}, nil, err
		}
		if name == "" {
			name = drive.Beside(now.item.Name, "conflict "+at.UTC().Format("2006-01-02 15:04"))
		}
		where := now.access.Up(len(now.item.Above))
		if !access.Decide(now.person, access.Upload, where) && !access.Decide(now.person, access.UploadAsGuest, where) {
			return index.Place{}, nil, drawings.ErrMayNot
		}
		if len(now.item.Above) == 0 {
			return *now.place, nil, nil
		}
		folder, err := s.drive.Item(ctx, *now.place, now.item.ParentID)
		return *now.place, &folder, err
	}
	p, folder, err := decide(ctx)
	if err != nil {
		return "", drawingError(err)
	}
	up, err := s.drive.Upload(ctx, p, folder, name, body, size, drive.KeepBoth, c.by(), decide)
	var bad *drive.BadName
	if errors.As(err, &bad) {
		return "", drawings.ErrMayNot // it would not be taken at any other time either
	}
	return up.Name, drawingError(err)
}

// drawingAgain decides again on a call that opened a drawing.
func (s *Server) drawingAgain(ctx context.Context, r *http.Request, c call) (call, error) {
	now, err := s.again(ctx, r.WithContext(ctx), c)
	if errors.Is(err, errSwitchedOffNow) {
		return call{}, drawings.ErrMayNot
	}
	if errors.Is(err, errNoLongerMay) {
		// The same for them, but not for the room: a file that is gone is gone for everyone in it.
		if _, err := s.drive.Item(ctx, *c.place, c.item.ID); errors.Is(err, index.ErrNoItem) {
			return call{}, drawings.ErrGone
		}
		return call{}, drawings.ErrMayNot
	}
	if err == nil && now.place.ID != c.place.ID {
		return call{}, drawings.ErrGone // a link followed its file into another place
	}
	return now, err
}

// drawingError is an error of the Drive's as a room knows it.
func drawingError(err error) error {
	for _, to := range []struct{ from, to error }{{drive.ErrChanged, drawings.ErrChanged}, {drive.ErrFull, drawings.ErrFull},
		{drive.ErrBusy, drawings.ErrBusy}, {drive.ErrGone, drawings.ErrGone}, {drive.ErrNotAFile, drawings.ErrGone},
		{index.ErrNoItem, drawings.ErrGone}, {index.ErrNoPlace, drawings.ErrGone}} {
		if errors.Is(err, to.from) {
			return to.to
		}
	}
	return err
}

// slotted is a file being read in a transfer slot, given back when it is closed.
type slotted struct {
	io.ReadCloser
	release func()
}

func (s *slotted) Close() error {
	defer s.release()
	return s.ReadCloser.Close()
}

// narrow is an answer whose connection gets small network buffers when it is taken over. A transfer needs large ones
// (transfers.SocketBuffer), but there are only few of those at once. And what waits in a buffer for a slow line cannot
// be left out any more when there is something newer.
type narrow struct{ http.ResponseWriter }

const narrowBuffer = 32 << 10

func (n narrow) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(n.ResponseWriter).Hijack()
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetReadBuffer(narrowBuffer)
		_ = tc.SetWriteBuffer(narrowBuffer)
	}
	return conn, rw, err
}

// socket is a WebSocket as a room's session uses it.
type socket struct{ ws *websocket.Conn }

func (c *socket) Read(ctx context.Context) (binary bool, message io.Reader, err error) {
	kind, message, err := c.ws.Reader(ctx)
	return kind == websocket.MessageBinary, message, err
}

func (c *socket) Write(ctx context.Context, binary bool, write func(io.Writer) error) error {
	kind := websocket.MessageText
	if binary {
		kind = websocket.MessageBinary
	}
	w, err := c.ws.Writer(ctx, kind)
	if err != nil {
		return err
	}
	if err := write(w); err != nil {
		_ = c.ws.CloseNow() // half a message is none
		return err
	}
	return w.Close()
}

func (c *socket) Ping(ctx context.Context) error { return c.ws.Ping(ctx) }

func (c *socket) Close(why drawings.Reason) {
	switch why {
	case "":
		_ = c.ws.CloseNow() // they left
	case drawings.Restarting:
		_ = c.ws.Close(websocket.StatusServiceRestart, string(why))
	case drawings.BadMessage:
		_ = c.ws.Close(websocket.StatusPolicyViolation, string(why))
	default:
		_ = c.ws.Close(4000, string(why))
	}
}
