// Package sessions is the Drive's register of files open in an editor over a connection that stays: who has which file
// open, how many of them outsiders may have open at once, and how to end each one when the access behind it is gone.
//
// A request is decided on when it comes. A session goes on for hours after that, so whatever takes someone's access
// away must reach it too. The register does not know the ways that happens. It is told that something changed (Again),
// and asks for each open session what its person may do now (Session.Check, which the server answers through the access
// package, as for any request). So a new way to lose access needs nothing here.
//
// Besides, it asks when access ends by itself (an end date), and about every session once in Every, for what nothing
// tells it of (a file gone from the storage, a guest's sign-in that ran out).
//
// Limits are for outsiders: guests, and visitors with a public link. A member's session is registered to be ended, and
// never counted.
package sessions

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/neonjelly-co/superit-drive/internal/seldom"
)

// May is what a person may do with the file they have open.
type May int

const (
	// Nothing: access is gone, and the session must end.
	Nothing May = iota
	// View: they may read the file, and change nothing.
	View
	// Change: they may read it and change it.
	Change
)

const (
	// Every is how often every session is asked about when nothing changed.
	Every = time.Minute
	// retry is how soon a session is asked about again when asking failed.
	retry = time.Second
	// checkMost is how long asking about one session may take.
	checkMost = 10 * time.Second
)

// Limits are how many sessions outsiders may have open in one editor at once. An editor without any lets no outsider
// in.
type Limits struct {
	// Guest is how many one guest may have, and Link how many everyone who came with one link may have together.
	Guest, Link int
	// Outsiders is how many all guests and visitors may have together.
	Outsiders int
}

// Why an outsider's session was not let in.
var (
	// ErrGuestFull: the guest has as many open as one guest may.
	ErrGuestFull = errors.New("the guest has as many sessions open as one guest may")
	// ErrLinkFull: as many are open through the link as one link may have.
	ErrLinkFull = errors.New("as many sessions are open through the link as one link may have")
	// ErrFull: outsiders together have as many open in the editor as they may.
	ErrFull = errors.New("outsiders have as many sessions open in the editor as they may together")
	// ErrNoAccess: the person lost their access while the session was starting.
	ErrNoAccess = errors.New("the person may no longer open the file")
)

// A Session is one person's file open in an editor.
type Session struct {
	// Editor is the editor's name, whose limits count.
	Editor string
	// Guest and Link say who has it open: the guest's id, or the id of the link a visitor came with. A member's has
	// neither.
	Guest, Link int64
	// Check says what the person may do with the file now, with everything read again, and when that may end by itself
	// (zero: not at a time known now).
	Check func(context.Context) (may May, until time.Time, err error)
	// Lost is told what is left when the person may do less than before: View (only when they could change the file), or
	// Nothing, which is the last call. It never hears of more access: that takes a new session. It runs on a goroutine
	// of its own, one call at a time, with no lock held, so it may take as long as it likes and may call Leave. It can
	// come as soon as Enter lets the session in, so what it needs must be ready before Enter is called; and one call may
	// still be on its way when Leave returns.
	Lost func(now May)
}

// Register holds the open sessions. Use New.
type Register struct {
	limits func(editor string) Limits
	now    func() time.Time
	log    *slog.Logger
	failed *seldom.Line

	// wake tells Run to look again: at every session when all is set, otherwise at when the next one is due.
	wake chan struct{}

	mu   sync.Mutex
	all  bool
	open map[*Entry]struct{}
}

// New makes a register. limits are an editor's, and now is the clock that end dates are measured by.
func New(limits func(editor string) Limits, now func() time.Time, log *slog.Logger) *Register {
	return &Register{limits: limits, now: now, log: log, failed: seldom.Every(seldom.Each), wake: make(chan struct{}, 1),
		open: map[*Entry]struct{}{}}
}

// An Entry is a session in the register, until Leave.
type Entry struct {
	r *Register
	s Session

	// All below is held by r.mu. may only ever goes down; told is the last of it that the person's side knows.
	may, told May
	due       time.Time // when it must be asked about again; zero: with all the others
	entered   bool      // Enter has let it in: Lost may be called
	telling   bool      // a goroutine is calling Lost
	left      bool
}

// Enter registers a session, and says what the person may do as it starts (Entry.May). Call Leave when the session has
// ended, however it did. Until then it counts towards the limits, also after Lost was told Nothing: what it takes up is
// not free before it has ended.
//
// The session is in the register before the person's access is asked for, so no change between the two is missed.
func (r *Register) Enter(ctx context.Context, s Session) (*Entry, error) {
	e := &Entry{r: r, s: s, may: Change}
	r.mu.Lock()
	if err := r.full(s); err != nil {
		r.mu.Unlock()
		return nil, err
	}
	r.open[e] = struct{}{}
	r.mu.Unlock()

	may, until, err := s.Check(ctx)
	if err != nil {
		e.Leave()
		return nil, err
	}
	r.mu.Lock()
	e.may = min(e.may, may)
	if e.may == Nothing {
		r.mu.Unlock()
		e.Leave()
		return nil, ErrNoAccess
	}
	e.told, e.entered = e.may, true
	if e.due.IsZero() || (!until.IsZero() && until.Before(e.due)) {
		e.due = until
	}
	r.mu.Unlock()
	r.look()
	return e, nil
}

