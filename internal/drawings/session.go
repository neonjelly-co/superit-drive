package drawings

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/neonjelly-co/superit-drive/internal/sessions"
)

// Conn is a person's connection, over which whole messages go each way (a WebSocket).
type Conn interface {
	// Read waits for the next message. It must be read to its end before the next.
	Read(ctx context.Context) (binary bool, message io.Reader, err error)
	// Write sends a message, that write writes. Only one is sent at a time.
	Write(ctx context.Context, binary bool, write func(io.Writer) error) error
	// Ping waits for the other side to answer.
	Ping(ctx context.Context) error
	// Close ends the connection, and says why. It may be called again, and while something reads or is written.
	Close(why Reason)
}

const (
	// pingEvery is how often a connection is tried, so that nothing on the way takes it for a dead one, and one that is
	// dead is found out.
	pingEvery = 30 * time.Second
	// takeMost is how long a browser may take over one message, an image or an answer to a ping: an image of the
	// longest over a slow line.
	takeMost = 2 * time.Minute

	// A connection may send bytesRate bytes and messagesRate messages a second for long, and burstFor seconds' worth at
	// once. Past that it is not read any further until it is within them again, so whoever draws fast is never cut off.
	bytesRate    = 1 << 20
	messagesRate = 200
	burstFor     = 10 * time.Second

	// maxUntaken is how many answers wait for a browser that does not take them, before it is disconnected.
	maxUntaken = 10_000
)

// A Session is one person at one drawing. Make it with Rooms.Session, then Run it. Lost may be called at any time.
type Session struct {
	rooms  *Rooms
	person Person
	conn   Conn
	room   *room // set before anything else reads it: when they have joined

	// wake has the writer look at what there is to send. left is closed when the session is to end.
	wake chan struct{}
	left chan struct{}

	// Who they are to the others in the room, where they point and what they have selected. The room's lock guards these.
	number, who int64 // of this session, and of the person, who may have several
	at          *pointer
	selected    []string
	// quiet is set for an outsider who may only watch: the others see that they are there, and no more. It costs the
	// Drive a message to everybody each time somebody moves, for nothing that anybody needs.
	quiet bool
	// follows is whom this one follows: never somebody who follows it, not by way of others either. view is what part of
	// the drawing this one shows, as long as it is followed.
	follows  *Session
	followed bool
	view     *view

	mu sync.Mutex // the last one: nothing else is locked with it held
	// may is what the person may do now. It only ever goes down.
	may sessions.May
	// over is why the session is at its end, or "".
	over Reason

	// What there is to send. Of the drawing only names are kept: when the connection takes more, the elements go out as
	// they are then. So a slow one costs nothing, and gets less.
	toOpen     bool            // the whole drawing
	toElements map[string]bool // elements changed since
	toSettings bool
	toImages   []string        // images asked for that are here
	wants      map[string]bool // and that are not
	toMay      bool
	toName     bool
	toTaken    *int64
	toRefused  []refusal
	toAnswers  []string // for each image they sent, why it was not taken, or ""
	toSaved    *[2]string
	saidSaved  [2]string // what they were told last
	toLack     []string  // images that the Drive asks them for
	toPeople   bool
	toPointers map[*Session]bool // who pointed elsewhere; true: and has something else selected
	toFollowed bool              // whether anybody follows them
	toView     bool              // what the one they follow shows
	// toUnfollowed is whom the Drive had them stop following, or 0.
	toUnfollowed int64
	// toQuiet is set when they may only watch from now on, until the room knows.
	toQuiet bool

	// behindOn, behindPointing and behindViewing are set from when changes, pointers or a view were sent until the browser
	// says that it has them. No more go out until then: on a slow line they would only lie in the buffers on the way, each older than the
	// last, and everything else behind them.
	behindOn, behindPointing, behindViewing bool
}

