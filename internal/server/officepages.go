package server

import (
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strconv"

	"github.com/neonjelly-co/superit-drive/internal/sessions"
	"github.com/neonjelly-co/superit-drive/internal/text"
)

// The pages on the Drive's own address that hold Superit Office for guests and visitors, in a frame that is at the
// editor's address for them (officeproxy.go). A guest's is the interface's, as a member's is; a visitor's is made here.
//
// The page opens the editor with a form posted into the frame, which holds the token. The editor's address takes it only
// from the Drive's own page, by its Origin; so these pages send their origin along, and no more of their address
// (Referrer-Policy: strict-origin). A visitor's address holds their link.

// officeHasRoom says whether the file of the call c may be opened now: always for a member; for an outsider when they
// have few enough open, all of them together too, and the file is not too large. ok is false when the person was already
// answered. It keeps no place: the editor's connection takes one (connectOffice), and is refused if it has gone meanwhile.
func (s *Server) officeHasRoom(w http.ResponseWriter, r *http.Request, c call) (ok bool) {
	ses := sessions.Session{Editor: officeName}
	switch {
	case c.link != nil:
		ses.Link = c.link.ID
	case c.guest != nil:
		ses.Guest = c.guest.ID
	default:
		return true
	}
	if c.item.Size > officeOutsideMost {
		s.notInOffice(w, r, c, http.StatusConflict, tooLargeTitle, tooLargeHere)
		return false
	}
	var why text.Message
	switch err := s.sessions.Full(ses); {
	case err == nil:
		return true
	case errors.Is(err, sessions.ErrGuestFull):
		why = guestsDocuments
	case errors.Is(err, sessions.ErrLinkFull):
		why = linksDocuments
	default:
		why = outsidersFull
	}
	w.Header().Set("Retry-After", "60")
	s.notInOffice(w, r, c, http.StatusServiceUnavailable, tooManyOpen, why)
	return false
}

// notInOffice says why the editor does not open the file of the call c, which its person may download: a visitor's page
// offers that, and opening it again when that may work later. The interface's page does the same for a guest and a
// member, by the answer's status.
func (s *Server) notInOffice(w http.ResponseWriter, r *http.Request, c call, status int, title, why text.Message) {
	if c.link == nil {
		s.refuse(w, r, status, why)
		return
	}
	l, keep := text.Of(r), keepLang(r)
	at := PublicPrefix + r.PathValue("token") + "/items/" + strconv.FormatInt(c.item.ID, 10)
	v := visitorView{Heading: title.In(l), Message: why.In(l), Name: c.item.Name, Download: keep(at + "/download")}
	if status == http.StatusServiceUnavailable {
		v.Again = keep(at + "/edit")
	}
	s.renderVisitor(w, r, status, v)
}

// officeForOutsiders is the editor's page, at the address of the discovery document, at that of the person of a ticket.
func (s *Server) officeForOutsiders(editor, ticket string) (string, error) {
	u, err := url.Parse(editor)
	if err != nil || s.office.Outside == nil {
		return "", errors.New("the editor has no address for guests and visitors")
	}
	return s.officeBase(ticket) + u.Path + "?", nil
}

// guestOfficePolicy is the policy of the guests' page that holds the editor; "" without an address for them.
func (s *Server) guestOfficePolicy() string {
	if s.office == nil || s.office.Outside == nil {
		return ""
	}
	return officeHolderPolicy(originOf(s.office.Outside))
}

// guestOfficePage is the guests' interface, on the page that opens a file in the editor.
//
//	GET /s/guest/edit?place=…&item=…
func (s *Server) guestOfficePage(w http.ResponseWriter, r *http.Request, c call) {
	w.Header().Set("Referrer-Policy", "strict-origin")
	s.guestPage(w, r, c)
}

// visitorOfficePolicy is the policy of a visitor's page that holds the editor: its own style and script, and the editor's
// address to frame and to post to.
func (s *Server) visitorOfficePolicy() string {
	if s.office == nil || s.office.Outside == nil {
		return ""
	}
	at := originOf(s.office.Outside)
	return "default-src 'none'; style-src '" + styleHash(visitorOfficeStyle) + "'; script-src '" + styleHash(visitorOfficeScript) +
		"'; frame-src " + at + "; form-action " + at + "; base-uri 'none'; frame-ancestors 'none'"
}

// visitorOffice is the page that opens a file for a visitor. Closing the editor leads to the file's own page, with its
// download; a session that has ended leads to this page again, which opens the file anew or says why not.
//
//	GET /s/{token}/items/{item}/edit
func (s *Server) visitorOffice(w http.ResponseWriter, r *http.Request, c call) {
	o, ok := s.officeOpen(w, r, c)
	if !ok {
		return
	}
	l := text.Of(r)
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Language", l.Code())
	h.Set("Referrer-Policy", "strict-origin")
	if err := visitorOfficeTemplate.Execute(w, struct {
		Lang, Name, Editor, At, Token, Expires, Back, NeedsScript string
		Style                                                     template.CSS
		Script                                                    template.JS
	}{
		Lang: l.Code(), Name: c.item.Name, Editor: editorURL(o.editor, o.src, l.Code()), At: originOf(s.office.Outside), Token: o.token,
		Expires:     strconv.FormatInt(o.expires.UnixMilli(), 10),
		Back:        keepLang(r)(PublicPrefix + r.PathValue("token") + "/items/" + strconv.FormatInt(c.item.ID, 10)),
		NeedsScript: editorNeedsScript.In(l),
		Style:       visitorOfficeStyle, Script: visitorOfficeScript,
	}); err != nil {
		s.log.Info("a visitor's page was not sent whole", "error", err)
	}
}

const visitorOfficeStyle = `html,body{margin:0;height:100%;background:#fff}iframe{display:block;border:0;width:100%;height:100vh;height:100dvh}`

// visitorOfficeScript opens the editor, and listens to it: it says when the person closes it (UI_Close), and when the
// session has ended for good (Session_Closed, after office.SessionOver).
const visitorOfficeScript = `(function () {
"use strict";
var form = document.getElementById("open"), at = new URL(form.action).origin;
addEventListener("message", function (e) {
	if (e.origin !== at) return;
	var m = e.data;
	try { if (typeof m === "string") m = JSON.parse(m); } catch (x) {}
	var id = m && m.MessageId, why = m && m.Values && m.Values.Reason;
	if (id === "UI_Close") location.replace(form.getAttribute("data-back"));
	if (id === "Session_Closed" && why === "OwnerTermination") location.reload();
});
form.submit();
})();
`

// The frame has no address before the form is posted into it, so what it may use is given to the editor's by name.
var visitorOfficeTemplate = template.Must(template.New("visitorOffice").Parse(`<!doctype html>
<html lang="{{.Lang}}">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex, nofollow">
<title>{{.Name}}</title>
<style>{{.Style}}</style>
</head>
<body>
<iframe name="editor" title="{{.Name}}" allow="clipboard-read {{.At}}; clipboard-write {{.At}}; fullscreen {{.At}}"></iframe>
<form id="open" method="post" action="{{.Editor}}" target="editor" data-back="{{.Back}}" hidden>
<input type="hidden" name="access_token" value="{{.Token}}">
<input type="hidden" name="access_token_ttl" value="{{.Expires}}">
</form>
<noscript>{{.NeedsScript}}</noscript>
<script>{{.Script}}</script>
</body>
</html>
`))
