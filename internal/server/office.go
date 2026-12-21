package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/neonjelly-co/superit-drive/internal/access"
	"github.com/neonjelly-co/superit-drive/internal/drive"
	"github.com/neonjelly-co/superit-drive/internal/index"
	"github.com/neonjelly-co/superit-drive/internal/office"
	"github.com/neonjelly-co/superit-drive/internal/sessions"
	"github.com/neonjelly-co/superit-drive/internal/text"
)

// officeMost is the most a save from the editor may be. A larger one is refused before any of it is read.
const officeMost = 512 << 20

// officeName is Superit Office's name in the list of editors.
const officeName = "office"

// officeEditor is Superit Office in the list of editors (editors.go). Guests and visitors use it at an address of its own
// (officeproxy.go), so it takes none of them without one: then the routes for them are not there, and a token of theirs is
// refused (officeTakesOutsiders).
// officeOutside are how many connections to the editor outsiders may have at once. A file open costs the editor about 35
// to 50 MB, and each further person on it 4 to 6 (measured on a server of 4 GB, with documents of up to 20 pages): twenty
// files, each open for one outsider, fit in what the editor is counted at, beside what members open.
var officeOutside = sessions.Limits{Guest: 5, Link: 15, Outsiders: 20}

func (s *Server) officeEditor() editor {
	return editor{
		name:       officeName,
		page:       "edit",
		extensions: s.officeExtensions,
		outsiders:  s.office != nil && s.office.Outside != nil,
		limits:     officeOutside,
		routes: append([]route{
			// The editor page. The place and the file are query values (`?place=&item=`), not parts of the path: the
			// interface's files are addressed relative to the page (`./assets/…`), and a path with more parts would send
			// the browser looking for them under /edit/. The file it opens is decided by the API, so the route names no
			// place.
			{pattern: "GET /edit", action: access.Enter, policy: s.officePolicy(), serve: s.serveInterface},
			{pattern: "GET /api/office", action: access.Enter, serve: s.officeStatus},
			{pattern: "POST /api/places/{place}/items/{item}/office", action: access.Download, place: "place", item: "item", serve: s.openInOffice},

			// The same for a guest, and a visitor's page, which has no interface to open the file with (officepages.go). A
			// guest's page starts a new file from the same blank ones as a member's, at an address it can reach.
			{pattern: "GET " + GuestPrefix + "/edit", action: access.SignInAsGuest, guest: true, policy: s.guestOfficePolicy(), serve: s.guestOfficePage},
			{pattern: "GET " + GuestPrefix + "/templates/{name}", action: access.EnterAsGuest, guest: true, serve: s.serveTemplate},
			{pattern: "POST " + GuestPrefix + "/api/places/{place}/items/{item}/office", action: access.OpenAsGuest, guest: true, place: "place", item: "item", serve: s.openInOffice},
			{pattern: "GET /s/{token}/items/{item}/edit", action: access.OpenThroughLink, link: "token", item: "item", policy: s.visitorOfficePolicy(), serve: s.visitorOffice},
		}, officeRoutes()...),
	}
}

// officePolicy is the editor page's policy: the members' policy, and Collabora may be framed and posted to. Without an
// office editor it is "", for the members' own.
func (s *Server) officePolicy() string {
	if s.office == nil || s.office.Public == nil {
		return ""
	}
	return officeHolderPolicy(originOf(s.office.Public))
}

// officeHolderPolicy is the policy of a page of the interface that holds the editor at origin.
func officeHolderPolicy(origin string) string {
	return "default-src 'self'; base-uri 'none'; form-action 'self' " + origin + "; frame-src " + origin +
		"; frame-ancestors 'none'; object-src 'none'"
}

// officeStatus says whether editing documents in the browser is available, and which extensions open. The interface
// asks for every editor at once (editorList); this one is for whoever runs the Drive, to see that Collabora was found.
//
//	GET /api/office
//	200 {"available": true, "extensions": ["docx", ...]}
func (s *Server) officeStatus(w http.ResponseWriter, r *http.Request, _ call) {
	exts := s.officeExtensions()
	writeJSON(w, http.StatusOK, map[string]any{"available": len(exts) > 0, "extensions": exts})
}

func (s *Server) officeExtensions() []string {
	if s.office == nil || s.office.Discovery == nil {
		return []string{}
	}
	got := s.office.Discovery.Current().Has()
	if got == nil {
		return []string{}
	}
	return got
}