// Session prepares a person's session over conn. Until Run says otherwise they may change the drawing.
func (rs *Rooms) Session(person Person, conn Conn) *Session {
	return &Session{rooms: rs, person: person, conn: conn, may: sessions.Change, wake: make(chan struct{}, 1), left: make(chan struct{}),
		toElements: map[string]bool{}, wants: map[string]bool{}, toPointers: map[*Session]bool{}}
}

// Lost tells the session that the person may do less than before (sessions.Session.Lost): with View they go on
// watching, and nothing they send counts from now on; with Nothing the session ends.
func (s *Session) Lost(now sessions.May) {
	s.mu.Lock()
	if now < s.may {
		s.may, s.toMay, s.toQuiet = now, true, s.person.Outsider
	}
	s.mu.Unlock()
	if now == sessions.Nothing {
		s.end(NoAccess)
	}
	s.send()
}

// Gone tells the session that the file is in the trash, or nowhere: it ends.
func (s *Session) Gone() { s.end(Gone) }

// Run opens the drawing key for the person, and returns when they have left, or were disconnected. may is what they may
// do with it as it starts. ctx is the connection's.
func (s *Session) Run(ctx context.Context, key Key, may sessions.May) {
	s.mu.Lock()
	s.may = min(s.may, may)
	s.mu.Unlock()
	r, why := s.rooms.enter(key, s.person)
	if why != "" {
		s.say(ctx, why)
		s.conn.Close(why)
		return
	}
	why = s.in(ctx, r, key)
	r.leave(s) // before the connection is closed, which takes the other side: a save need not wait for that
	s.conn.Close(why)
}

// in is a session from the time it has a place in the room r until it gives it back. It returns why it ended, or ""
// when the person left.
func (s *Session) in(ctx context.Context, r *room, key Key) (why Reason) {
	select {
	case <-r.ready:
	case <-s.left:
	case <-ctx.Done():
	}
	s.mu.Lock()
	why = s.over
	s.mu.Unlock()
	if ctx.Err() != nil {
		return why
	}
	if why == "" {
		s.room = r
		why = r.join(s)
	}
	if why != "" {
		s.say(ctx, why)
		return why
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	written, pinged := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(written)
		defer cancel()
		if s.rooms.guarded("sending", key, func() { s.write(ctx) }) != nil {
			r.end(Broken)
		}
	}()
	go func() {
		defer close(pinged)
		defer cancel()
		s.ping(ctx)
	}()
	if s.rooms.guarded("receiving", key, func() { s.read(ctx) }) != nil {
		r.end(Broken)
		<-written // it tells them
	}
	select {
	case <-s.left:
		<-written // the last message goes out first
	default:
	}
	cancel()
	<-written
	<-pinged
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.over
}

// say tells a person who is not let in why.
func (s *Session) say(ctx context.Context, why Reason) {
	ctx, cancel := context.WithTimeout(ctx, takeMost)
	defer cancel()
	_ = s.conn.Write(ctx, false, closed(why, nil).write)
}

func closed(why Reason, copy *beside) *outgoing {
	m := map[string]any{"type": "closed", "why": why}
	if why == Replaced && copy != nil {
		if copy.name != "" {
			m["copy"] = copy.name
		} else if copy.why != "" {
			m["copyWhy"] = copy.why
		}
	}
	out := small(m)
	out.last = why
	return out
}

func (s *Session) mayChange() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.may == sessions.Change && s.over == ""
}

// onlyWatches says whether this is an outsider who may not change the drawing. Call it with mu held.
func (s *Session) onlyWatches() bool { return s.person.Outsider && s.may != sessions.Change }

// end has the session told why it ends, and ended.
func (s *Session) end(why Reason) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.over == "" {
		s.over = why
		close(s.left)
	}
	s.send()
}

// send has the writer look.
func (s *Session) send() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// joined, saved, taken, behind, changed, arrived and answered note what there is to send. The room calls them with its
// lock held: they never wait.

func (s *Session) joined() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.toOpen = true
	s.send()
}

func (s *Session) renamed() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.toName = true
	s.send()
}

