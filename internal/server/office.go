package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/neonjelly-co/superit-drive/internal/access"
	"github.com/neonjelly-co/superit-drive/internal/drive"
	"github.com/neonjelly-co/superit-drive/internal/index"
	"github.com/neonjelly-co/superit-drive/internal/members"
	"github.com/neonjelly-co/superit-drive/internal/office"
	"github.com/neonjelly-co/superit-drive/internal/text"
	"github.com/neonjelly-co/superit-drive/internal/transfers"
)

// officeMost is the most a save from the editor may be. A larger one is refused before any of it is read.
const officeMost = 512 << 20

// officeStatus says whether editing in the browser is available, and which extensions open.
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

// openInOffice gives the editor page what it posts into the editor: the address, a token for this member and this
// file, and whether they may change it. A folder, or a kind of file the editor does not open, is refused.
//
//	POST /api/places/{place}/items/{item}/office
//	200 {"editorUrl", "accessToken", "accessTokenTtl", "canWrite"}
func (s *Server) openInOffice(w http.ResponseWriter, r *http.Request, c call) {
	if c.item == nil || c.item.Folder || s.office == nil || s.office.Public == nil || s.office.WOPI == nil {
		s.refuse(w, r, http.StatusNotFound, notHere)
		return
	}
	ext := strings.TrimPrefix(strings.ToLower(pathExt(c.item.Name)), ".")
	urlsrc, ok := "", false
	if s.office.Discovery != nil {
		urlsrc, ok = s.office.Discovery.Current().EditorURL(ext)
	}
	if !ok {
		s.refuse(w, r, http.StatusConflict, noEditor)
		return
	}
	expires := time.Now().Add(office.TokenLifetime)
	token, err := office.Issue(s.officeKey, c.member.UserID, c.place.ID, c.item.ID, expires)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"editorUrl":      editorURL(urlsrc, wopiSrc(s.office.WOPI, c.place.ID, c.item.ID), text.Of(r).Code()),
		"accessToken":    token,
		"accessTokenTtl": expires.UnixMilli(),
		"canWrite":       access.Decide(c.person, access.Edit, c.access),
		"name":           c.item.Name,
	})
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

// A wopiOpened file is one the editor asked for, after the token, the member and the access were checked again.
type wopiOpened struct {
	member members.Member
	person access.Person
	place  index.Place
	item   index.Item
	access *access.Place
}

// wopiOpen checks the token and the access, and answers the editor when either fails. ok is false when it did.
func (s *Server) wopiOpen(w http.ResponseWriter, r *http.Request, action access.Action) (wopiOpened, bool) {
	claims, err := office.Check(s.officeKey, r.URL.Query().Get("access_token"), time.Now())
	placeID, itemID, idOK := wopiFileID(r.PathValue("file"))
	if err != nil || !idOK || claims.PlaceID != placeID || claims.ItemID != itemID {
		w.WriteHeader(http.StatusUnauthorized)
		return wopiOpened{}, false
	}
	member, ok := s.members.Current().Lookup(claims.UserID)
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return wopiOpened{}, false
	}
	p, err := s.drive.Place(r.Context(), placeID)
	if err != nil {
		s.wopiFail(w, r, err)
		return wopiOpened{}, false
	}
	it, err := s.drive.Item(r.Context(), p, itemID)
	if err != nil {
		s.wopiFail(w, r, err)
		return wopiOpened{}, false
	}
	where, err := s.accessAt(r.Context(), p, idsOf(pathTo(it)))
	if err != nil {
		s.wopiFail(w, r, err)
		return wopiOpened{}, false
	}
	person := personOf(member)
	if !access.Decide(person, action, where) {
		w.WriteHeader(http.StatusNotFound)
		return wopiOpened{}, false
	}
	return wopiOpened{member: member, person: person, place: p, item: it, access: where}, true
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

// wopiFail answers a WOPI call that failed. A missing file is 404, with no detail; anything else is 500, also with none.
func (s *Server) wopiFail(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, index.ErrNoPlace) || errors.Is(err, index.ErrNoItem) || errors.Is(err, drive.ErrGone) || errors.Is(err, drive.ErrNotAFile) {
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
	opened, ok := s.wopiOpen(w, r, access.Download)
	if !ok {
		return
	}
	owner := "project"
	if opened.place.Kind == index.MyFiles {
		owner = opened.place.Owner
	}
	name := opened.member.DisplayName
	if name == "" {
		name = opened.member.Email
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"BaseFileName":            opened.item.Name,
		"Size":                    opened.item.Size,
		"OwnerId":                 owner,
		"UserId":                  opened.member.UserID,
		"UserFriendlyName":        name,
		"UserCanWrite":            access.Decide(opened.person, access.Edit, opened.access),
		"UserCanNotWriteRelative": true,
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
	opened, ok := s.wopiOpen(w, r, access.Download)
	if !ok {
		return
	}
	release, err := s.slots.Wait(r.Context(), transfers.Members, turnWait)
	if err != nil {
		if r.Context().Err() == nil {
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		return
	}
	defer release()
	f, err := s.drive.Download(r.Context(), opened.place, opened.item, nil, "")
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
	opened, ok := s.wopiOpen(w, r, access.Edit)
	if !ok {
		return
	}
	size := r.ContentLength
	if size < 0 || size > officeMost {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return
	}
	unchanged, _ := parseOfficeTime(r.Header.Get("X-COOL-WOPI-Timestamp"))
	member := opened.member
	saved, err := s.drive.Save(r.Context(), opened.place, opened.item, r.Body, size, unchanged, drive.By{Member: member.UserID},
		func(ctx context.Context) (index.Place, index.Item, error) {
			p, err := s.drive.Place(ctx, opened.place.ID)
			if err != nil {
				return index.Place{}, index.Item{}, err
			}
			it, err := s.drive.Item(ctx, p, opened.item.ID)
			if err != nil {
				return index.Place{}, index.Item{}, err
			}
			where, err := s.accessAt(ctx, p, idsOf(pathTo(it)))
			if err != nil {
				return index.Place{}, index.Item{}, err
			}
			if !access.Decide(personOf(member), access.Edit, where) {
				return index.Place{}, index.Item{}, index.ErrNoItem
			}
			return p, it, nil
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

func parseOfficeTime(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, http.TimeFormat} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}