// openInOffice gives the editor page what it posts into the editor: the address, a token for this person and this
// file, and whether they may change it.
//
//	POST /api/places/{place}/items/{item}/office
//	POST /s/guest/api/places/{place}/items/{item}/office
//	200 {"editorUrl", "accessToken", "accessTokenTtl", "canWrite"}
func (s *Server) openInOffice(w http.ResponseWriter, r *http.Request, c call) {
	o, ok := s.officeOpen(w, r, c)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"editorUrl":      editorURL(o.editor, o.src, text.Of(r).Code()),
		"accessToken":    o.token,
		"accessTokenTtl": o.expires.UnixMilli(),
		"canWrite":       o.canWrite,
		"name":           c.item.Name,
	})
}

// An officeOpening is a file opened in the editor by whoever asked, a member, a guest or a visitor: what the page that
// holds the editor needs.
type officeOpening struct {
	// editor is the editor's page for this kind of file, as its discovery document says: at the address members reach it
	// at, or for an outsider at theirs, with their ticket.
	editor string
	// src is the address the editor calls back for the file (WOPISrc). It is the same whoever opens the file: that is
	// what joins them in one session.
	src string
	// token is for this person and this file, until expires.
	token   string
	expires time.Time
	// canWrite is whether they may change the file now. It is for the page to say so: every call decides again.
	canWrite bool
}

// officeOpen opens the file of the call c, which guard let in to open it (access.Download for a member,
// access.OpenAsGuest or access.OpenThroughLink), and makes its token. A folder, or a kind of file the editor does not
// open, is refused; ok is false when the person was already answered.
//
// It counts as one use of the link, or of the guest's invitations. This is the one place that does: a token is made once
// for each page that opens the file, and the editor makes every later connection and call with that token, so connecting
// again counts nothing. An outsider who is one too many, or whose file is too large for them, is refused before.
func (s *Server) officeOpen(w http.ResponseWriter, r *http.Request, c call) (o officeOpening, ok bool) {
	if c.item == nil || c.item.Folder || s.office == nil || s.office.Public == nil || s.office.WOPI == nil {
		s.refuse(w, r, http.StatusNotFound, notHere)
		return officeOpening{}, false
	}
	ext := strings.TrimPrefix(strings.ToLower(pathExt(c.item.Name)), ".")
	if s.office.Discovery != nil {
		o.editor, ok = s.office.Discovery.Current().EditorURL(ext)
	}
	if !ok {
		s.notInOffice(w, r, c, http.StatusConflict, didNotOpen, noEditor)
		return officeOpening{}, false
	}
	if !s.officeHasRoom(w, r, c) {
		return officeOpening{}, false
	}
	now := time.Now()
	o.expires = now.Add(office.TokenLifetime)
	claims := office.Claims{Lang: text.Of(r), PlaceID: c.place.ID, ItemID: c.item.ID, Expires: o.expires}
	switch {
	case c.link != nil:
		claims.Kind, claims.ID, claims.Opening = office.Link, c.link.ID, office.NewOpening()
	case c.guest != nil:
		claims.Kind, claims.ID, claims.Opening = office.Guest, c.guest.ID, office.NewOpening()
	default:
		claims.Kind, claims.UserID = office.Member, c.member.UserID
	}
	var err error
	if o.token, err = office.Issue(s.officeKey, claims); err != nil {
		s.fail(w, r, err)
		return officeOpening{}, false
	}
	if claims.Kind != office.Member {
		ticket, err := office.Ticket(s.ticketKey, claims.Kind, claims.ID, now)
		if err == nil {
			o.editor, err = s.officeForOutsiders(o.editor, ticket)
		}
		if err != nil {
			s.fail(w, r, err)
			return officeOpening{}, false
		}
	}
	o.src, o.canWrite = wopiSrc(s.office.WOPI, c.place.ID, c.item.ID), mayChange(c.person, c.access)
	s.used(r, c)
	return o, true
}

// pathExt is the part of a name after its last dot, or "" when it has none. A name that starts with its only dot has
// none, as the Drive's own opening list decides it.
func pathExt(name string) string {
	i := strings.LastIndex(name, ".")
	if i <= 0 {
		return ""
	}
	return name[i:]
}