func (s *Session) saved(state, why string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// "saved" after a "waiting" that never went out is told all the same: it is of more than the last one.
	if now := [2]string{state, why}; now != s.saidSaved || s.toSaved != nil {
		s.toSaved = &now
		s.send()
	}
}

func (s *Session) taken(n int64, refused []refusal) {
	s.mu.Lock()
	s.toTaken = &n
	s.toRefused = append(s.toRefused, refused...)
	s.untaken()
	s.mu.Unlock()
	s.send()
}

// untaken ends the session of a browser that takes no answers. Call it with mu held.
func (s *Session) untaken() {
	if len(s.toRefused)+len(s.toAnswers) > maxUntaken && s.over == "" {
		s.over = BadMessage
		close(s.left)
	}
}

func (s *Session) behind(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.toElements[id] = true
	s.send()
}

func (s *Session) changed(ids []string, settings bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.toOpen { // the whole drawing has them
		for _, id := range ids {
			s.toElements[id] = true
		}
		s.toSettings = s.toSettings || settings
	}
	s.send()
}

// untold says whether the person is still to be told of a change to an element.
func (s *Session) untold(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.toElements[id]
}

func (s *Session) lacks(image string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.toLack) < maxWants && !slices.Contains(s.toLack, image) {
		s.toLack = append(s.toLack, image)
	}
	s.send()
}

func (s *Session) peopleChanged() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.toPeople = true
	s.send()
}

func (s *Session) pointed(who *Session, selected bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.toPointers[who] = s.toPointers[who] || selected
	s.send()
}

func (s *Session) followedChanged() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.toFollowed = true
	s.send()
}

func (s *Session) viewed() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.toView = true
	s.send()
}

func (s *Session) unfollowed(whom int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.toUnfollowed = whom
	s.send()
}

// got notes that the browser has the last message of a type that waits for it.
func (s *Session) got(what string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch what {
	case "change":
		s.behindOn = false
	case "pointers":
		s.behindPointing = false
	case "view":
		s.behindViewing = false
	}
	s.send()
}

func (s *Session) arrived(image string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.wants[image] {
		delete(s.wants, image)
		s.toImages = append(s.toImages, image)
		s.send()
	}
}

func (s *Session) answered(why string) {
	s.mu.Lock()
	s.toAnswers = append(s.toAnswers, why)
	s.untaken()
	s.mu.Unlock()
	s.send()
}

// want notes the images a browser asks for.
func (s *Session) want(ids []string) {
	s.room.mu.Lock()
	defer s.room.mu.Unlock()
	if s.room.d == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range ids {
		if s.room.d.images[id] != nil {
			if len(s.toImages) < maxWants {
				s.toImages = append(s.toImages, id)
			}
		} else if len(s.wants) < maxWants && len(id) <= maxID {
			s.wants[id] = true
		}
	}
	s.send()
}

