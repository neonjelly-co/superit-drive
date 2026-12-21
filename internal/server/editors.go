package server

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/neonjelly-co/superit-drive/internal/access"
	"github.com/neonjelly-co/superit-drive/internal/members"
	"github.com/neonjelly-co/superit-drive/internal/sessions"
)

// Editors: what opens a kind of file in the browser to work on it, such as Superit Office. (Files the browser shows by
// itself are opening.go's.) Each is one entry in Server.editors, made in a file of its own, with all that the rest of the
// Drive needs of it: its routes, which files it opens now, whether outsiders may use it, and how many of them at once.
// The interface has its own side of the list (web/src/editors.ts), and asks here which of them open what.
//
// An editor's page is for one file. A member's is at /<page>?place=…&item=…, a guest's at the same under the guests'
// prefix, and a visitor's at /s/{token}/items/{item}/<page>.
//
// A file open over a connection that stays (a WebSocket) is registered (enterSession), so that it ends when the access
// behind it does.

// An editor is one entry of the list.
type editor struct {
	// name is what the interface knows it by.
	name string
	// page is the last part of its page's address.
	page string
	// extensions are the files it opens now, by the extension of their names, in lower case and without the dot. None
	// while it is not available, which says nothing about other editors.
	extensions func() []string
	// outsiders is true when guests and visitors may use it, wherever DRIVE_OUTSIDE_EDITORS lets them. Until then its
	// routes for them are not there.
	outsiders bool
	// limits are how many sessions outsiders may have open in it at once.
	limits sessions.Limits
	// routes are its own, with the policy its page needs. They pass guard like all the others.
	routes []route
}

// takesOutsiders says whether guests and visitors may use the editor on this Drive.
func (s *Server) takesOutsiders(e editor) bool { return e.outsiders && s.outsideEditors }

// editorRoutes are the routes of every editor: for outsiders, only of those that take them.
func (s *Server) editorRoutes() []route {
	var out []route
	for _, e := range s.editors {
		for _, rt := range e.routes {
			if (rt.guest || rt.link != "" || rt.office != 0) && !s.takesOutsiders(e) {
				continue
			}
			out = append(out, rt)
		}
	}
	return out
}

// editorFor is the editor that opens a file called name now: for outsiders, one that takes them.
func (s *Server) editorFor(name string, outsider bool) (editor, bool) {
	ext := strings.TrimPrefix(strings.ToLower(pathExt(name)), ".")
	if ext == "" {
		return editor{}, false
	}
	for _, e := range s.editors {
		if (!outsider || s.takesOutsiders(e)) && slices.Contains(e.extensions(), ext) {
			return e, true
		}
	}
	return editor{}, false
}

// outsidersLimits are the limits of the editor called name, and none (nobody is let in) when it takes no outsiders.
func (s *Server) outsidersLimits(name string) sessions.Limits {
	for _, e := range s.editors {
		if e.name == name && s.takesOutsiders(e) {
			return e.limits
		}
	}
	return sessions.Limits{}
}

type editorJSON struct {
	Name       string   `json:"name"`
	Extensions []string `json:"extensions"`
}

// editorList says which editors are available to whoever asks, and which files each opens.
//
//	GET /api/editors
//	GET /s/guest/api/editors
//	200 {"editors": [{"name": "office", "extensions": ["docx", …]}]}
func (s *Server) editorList(w http.ResponseWriter, _ *http.Request, c call) {
	out := []editorJSON{}
	for _, e := range s.editors {
		if c.guest != nil && !s.takesOutsiders(e) {
			continue
		}
		if exts := e.extensions(); len(exts) > 0 {
			out = append(out, editorJSON{Name: e.name, Extensions: exts})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"editors": out})
}