// editorURL is the editor page with the file, the language and the close button added to the discovery address.
func editorURL(urlsrc, src, lang string) string {
	sep := "?"
	switch {
	case strings.HasSuffix(urlsrc, "?"), strings.HasSuffix(urlsrc, "&"):
		sep = ""
	case strings.Contains(urlsrc, "?"):
		sep = "&"
	}
	return urlsrc + sep + "WOPISrc=" + url.QueryEscape(src) + "&lang=" + url.QueryEscape(lang) + "&closebutton=1"
}

// wopiSrc is the address the editor calls back for one file.
func wopiSrc(base *url.URL, place, item int64) string {
	u := *base
	u.Path = strings.TrimRight(u.Path, "/") + fmt.Sprintf("/wopi/files/%d-%d", place, item)
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

// A wopiAsk is what a call of the editor asks to do, as each kind of person's own action. A visitor has none that
// changes a file, so none is written here, and access refuses an action that is not one.
type wopiAsk struct{ member, guest, link access.Action }

var (
	wopiRead     = wopiAsk{member: access.Download, guest: access.OpenAsGuest, link: access.OpenThroughLink}
	wopiSave     = wopiAsk{member: access.Edit, guest: access.EditAsGuest}
	wopiRenaming = wopiAsk{member: access.Rename, guest: access.RenameAsGuest}
)

// of is the action for whoever makes the call c.
func (a wopiAsk) of(c call) access.Action {
	switch {
	case c.link != nil:
		return a.link
	case c.guest != nil:
		return a.guest
	}
	return a.member
}

// A wopiOpened file is one the editor asked for, after the token, the person and the access were checked again.
type wopiOpened struct {
	call
	// lang is the language to answer the person in, and opening what their token says of this opening (office.Claims).
	lang    text.Lang
	opening string
	// again decides once more, on everything read again: for a call that waited, or took a while, since.
	again func(context.Context) (call, error)
}

// wopiOpen checks the token and the access, and answers the editor when either fails. ok is false when it did.
func (s *Server) wopiOpen(w http.ResponseWriter, r *http.Request, ask wopiAsk) (wopiOpened, bool) {
	claims, err := office.Check(s.officeKey, r.URL.Query().Get("access_token"), time.Now())
	placeID, itemID, idOK := wopiFileID(r.PathValue("file"))
	if err != nil || !idOK || claims.PlaceID != placeID || claims.ItemID != itemID {
		w.WriteHeader(http.StatusUnauthorized)
		return wopiOpened{}, false
	}
	o := wopiOpened{lang: claims.Lang, opening: claims.Opening, again: func(ctx context.Context) (call, error) { return s.wopiDecide(ctx, claims, ask) }}
	if o.call, err = o.again(r.Context()); err != nil {
		s.wopiFail(w, r, err)
		return wopiOpened{}, false
	}
	return o, true
}

// wopiDecide decides on what the editor asks for the person and the file of a token, with everything read now: the
// member as the member list has them, the guest or the public link by their id, the file where it is, and what is given
// on the way down to it. The token says who they are and nothing of what they may do.
func (s *Server) wopiDecide(ctx context.Context, claims office.Claims, ask wopiAsk) (call, error) {
	var c call
	list := s.members.Current()
	if claims.Kind != office.Member && !s.officeTakesOutsiders() {
		return call{}, errNoLongerMay
	}
	switch claims.Kind {
	case office.Member:
		m, ok := list.Lookup(claims.UserID)
		if !ok {
			return call{}, errNoLongerMay
		}
		c.member, c.person = m, personOf(m)
	case office.Guest:
		g, err := s.drive.GuestByID(ctx, claims.ID)
		if errors.Is(err, index.ErrNoGuest) {
			return call{}, errNoLongerMay
		}
		if err != nil {
			return call{}, err
		}
		if _, member := list.ByEmail(g.Address); member {
			return call{}, errNoLongerMay // they joined the project, and open files as a member (guestSession)
		}
		c.guest, c.person = &g, access.Person{Guest: &access.Guest{ID: g.ID}}
	case office.Link:
		l, err := s.drive.LinkByID(ctx, claims.ID)
		if errors.Is(err, index.ErrNoLink) {
			return call{}, errNoLongerMay
		}
		if err != nil {
			return call{}, err
		}
		c.link, c.person = &l, visitorOf(l, list)
	default:
		return call{}, errNoLongerMay
	}
	p, err := s.drive.Place(ctx, claims.PlaceID)
	if err != nil {
		return call{}, err
	}
	it, err := s.drive.Item(ctx, p, claims.ItemID)
	if err != nil {
		return call{}, err
	}
	if it.Folder {
		return call{}, drive.ErrNotAFile
	}
	c.place, c.item, c.action = &p, &it, ask.of(c)
	path := idsOf(pathTo(it))
	if c.grants, err = s.drive.GrantsOn(ctx, p, path); err != nil {
		return call{}, err
	}
	c.access = s.accessPlace(p, path, c.grants)
	if !access.Decide(c.person, c.action, c.access) {
		return call{}, errNoLongerMay
	}
	return c, nil
}

// officeTakesOutsiders says whether guests and visitors may use Superit Office on this Drive. A token made while they
// could does nothing once they cannot.
func (s *Server) officeTakesOutsiders() bool {
	return slices.ContainsFunc(s.editors, func(e editor) bool { return e.name == officeName && s.takesOutsiders(e) })
}

// editorName is who the call is for, as the editor shows them to everyone who has the file open (shownName), and the id
// that tells them from one another there. The editor tells the ids of all to all of them, so it is a made-up one
// (office.PersonID), a member's too. Whoever came with a link is someone else each time they open a file.
func (s *Server) editorName(o wopiOpened) (id, name string) {
	name = s.shownName(o.call, o.opening, o.lang)
	switch {
	case o.link != nil:
		return office.PersonID(s.personKey, office.Link, strconv.FormatInt(o.link.ID, 10)+"|"+o.opening), name
	case o.guest != nil:
		return office.PersonID(s.personKey, office.Guest, strconv.FormatInt(o.guest.ID, 10)), name
	}
	return office.PersonID(s.personKey, office.Member, o.member.UserID), name
}

func wopiFileID(id string) (place, item int64, ok bool) {
	placeText, itemText, found := strings.Cut(id, "-")
	if !found {
		return 0, 0, false
	}
	var err1, err2 error
	place, err1 = strconv.ParseInt(placeText, 10, 64)
	item, err2 = strconv.ParseInt(itemText, 10, 64)
	return place, item, err1 == nil && err2 == nil && place > 0 && item > 0
}

// wopiFail answers a WOPI call that failed. A file that is missing, or that the person may not do this with, is 404, with
// no detail; anything else is 500, also with none.
func (s *Server) wopiFail(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, errNoLongerMay) || errors.Is(err, index.ErrNoPlace) || errors.Is(err, index.ErrNoItem) || errors.Is(err, drive.ErrGone) || errors.Is(err, drive.ErrNotAFile) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if errors.Is(err, context.Canceled) && r.Context().Err() != nil {
		return
	}
	s.log.Error("an office request failed", "error", err)
	w.WriteHeader(http.StatusInternalServerError)
}