// next is the next message to send, or nil when there is none. The end of the session goes before anything else:
// whoever may not see the drawing any more gets nothing more of it.
func (s *Session) next() *outgoing {
	r := s.room
	r.mu.Lock()
	defer r.mu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.over != "":
		if s.person.Visitor {
			return closed(s.over, nil)
		}
		return closed(s.over, r.beside)
	case r.d == nil:
		return closed(Restarting, nil)
	case s.toOpen:
		s.toOpen, s.toMay, s.behindOn = false, false, true
		for other := range r.members {
			if other != s && (other.at != nil || len(other.selected) > 0) {
				s.toPointers[other] = true
			}
		}
		elements := make([]*element, 0, len(r.d.elements))
		for _, e := range r.d.elements {
			elements = append(elements, e)
		}
		inOrder(elements)
		images := make([]string, 0, len(r.d.images))
		for id := range r.d.images {
			images = append(images, id)
		}
		state, why := r.state()
		s.toSaved = &[2]string{state, why}
		return writeElements(map[string]any{"type": "open", "may": s.mayName(), "name": r.name, "line": r.line, "images": images,
			"limits": map[string]int64{"message": int64(s.rooms.lim.Message), "image": s.rooms.lim.Image}}, elements, append([]field(nil), r.d.settings...))
	case s.toMay:
		s.toMay = false
		return small(map[string]any{"type": "may", "may": s.mayName()})
	case s.toName:
		s.toName = false
		return small(map[string]any{"type": "name", "name": r.name})
	case s.toTaken != nil:
		out := small(map[string]any{"type": "taken", "n": *s.toTaken, "refused": append([]refusal{}, s.toRefused...)})
		s.toTaken, s.toRefused = nil, nil
		return out
	case len(s.toAnswers) > 0:
		out := small(map[string]any{"type": "image", "why": s.toAnswers[0]})
		s.toAnswers = s.toAnswers[1:]
		return out
	case len(s.toLack) > 0:
		out := small(map[string]any{"type": "want", "images": s.toLack})
		s.toLack = nil
		return out
	case s.toPeople:
		s.toPeople = false
		return small(map[string]any{"type": "people", "you": s.number, "people": r.people(s.person.Lang)})
	case s.toFollowed:
		s.toFollowed = false
		return small(map[string]any{"type": "followed", "yes": s.followed})
	case s.toUnfollowed != 0:
		out := small(map[string]any{"type": "unfollowed", "id": s.toUnfollowed})
		s.toUnfollowed = 0
		return out
	case !s.behindOn && (len(s.toElements) > 0 || s.toSettings):
		s.behindOn = true
		elements := make([]*element, 0, len(s.toElements))
		for id := range s.toElements {
			if e := r.d.elements[id]; e != nil {
				elements = append(elements, e)
			}
		}
		s.toElements = map[string]bool{} // not cleared: it would keep the room it took once
		inOrder(elements)
		var settings []field
		if s.toSettings {
			settings = append(settings, r.d.settings...)
		}
		s.toSettings = false
		return writeElements(map[string]any{"type": "change"}, elements, settings)
	case s.toSaved != nil:
		out := small(map[string]any{"type": "save", "state": s.toSaved[0], "why": s.toSaved[1]})
		s.saidSaved, s.toSaved = *s.toSaved, nil
		return out
	case !s.behindViewing && s.toView && s.follows != nil && s.follows.view != nil:
		s.toView, s.behindViewing = false, true
		return small(viewOut{"view", s.follows.number, s.follows.view})
	case !s.behindPointing && len(s.toPointers) > 0:
		out := []pointerOut{}
		for other, selected := range s.toPointers {
			if _, there := r.members[other]; there {
				p := pointerOut{ID: other.number, pointer: other.at}
				if selected { // the slice is never written to again, only replaced
					ids := other.selected
					p.Selected = &ids
				}
				out = append(out, p)
			}
		}
		clear(s.toPointers)
		if len(out) > 0 {
			s.behindPointing = true
			return small(map[string]any{"type": "pointers", "pointers": out})
		}
	}
	for len(s.toImages) > 0 {
		img := r.d.images[s.toImages[0]]
		s.toImages = s.toImages[1:]
		if img != nil && img.shown {
			return &outgoing{binary: true, write: func(w io.Writer) error { return send(w, img) }}
		}
	}
	return nil
}

func (s *Session) mayName() string {
	switch {
	case s.may == sessions.Change:
		return "change"
	case s.onlyWatches():
		return "watch"
	}
	return "view"
}

// send writes an image's file to a connection, a buffer at a time.
func send(w io.Writer, img *image) error {
	f, err := os.Open(img.path)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(w, f)
	return err
}

// quieten has the room know that they may only watch from now on. Lost cannot: it may come before they are in the room.
func (s *Session) quieten() {
	s.mu.Lock()
	now := s.toQuiet
	s.toQuiet = false
	s.mu.Unlock()
	if now {
		s.room.quiet(s)
	}
}