// Full is the reason that another session would not be let in now (ErrGuestFull, ErrLinkFull or ErrFull), or nil. It keeps
// no place: for saying so before the person's editor is opened, and Enter decides.
func (r *Register) Full(s Session) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.full(s)
}

// full says which limit another session would pass, if any. Call it with r.mu held.
func (r *Register) full(s Session) error {
	if s.Guest == 0 && s.Link == 0 {
		return nil
	}
	var guest, link, outsiders int
	for e := range r.open {
		if e.s.Editor != s.Editor || (e.s.Guest == 0 && e.s.Link == 0) {
			continue
		}
		outsiders++
		if s.Guest != 0 && e.s.Guest == s.Guest {
			guest++
		}
		if s.Link != 0 && e.s.Link == s.Link {
			link++
		}
	}
	most := r.limits(s.Editor)
	switch {
	case s.Guest != 0 && guest >= most.Guest:
		return ErrGuestFull
	case s.Link != 0 && link >= most.Link:
		return ErrLinkFull
	case outsiders >= most.Outsiders:
		return ErrFull
	}
	return nil
}

// May is what the person may do now, as far as the register knows.
func (e *Entry) May() May {
	e.r.mu.Lock()
	defer e.r.mu.Unlock()
	return e.may
}

// Leave takes the session out of the register. Once is enough, and more do nothing.
func (e *Entry) Leave() {
	e.r.mu.Lock()
	defer e.r.mu.Unlock()
	e.left = true
	delete(e.r.open, e)
}

// Again has every session asked about again, because someone's access may have changed. It never waits.
func (r *Register) Again() {
	r.mu.Lock()
	r.all = true
	r.mu.Unlock()
	r.look()
}

func (r *Register) look() {
	select {
	case r.wake <- struct{}{}:
	default: // Run looks again already
	}
}

// Run asks about the sessions, as Again and their end dates have it, until ctx ends.
func (r *Register) Run(ctx context.Context) {
	every := time.NewTicker(Every)
	defer every.Stop()
	for {
		for _, e := range r.takeDue() {
			r.ask(ctx, e)
		}
		next := time.NewTimer(r.untilNext())
		select {
		case <-ctx.Done():
			next.Stop()
			return
		case <-r.wake:
		case <-next.C:
		case <-every.C:
			r.mu.Lock()
			r.all = true
			r.mu.Unlock()
		}
		next.Stop()
	}
}

// takeDue is every session to ask about now: all of them after Again, otherwise those whose time has come.
func (r *Register) takeDue() []*Entry {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	var due []*Entry
	for e := range r.open {
		if e.may != Nothing && (r.all || (!e.due.IsZero() && !now.Before(e.due))) {
			due = append(due, e)
		}
	}
	r.all = false
	return due
}

// untilNext is how long until the next session is due by itself, and at most Every.
func (r *Register) untilNext() time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	now, wait := r.now(), Every
	for e := range r.open {
		if e.may != Nothing && !e.due.IsZero() {
			wait = min(wait, max(e.due.Sub(now), 0))
		}
	}
	return wait
}

// ask asks about one session, and tells its side when the person may do less than before.
func (r *Register) ask(ctx context.Context, e *Entry) {
	checking, cancel := context.WithTimeout(ctx, checkMost)
	may, until, err := e.s.Check(checking)
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		// Not known is not lost: the index was busy, say. It is asked again soon, and every save is decided by itself.
		r.failed.Log(r.log, slog.LevelError, "whether an open session may go on could not be read; it is tried again",
			"editor", e.s.Editor, "error", err)
		may, until = Change, r.now().Add(retry)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	e.may, e.due = min(e.may, may), until
	r.tell(e)
}

// tell has Lost called when the session's side does not know yet what is left, unless a call is under way: that one
// goes on with it. Call it with r.mu held.
func (r *Register) tell(e *Entry) {
	if e.telling || !e.entered || e.left || e.told == e.may {
		return
	}
	e.telling = true
	go func() {
		for {
			r.mu.Lock()
			if e.left || e.told == e.may {
				e.telling = false
				r.mu.Unlock()
				return
			}
			e.told = e.may
			now := e.told
			r.mu.Unlock()
			e.s.Lost(now)
		}
	}()
}