func (s *Server) wopiCheckFileInfo(w http.ResponseWriter, r *http.Request) {
	opened, ok := s.wopiOpen(w, r, wopiRead)
	if !ok {
		return
	}
	owner := "project"
	if opened.place.Kind == index.MyFiles && opened.link == nil && opened.guest == nil {
		owner = office.PersonID(s.personKey, office.Member, opened.place.Owner)
	}
	id, name := s.editorName(opened)
	writeJSON(w, http.StatusOK, map[string]any{
		"BaseFileName":            opened.item.Name,
		"Size":                    opened.item.Size,
		"OwnerId":                 owner,
		"UserId":                  id,
		"UserFriendlyName":        name,
		"UserCanWrite":            mayChange(opened.person, opened.access),
		"UserCanNotWriteRelative": true,
		"SupportsRename":          true,
		"UserCanRename":           access.Decide(opened.person, wopiRenaming.of(opened.call), opened.access),
		"SupportsUpdate":          true,
		"SupportsLocks":           false,
		"LastModifiedTime":        opened.item.Changed.UTC().Format(time.RFC3339),
		"PostMessageOrigin":       s.origin,
		"HidePrintOption":         false,
		"DisableExport":           false,
		"EnableOwnerTermination":  false,
	})
}

func (s *Server) wopiGetFile(w http.ResponseWriter, r *http.Request) {
	opened, ok := s.wopiOpen(w, r, wopiRead)
	if !ok {
		return
	}
	release, err := s.slots.Wait(r.Context(), classOf(opened.call), turnWait)
	if err != nil {
		if r.Context().Err() == nil {
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		return
	}
	defer release()
	now, err := opened.again(r.Context()) // it may have waited (again.go)
	if err != nil {
		s.wopiFail(w, r, err)
		return
	}
	f, err := s.drive.Download(r.Context(), *now.place, *now.item, nil, "")
	if err != nil {
		s.wopiFail(w, r, err)
		return
	}
	defer f.Body.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	if f.Length >= 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(f.Length, 10))
	}
	_, _ = io.Copy(w, f.Body)
}