// write sends what there is to send until the session ends.
func (s *Session) write(ctx context.Context) {
	for {
		s.quieten()
		out := s.next()
		if out == nil {
			select {
			case <-s.wake:
				continue
			case <-ctx.Done():
				return
			}
		}
		sending, cancel := context.WithTimeout(ctx, takeMost)
		err := s.conn.Write(sending, out.binary, out.write)
		cancel()
		if err != nil {
			return
		}
		if out.last != "" {
			s.conn.Close(out.last) // properly, while the reader still reads: cut off, the message could be lost
			return
		}
	}
}

func (s *Session) ping(ctx context.Context) {
	every := time.NewTicker(pingEvery)
	defer every.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-every.C:
		}
		waiting, cancel := context.WithTimeout(ctx, takeMost)
		err := s.conn.Ping(waiting)
		cancel()
		if err != nil {
			return
		}
	}
}

// read takes what the browser sends until the connection ends.
func (s *Session) read(ctx context.Context) {
	p := pace{at: time.Now()}
	for {
		binary, message, err := s.conn.Read(ctx)
		if err != nil {
			return
		}
		in := &tally{r: message}
		if binary {
			err = s.takeImage(in)
		} else {
			err = s.takeText(in)
		}
		if err != nil {
			s.end(BadMessage)
			return
		}
		// Whatever is left of it, which is mostly nothing.
		if n, err := in.Read(make([]byte, 1)); n > 0 || err == nil {
			_, err = io.Copy(io.Discard, in)
			if err != nil {
				return
			}
		} else if err != io.EOF {
			return
		}
		if !p.wait(ctx, in.n) {
			return
		}
	}
}

func (s *Session) takeText(in io.Reader) error {
	b, err := io.ReadAll(io.LimitReader(in, int64(s.rooms.lim.Message)+1))
	if err != nil {
		return nil // the connection ended
	}
	if len(b) > s.rooms.lim.Message {
		return errTooLong
	}
	m, err := readMessage(b)
	if err != nil {
		return err
	}
	switch m.kind {
	case "change":
		s.room.change(s, m)
	case "want":
		s.want(m.images)
	case "got":
		s.got(m.of)
	case "pointer":
		s.room.point(s, m)
	case "follow":
		s.room.follow(s, m.id)
	case "view":
		s.room.view(s, m.view)
	}
	return nil
}

// takeImage takes an image into a file on the Drive's disk as it comes, and answers it.
func (s *Session) takeImage(in io.Reader) error {
	if !s.mayChange() {
		s.answered("")
		return nil
	}
	scan := newScanner(in)
	img, err := readImage(scan, s.rooms.dir, s.rooms.lim.Image)
	if err == nil {
		if err = scan.end(); err != nil {
			img.remove()
		}
	}
	var disk *diskError
	switch {
	case errors.Is(err, errTooLong):
		s.answered(whyFull)
	case errors.As(err, &disk):
		s.rooms.log.Error("an image of a drawing could not be kept", "error", err)
		s.answered(whyFailed)
	case errors.Is(err, errNotJSON):
		return err
	case err != nil: // the connection ended
	case !img.shown:
		img.remove()
		s.answered(whyInvalid)
	default:
		s.answered(s.room.addImage(s, img))
	}
	return nil
}

// pace keeps a connection within its rates (bytesRate, messagesRate).
type pace struct {
	at time.Time // when what was sent so far is all worked off
}

// wait counts a message of n bytes, and waits until the connection is within its rates. It is false when ctx ended.
func (p *pace) wait(ctx context.Context, n int64) bool {
	now := time.Now()
	if p.at.Before(now) {
		p.at = now
	}
	p.at = p.at.Add(max(time.Second/messagesRate, time.Duration(n)*time.Second/bytesRate))
	ahead := p.at.Sub(now) - burstFor
	if ahead <= 0 {
		return true
	}
	select {
	case <-time.After(ahead):
		return true
	case <-ctx.Done():
		return false
	}
}