// enterSession registers the file that the call c opened in the editor called name, over a connection that stays. lost
// is told when the person may do less than before (see sessions.Session.Lost, and what it asks of lost): View when they
// may still read the file, Nothing when the session must end. Call Leave on what it returns when the session has ended.
//
// It refuses with sessions.ErrGuestFull, ErrLinkFull or ErrFull when too many are open, and with sessions.ErrNoAccess
// when the access that guard saw is gone already.
//
// c is what guard gave the route, whose action is the one for opening the file: access.Download for a member,
// access.OpenAsGuest or access.OpenThroughLink. A route whose address does not name the file (a proxied editor's, say)
// makes c itself, with the person, the action, the place and the item it has decided on.
//
// The session is about the file where it is now: renamed or moved within its place it goes on, and in another place, as
// in the trash, it ends. A guest's also ends when they sign out.
func (s *Server) enterSession(r *http.Request, c call, name string, lost func(now sessions.May)) (*sessions.Entry, error) {
	return s.enterSessionOf(r.Context(), c, name, lost, func(ctx context.Context) (sessions.May, time.Time, error) {
		return s.mayNow(ctx, r, c)
	})
}

// enterSessionOf is enterSession for a session whose request does not say who is asking the way the Drive's own pages do:
// may is asked what they may do instead.
func (s *Server) enterSessionOf(ctx context.Context, c call, name string, lost func(now sessions.May),
	may func(context.Context) (sessions.May, time.Time, error)) (*sessions.Entry, error) {
	ses := sessions.Session{Editor: name, Lost: lost, Check: may}
	switch {
	case c.link != nil:
		ses.Link = c.link.ID
	case c.guest != nil:
		ses.Guest = c.guest.ID
	}
	return s.sessions.Enter(ctx, ses)
}

// mayNow is what whoever made the call c may do with its file now, decided again on everything read again, and when
// that may end by itself: the first end date to come among what was given on the way down to the file.
func (s *Server) mayNow(ctx context.Context, r *http.Request, c call) (sessions.May, time.Time, error) {
	// The request's own context ends with its handler, which may have handed the connection on.
	now, err := s.again(ctx, r.WithContext(ctx), c)
	if errors.Is(err, errNoLongerMay) || errors.Is(err, errSwitchedOffNow) {
		return sessions.Nothing, time.Time{}, nil
	}
	if err != nil {
		return sessions.Nothing, time.Time{}, err
	}
	if now.place.ID != c.place.ID {
		return sessions.Nothing, time.Time{}, nil // a link followed its file into another place; what is open did not
	}
	may, until := mayWith(now)
	return may, until, nil
}

// mayWith is what the call now, as it was just decided, lets its person do with the file, and when that may end by itself.
func mayWith(now call) (sessions.May, time.Time) {
	var until time.Time
	for _, g := range now.grants {
		if g.Ends.After(now.access.Now) && (until.IsZero() || g.Ends.Before(until)) {
			until = g.Ends
		}
	}
	if mayChange(now.person, now.access) {
		return sessions.Change, until
	}
	return sessions.View, until
}

// mayChange says whether the person may change the contents of the file at where: a member or a guest, each by their own
// action; a visitor never.
func mayChange(who access.Person, where *access.Place) bool {
	return access.Decide(who, access.Edit, where) || access.Decide(who, access.EditAsGuest, where)
}

// KeepSessions ends the sessions whose access is gone, until ctx ends. It hears of every change to who may reach what
// from the index, which counts them all whoever makes them (index.AccessChanges), and of members who leave or change
// from the member list.
func (s *Server) KeepSessions(ctx context.Context) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.sessions.Run(ctx)
	}()
	defer func() { <-done }()
	list := s.members.Current()
	counted := int64(-1)
	tick := time.NewTicker(members.PollInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.drive.Written():
			n, err := s.drive.AccessChanges(ctx)
			if err == nil && n == counted {
				continue // something else was written, such as a file added
			}
			counted = n
			s.sessions.Again()
		case <-tick.C:
			if l := s.members.Current(); l != list {
				list = l
				s.sessions.Again()
			}
		}
	}
}