func (s *Server) wopiPutFile(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-WOPI-Override") != "PUT" {
		w.WriteHeader(http.StatusNotImplemented)
		return
	}
	opened, ok := s.wopiOpen(w, r, wopiSave)
	if !ok {
		return
	}
	size := r.ContentLength
	if size < 0 || size > officeMost {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return
	}
	unchanged, _ := parseOfficeTime(r.Header.Get("X-COOL-WOPI-Timestamp"))
	saved, err := s.drive.Save(r.Context(), *opened.place, *opened.item, r.Body, size, unchanged, opened.by(),
		func(ctx context.Context) (index.Place, index.Item, error) {
			now, err := opened.again(ctx)
			if err != nil {
				return index.Place{}, index.Item{}, err
			}
			return *now.place, *now.item, nil
		})
	if errors.Is(err, drive.ErrChanged) {
		writeJSON(w, http.StatusConflict, map[string]any{"COOLStatusCode": 1010})
		return
	}
	if errors.Is(err, drive.ErrFull) {
		w.WriteHeader(http.StatusInsufficientStorage)
		return
	}
	if err != nil {
		s.wopiFail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"LastModifiedTime": saved.Changed.UTC().Format(time.RFC3339)})
}

// wopiRename gives the file a new name in its folder, as the editor's title bar asks: whoever may rename it in the
// Drive may rename it here, and no one else. The name comes in UTF-7 (X-WOPI-RequestedName); the file keeps its own
// extension whether the name carries it or not. The body the editor sends along is the document, already saved, and
// is not read. A name the Drive refuses is answered 428 with the reason as "Message", which is what the editor shows
// (it does not read X-WOPI-InvalidFileNameError).
//
//	POST /wopi/files/{file}   X-WOPI-Override: RENAME_FILE   X-WOPI-RequestedName: Q3 budget
//	200 {"Name": "Q3 budget", "Url": "<the file's WOPI address>"}
func (s *Server) wopiRename(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-WOPI-Override") != "RENAME_FILE" {
		w.WriteHeader(http.StatusNotImplemented)
		return
	}
	opened, ok := s.wopiOpen(w, r, wopiRenaming)
	if !ok {
		return
	}
	requested, err := office.DecodeUTF7(r.Header.Get("X-WOPI-RequestedName"))
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	name := keepExtension(requested, opened.item.Name)
	it, err := s.drive.Rename(r.Context(), *opened.place, *opened.item, name, opened.by())
	var bad *drive.BadName
	var taken *drive.Taken
	lang := opened.lang
	switch {
	case errors.As(err, &bad):
		writeJSON(w, http.StatusPreconditionRequired, map[string]any{"Message": bad.Why.In(lang)})
		return
	case errors.As(err, &taken):
		writeJSON(w, http.StatusPreconditionRequired, map[string]any{"Message": takenThere.In(lang, taken.Name)})
		return
	case errors.Is(err, drive.ErrBusy):
		writeJSON(w, http.StatusPreconditionRequired, map[string]any{"Message": beingChangedInside.In(lang, opened.item.Name)})
		return
	case err != nil:
		s.wopiFail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"Name": strings.TrimSuffix(it.Name, pathExt(it.Name)),
		"Url":  wopiSrc(s.office.WOPI, opened.place.ID, it.ID),
	})
}

// keepExtension is the name the editor asked for with the file's own extension: one the person typed is taken off
// first when it is that same extension, in any case, so "Q3 budget" and "Q3 budget.xlsx" both make "Q3 budget.xlsx".
// Another extension typed stays part of the name. Spaces around the name are dropped; an empty name stays empty, for
// the Drive to refuse.
func keepExtension(requested, current string) string {
	ext := pathExt(current)
	base := strings.TrimSpace(requested)
	if ext != "" && strings.EqualFold(pathExt(base), ext) {
		base = strings.TrimSpace(base[:len(base)-len(ext)])
	}
	if base == "" {
		return ""
	}
	return base + ext
}

func parseOfficeTime(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, http.TimeFormat} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}
