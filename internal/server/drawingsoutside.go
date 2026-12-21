package server

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io/fs"
	"net/http"
	"strconv"
	"strings"

	"github.com/neonjelly-co/superit-drive/internal/sessions"
	"github.com/neonjelly-co/superit-drive/internal/text"
)

// Drawings for guests and visitors. Both reach them on the Drive's own address, under the public prefix: a guest with
// their cookie, on the guests' page, and a visitor with their link, on a page of their own that is the drawing's and
// nothing else's. What they may do is decided like anything else of theirs, for as long as they have it open.
//
// Their page asks for the drawing before it connects, and again each time it does (openDrawing). The first time it gets
// an opening: a word, signed by the Drive for this person and this file, that it brings along from then on. Without one
// there is no connection. So opening a drawing counts as one use of the link, or of the guest's invitations, however
// often the connection is made again; and a visitor has the same made-up name all that time (shownName).

// drawingsOutside are how many windows with a drawing outsiders may have open at once: half of all there may be
// (drawings.DefaultLimits.People), and no one guest or link all of those.
var drawingsOutside = sessions.Limits{Guest: 5, Link: 15, Outsiders: 25}

// isOutsider says whether a guest or a visitor made the call.
func (c call) isOutsider() bool { return c.link != nil || c.guest != nil }

// drawingOpening is the word of the opening that an outsider's request brings along, "" when it has none of theirs.
func (s *Server) drawingOpening(r *http.Request, c call) string {
	word, mac, _ := strings.Cut(r.URL.Query().Get("opening"), ".")
	if word == "" || !hmac.Equal([]byte(mac), []byte(s.openingMAC(word, c))) {
		return ""
	}
	return word
}

// newDrawingOpening is an opening of the drawing of the call c, as its page brings it along.
func (s *Server) newDrawingOpening(c call) string {
	word := rand.Text()
	return word + "." + s.openingMAC(word, c)
}

func (s *Server) openingMAC(word string, c call) string {
	var kind string
	var id int64
	switch {
	case c.link != nil:
		kind, id = "link", c.link.ID
	case c.guest != nil:
		kind, id = "guest", c.guest.ID
	}
	h := hmac.New(sha256.New, s.openingKey)
	h.Write([]byte(strings.Join([]string{kind, strconv.FormatInt(id, 10), strconv.FormatInt(c.place.ID, 10), strconv.FormatInt(c.item.ID, 10), word}, "|")))
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil))
}

func openingKey(headerSecret string) []byte {
	h := hmac.New(sha256.New, []byte(headerSecret))
	h.Write([]byte("superit-drive: openings of drawings"))
	return h.Sum(nil)
}

// drawingHasRoom says whether the outsider who made the call c may open another drawing now. When not, they were
// answered why. It keeps no place: the connection takes one (enterSession).
func (s *Server) drawingHasRoom(w http.ResponseWriter, r *http.Request, c call) bool {
	ses := sessions.Session{Editor: drawingsName}
	if c.link != nil {
		ses.Link = c.link.ID
	} else {
		ses.Guest = c.guest.ID
	}
	var why text.Message
	switch err := s.sessions.Full(ses); {
	case err == nil:
		return true
	case errors.Is(err, sessions.ErrGuestFull):
		why = guestsDrawings
	case errors.Is(err, sessions.ErrLinkFull):
		why = linksDrawings
	default:
		why = outsidersDrawings
	}
	w.Header().Set("Retry-After", "60")
	refuseWith(w, r, http.StatusServiceUnavailable, nil, why)
	return false
}

// visitorDrawing is the page of a drawing for a visitor: the interface's visitor.html, whose files come from the guests'
// prefix, as the members' are behind the sign-in.
//
//	GET /s/{token}/items/{item}/drawing
func (s *Server) visitorDrawing(w http.ResponseWriter, r *http.Request, c call) {
	e, ok := s.editorFor(c.item.Name, true)
	if c.item.Folder || !ok || e.name != drawingsName {
		w.Header().Set("Content-Security-Policy", visitorPolicy)
		s.refuse(w, r, http.StatusNotFound, notHere)
		return
	}
	page, err := fs.ReadFile(s.ui, "visitor.html")
	if err != nil {
		w.Header().Set("Content-Security-Policy", visitorPolicy)
		s.refuse(w, r, http.StatusServiceUnavailable, noInterface)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	_, _ = w.Write(bytes.ReplaceAll(page, []byte(`="./`), []byte(`="`+GuestPrefix+`/`)))
}
