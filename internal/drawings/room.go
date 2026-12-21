package drawings

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"github.com/neonjelly-co/superit-drive/internal/text"
)

const (
	// loadMost and saveMost are how long reading and writing a drawing's file may take.
	loadMost = 2 * time.Minute
	saveMost = 5 * time.Minute
	// closingRetry is how soon a save that failed is tried again while the Drive stops.
	closingRetry = time.Second
	// deletedFor is how long a room at least remembers a deleted element while there is space for it (forgetDeleted).
	deletedFor = time.Hour
	// imageWait is how long a save waits for an image that an element shows and that is not here yet, and maxMissing for
	// how many at most.
	imageWait  = time.Minute
	maxMissing = 1000
	// maxEditors is how many of those who changed the drawing a room remembers, to save it as one who still may.
	maxEditors = 20
)

// room is one open drawing. Its goroutine (run) reads the file, saves it when it is time, and ends when nobody is there
// and nothing is left to save. Everything else happens on the goroutines of those in it, with mu held for a moment.
type room struct {
	rooms *Rooms
	key   Key
	// ready is closed when the file was read, or could not be (over says why).
	ready chan struct{}
	// wake has run look again at what is to be done.
	wake chan struct{}

	mu sync.Mutex // after Rooms.mu, and before a session's
	d  *drawing
	// over is why the room does not go on, or "" while it does.
	over Reason
	// ended is set when run is done: nobody gets in any more.
	ended bool
	// places counts those in the room, and those on their way in while the file is read; members are the first.
	places  int
	members map[*Session]struct{}
	// editors are those who changed the drawing, the last one first: it is saved as the first of them who still may.
	editors []*Session

	// name is the file's, as it was seen last.
	name string
	// changed is the time the storage has for the file as the room read or saved it last, and held is what it holds
	// then. A save replaces only that.
	changed time.Time
	held    written
	// line is the drawing's history (lines.go).
	line string
	// looked is when the file was looked at last, for what something else did to it.
	looked time.Time
	// beside is set when something else has written the file: the room is over, but for what it still has to save.
	beside *beside
	// version counts the changes, and saved is the count that the file holds.
	version, saved uint64
	// first and last are when the first change and the last one came that no save has begun with.
	first, last time.Time
	// again is when to try after a save that failed, tries how many failed one after the other, and why the last did.
	again time.Time
	tries int
	why   string
	// unsure is what was being written when a save failed without the storage saying so: it may be there all the same.
	unsure *written
	// kept is when the last save that went well began: the file has every change from before.
	kept time.Time
	// missing are images that a change showed and that are not here, with the time until which they are waited for.
	missing map[string]time.Time
	// closing is set when the Drive stops: everything is saved at once.
	closing bool
	// joins counts everyone who ever joined, and persons gives each person a number of the room's own.
	joins   int64
	who     int64
	persons map[string]int64
	// outsiders is how many of the places are guests' and visitors'. While there are any, and until what they drew is
	// saved, the room counts as theirs (outside); if their share has no room for it, for the reason in shut, they are
	// not let in.
	outsiders int
	outside   bool
	shut      Reason
}

// maxPersons is how many people a room knows, those who left included, before it forgets who left.
const maxPersons = 1000

// written is what a save wrote.
type written struct {
	size int64
	sum  [sha256.Size]byte
}

// beside is what a room had when its file was replaced, which it saves as another file.
type beside struct {
	copy copied
	at   time.Time
	as   []*Session
	// name is what it was saved as, and why is why it was not, or not yet.
	name, why string
	tries     int
	done      bool
}

func newRoom(rs *Rooms, key Key, name string) *room {
	return &room{rooms: rs, key: key, name: name, looked: time.Now(), ready: make(chan struct{}), wake: make(chan struct{}, 1), places: 1,
		members: map[*Session]struct{}{}, missing: map[string]time.Time{}, persons: map[string]int64{}}
}

func stack() string { return string(debug.Stack()) }

// enter holds a place in the room. It is refused when the room has ended or is over. leave gives it back.
func (r *room) enter(outsider bool) Reason {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ended || r.over != "" || r.closing || r.beside != nil {
		return Restarting // it is ending at this moment: they come again
	}
	if outsider {
		if why := r.count(); why != "" {
			return why
		}
		r.outsiders++
	}
	r.places++
	return ""
}

// count counts the room as the outsiders', or says why it cannot be. Call it with mu held.
func (r *room) count() Reason {
	if r.outside {
		return ""
	}
	why := r.rooms.countOutside(r.takes())
	r.outside, r.shut = why == "", why
	return why
}

// uncount takes the room out of the outsiders' share. Call it with mu held.
func (r *room) uncount() {
	if r.outside {
		r.rooms.uncountOutside(r.takes())
		r.outside = false
	}
}

// takes is the memory and the disk that the room has. Call it with mu held.
func (r *room) takes() (memory, disk int64) {
	if r.d == nil {
		return 0, 0
	}
	return r.d.memory, r.d.disk
}

// leave gives back the place s had.
func (r *room) leave(s *Session) {
	r.rooms.mu.Lock()
	r.rooms.people--
	r.rooms.mu.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.places--
	if s.person.Outsider {
		if r.outsiders--; r.outsiders == 0 && r.version == r.saved {
			r.uncount()
		}
	}
	if _, joined := r.members[s]; joined {
		delete(r.members, s)
		r.unfollow(s)
		if whom := s.follows; whom != nil {
			s.follows = nil
			r.tellFollowed(whom)
		}
		r.tellPeople()
	}
	r.look()
}

func (r *room) look() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// close has the room save and end, because the Drive stops. Everyone is disconnected first: what they change from now
// on stays in their browser, which comes back with it.
func (r *room) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closing = true
	r.again = time.Time{}
	for s := range r.members {
		s.end(Restarting)
	}
	r.look()
}

// end closes the room for everyone in it, for good.
func (r *room) end(why Reason) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.over == "" {
		r.over = why
	}
	for s := range r.members {
		s.end(r.over)
	}
	r.look()
}

// run is the room's goroutine: it opens the drawing as person, and then saves it whenever it is time.
func (r *room) run(person Person) {
	defer r.rooms.running.Done()
	defer r.forget()
	func() {
		defer close(r.ready)
		if r.rooms.guarded("opening", r.key, func() { r.load(person) }) != nil {
			r.end(Broken)
		}
	}()
	for done := false; !done; {
		if r.rooms.guarded("saving", r.key, func() { done = r.step() }) != nil {
			if r.beside != nil {
				r.beside.done = true
			}
			r.end(Broken)
		}
	}
}

// forget takes the room out of the open ones, and its images off the disk.
func (r *room) forget() {
	rs := r.rooms
	rs.mu.Lock()
	defer rs.mu.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ended = true
	if rs.open[r.key] == r {
		delete(rs.open, r.key)
	}
	delete(rs.aside, r)
	r.uncount()
	if r.d != nil {
		r.d.remove()
		rs.take(-r.d.memory, -r.d.disk, false, false)
		r.d = nil
	}
}

// load reads the file. When it cannot, the room is over.
func (r *room) load(person Person) {
	ctx, cancel := context.WithTimeout(r.rooms.ctx, loadMost)
	defer cancel()
	d, changed, held, err := r.read(ctx, person)
	if err == nil {
		if err = r.holds(d, changed, held); err != nil {
			d.remove()
		}
	}
	if err == nil {
		if r.line, err = r.rooms.lines.of(r.key, held.sum); err != nil {
			r.noLine(err)
		}
		return
	}
	var disk *diskError
	why := Storage
	switch {
	case errors.Is(err, ErrDamaged):
		why = Damaged
	case errors.Is(err, ErrTooLarge):
		why = Large
	case errors.Is(err, ErrGone):
		why = Gone
	case errors.Is(err, ErrMayNot):
		why = NoAccess
	case errors.Is(err, ErrBusy):
		why = Busy
	case errors.As(err, &disk):
		why = Broken
		fallthrough
	default:
		r.rooms.log.Error("a drawing could not be opened", "place", r.key.Place, "item", r.key.Item, "error", err)
	}
	r.end(why)
}

// holds has the room hold the drawing it has read, if there is room for it: for outsiders, in their share. When only
// that has none, and there are members in the room too, it is theirs alone.
func (r *room) holds(d *drawing, changed time.Time, held written) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.outside {
		r.uncount()
		if why := r.rooms.countOutside(d.memory, d.disk); why == "" {
			r.outside = true
		} else if r.shut = why; r.places == r.outsiders {
			if why == Large {
				return ErrTooLarge
			}
			return ErrBusy
		}
	}
	// It is in the outsiders' share already, if it is to be.
	if !r.rooms.take(d.memory, d.disk, false, false) {
		if r.outside {
			r.rooms.uncountOutside(d.memory, d.disk)
			r.outside = false
		}
		return ErrBusy
	}
	r.d, r.changed, r.held = d, changed, held
	return nil
}

// noLine notes that the drawing's line could not be written. The drawing goes on: at worst somebody who was away when it
// closed is told that it was replaced.
func (r *room) noLine(err error) {
	r.rooms.log.Warn("a drawing's line could not be written into the data folder", "place", r.key.Place, "item", r.key.Item, "error", err)
}

func (r *room) read(ctx context.Context, person Person) (*drawing, time.Time, written, error) {
	release, err := r.rooms.turn(ctx)
	if err != nil {
		return nil, time.Time{}, written{}, ErrBusy
	}
	defer release()
	body, changed, err := person.Load(ctx)
	if err != nil {
		return nil, time.Time{}, written{}, err
	}
	defer body.Close()
	in := newSummed(body, 0, nil)
	d, err := readDrawing(in, r.rooms.dir, r.rooms.lim)
	if err == nil {
		if _, err = io.Copy(io.Discard, io.LimitReader(in, r.rooms.lim.File)); err != nil { // what is left: nothing, or spaces
			d.remove()
		}
	}
	return d, changed, written{in.n, in.sum()}, err
}

// step waits until something is to be done, and does it. It says whether the room is at its end.
func (r *room) step() (done bool) {
	if r.beside != nil && !r.beside.done {
		r.keepBeside()
		return false
	}
	r.mu.Lock()
	look := r.looked.Add(r.rooms.timing.Look)
	unsaved := r.version != r.saved
	due := r.due()
	leaving := r.over != "" || r.closing && !unsaved || r.places == 0 && (!unsaved || r.why == string(NoAccess))
	r.mu.Unlock()
	if leaving {
		return r.finish()
	}
	if unsaved && time.Until(due) <= 0 {
		r.save()
		return false
	}
	if time.Until(look) <= 0 {
		r.lookAtFile()
		return false
	}
	if unsaved && due.Before(look) {
		look = due
	}
	timer := time.NewTimer(time.Until(look))
	defer timer.Stop()
	select {
	case <-r.wake:
	case <-timer.C:
	case <-r.rooms.ctx.Done():
		r.end(Restarting) // the time to save in is over
	}
	return false
}

// due is when the changes not saved yet are to be: Quiet after the last one, but Latest after the first one however
// many follow; a little later while an image is on its way; at once when nobody is there or the Drive stops; and after a
// save that failed, when it is tried again. Call it with mu held.
func (r *room) due() time.Time {
	due := r.last.Add(r.rooms.timing.Quiet)
	latest := r.first.Add(r.rooms.timing.Latest)
	if latest.Before(due) {
		due = latest
	}
	for _, until := range r.missing {
		if until.After(due) {
			due = until
		}
	}
	if latest = latest.Add(imageWait); latest.Before(due) {
		due = latest
	}
	if r.places == 0 || r.closing {
		due = time.Time{}
	}
	if r.again.After(due) {
		due = r.again
	}
	return due
}

// finish ends the room, unless somebody came in or something changed meanwhile.
func (r *room) finish() bool {
	rs := r.rooms
	rs.mu.Lock()
	defer rs.mu.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	unsaved := r.version != r.saved
	if r.over == "" && !r.closing && (r.places > 0 || (unsaved && r.why != string(NoAccess))) {
		return false
	}
	r.ended = true
	if unsaved {
		// Whoever was in it was told, and still has the drawing in their browser.
		rs.log.Error("a drawing's last changes could not be saved", "place", r.key.Place, "item", r.key.Item,
			"why", cmp.Or(string(r.over), r.why), "since", r.last.UTC().Format(time.RFC3339))
	}
	return true
}

// save writes the drawing as it is now to its file.
func (r *room) save() {
	at := r.start()
	ctx, cancel := context.WithTimeout(r.rooms.ctx, saveMost)
	defer cancel()
	// The storage is asked by the save too, just before the file is replaced. But only the time it was changed, which
	// is a whole second: here the length is compared as well.
	unchanged, err := r.unchanged(ctx, at.as)
	var changed time.Time
	var wrote *written
	if !errors.Is(err, ErrChanged) && !errors.Is(err, ErrGone) {
		// Whatever else is wrong, the save finds out.
		changed, wrote, err = r.write(ctx, at.as, at.copy, unchanged)
		if errors.Is(err, ErrChanged) { // something else wrote it just now: perhaps the same bytes
			if unchanged, err = r.unchanged(ctx, at.as); err == nil {
				changed, wrote, err = r.write(ctx, at.as, at.copy, unchanged)
			}
		}
	}
	switch {
	case errors.Is(err, ErrChanged):
		r.replaced()
	case errors.Is(err, ErrGone):
		r.end(Gone)
	default:
		r.wrote(at, changed, wrote, err)
	}
}

// saving is what a save begins with.
type saving struct {
	copy    copied
	version uint64
	first   time.Time
	began   time.Time
	// as are those it may be made as, the first one first.
	as []*Session
}

func (r *room) start() saving {
	r.mu.Lock()
	defer r.mu.Unlock()
	at := saving{copy: r.d.copy(), version: r.version, first: r.first, began: time.Now(), as: slices.Clone(r.editors)}
	r.first = time.Time{} // a change from now on is one that this save does not have
	clear(r.missing)      // and what has not come by now was waited for long enough
	for s := range r.members {
		if s.mayChange() && !slices.Contains(at.as, s) {
			at.as = append(at.as, s)
		}
	}
	return at
}

// wrote notes how a save ended: well, or with an error after which it is tried again.
func (r *room) wrote(at saving, changed time.Time, wrote *written, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	defer r.tellSaved()
	if err == nil {
		r.changed, r.held, r.saved, r.kept = changed, *wrote, at.version, at.began
		r.forgetDeleted(time.Now().Add(-deletedFor))
		r.again, r.tries, r.why, r.unsure = time.Time{}, 0, "", nil
		if r.outsiders == 0 && r.version == r.saved {
			r.uncount()
		}
		return
	}
	r.why = whySaving(err)
	if wrote != nil {
		r.unsure = wrote
	}
	r.first = at.first
	wait := r.rooms.timing.RetryMost
	if r.tries < 10 {
		wait = min(wait, r.rooms.timing.Retry<<r.tries)
	}
	if r.closing {
		wait = min(wait, closingRetry)
	}
	r.tries++
	r.again = time.Now().Add(wait)
	if r.tries == 1 {
		r.rooms.log.Warn("a drawing could not be saved; it is tried again", "place", r.key.Place, "item", r.key.Item, "error", err)
	}
}

// whySaving is a save's error as the people in the room are told it.
func whySaving(err error) string {
	switch {
	case errors.Is(err, ErrFull):
		return whyFull
	case errors.Is(err, ErrMayNot):
		return string(NoAccess)
	case errors.Is(err, ErrBusy):
		return string(Busy)
	}
	return string(Storage)
}

// write saves c as the first of those in as who still may. wrote is what it wrote whole, also when the storage did not
// say whether it took it.
func (r *room) write(ctx context.Context, as []*Session, c copied, unchanged time.Time) (changed time.Time, wrote *written, err error) {
	release, err := r.rooms.turn(ctx)
	if err != nil {
		return time.Time{}, nil, ErrBusy
	}
	defer release()
	err = ErrMayNot
	for _, s := range as {
		body := c.reader()
		var whole *written
		// Until the save is known to have ended well, the file is as it was, or as it will be.
		out := newSummed(body, c.size, func(now sum) {
			whole = &written{size: c.size, sum: now}
			sums := []sum{r.held.sum, now}
			if r.unsure != nil {
				sums = append(sums, r.unsure.sum)
			}
			r.setLine(sums...)
		})
		changed, err = s.person.Save(ctx, out, c.size, unchanged)
		_ = body.Close()
		if errors.Is(err, ErrMayNot) {
			continue
		}
		if err == nil && whole == nil {
			err = errors.New("the save ended before the file was read to its end")
		}
		if err == nil {
			r.setLine(whole.sum)
		}
		if err == nil || whySaving(err) == string(Storage) {
			wrote = whole
		}
		return changed, wrote, err
	}
	return time.Time{}, nil, err
}

func (r *room) setLine(sums ...sum) {
	if err := r.rooms.lines.write(r.key, r.line, sums...); err != nil {
		r.noLine(err)
	}
}

// lookAtFile looks whether something else did anything to the file, which an idle room would not see otherwise.
func (r *room) lookAtFile() {
	ctx, cancel := context.WithTimeout(r.rooms.ctx, loadMost)
	defer cancel()
	r.mu.Lock()
	r.looked = time.Now()
	as := r.everyone()
	r.mu.Unlock()
	switch _, err := r.unchanged(ctx, as); {
	case errors.Is(err, ErrChanged):
		r.replaced()
	case errors.Is(err, ErrGone):
		r.end(Gone)
	}
}

// everyone is those who changed the drawing, the last one first, and all who are there. Call it with mu held.
func (r *room) everyone() []*Session {
	all := slices.Clone(r.editors)
	for s := range r.members {
		if !slices.Contains(all, s) {
			all = append(all, s)
		}
	}
	return all
}

// unchanged looks at the file as the first of those in as who still may. When it is what the room read or wrote last it
// returns the time that the storage has for it. When something else wrote it, it is ErrChanged: not when it wrote the
// same bytes again, and not when it was the room itself, in a save that the storage did not answer.
func (r *room) unchanged(ctx context.Context, as []*Session) (time.Time, error) {
	release, err := r.rooms.turn(ctx)
	if err != nil {
		return r.changed, ErrBusy
	}
	defer release()
	err = ErrMayNot
	for _, s := range as {
		var seen Seen
		if seen, err = s.person.Look(ctx); errors.Is(err, ErrMayNot) {
			continue
		} else if err != nil {
			break
		}
		r.named(seen.Name)
		if seen.Size == r.held.size && seen.Changed.Unix() == r.changed.Unix() {
			return r.changed, nil
		}
		var body io.ReadCloser
		var changed time.Time
		if body, changed, err = s.person.Load(ctx); err != nil {
			break
		}
		defer body.Close()
		is := newSummed(body, 0, nil)
		if _, err = io.Copy(io.Discard, io.LimitReader(is, r.rooms.lim.File+1)); err != nil {
			break
		}
		now := written{is.n, is.sum()}
		if now != r.held && (r.unsure == nil || now != *r.unsure) {
			return time.Time{}, ErrChanged
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		r.changed, r.held = changed, now
		return changed, nil
	}
	return r.changed, err
}

// named tells everyone when the file is called something else.
func (r *room) named(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if name == "" || name == r.name {
		return
	}
	r.name = name
	for s := range r.members {
		s.renamed()
	}
}

// replaced is what the room does when something else has written its file: it takes no more changes and never writes the
// file again. If anything was drawn since it opened, it saves what it has as another file beside it. Then everyone is
// told, and can open the drawing again, as it is now.
//
// All that was drawn since then counts, not only what was not saved yet: whatever wrote the file may have had an older
// one, and did not keep what it replaced.
func (r *room) replaced() {
	r.mu.Lock()
	b := &beside{at: time.Now(), as: r.everyone(), done: r.version == 0}
	if !b.done {
		b.copy = r.d.copy()
	}
	r.beside = b
	r.mu.Unlock()
	if b.done {
		r.end(Replaced)
	}
}

// besideTries is how often the copy is tried before everyone is told that it is not there yet.
const besideTries = 3

// keepBeside tries to save the room's copy, and waits before the next try. When it goes on failing, everyone is told, and
// the drawing can be opened again meanwhile.
func (r *room) keepBeside() {
	b := r.beside
	ctx, cancel := context.WithTimeout(r.rooms.ctx, saveMost)
	name, err := r.writeBeside(ctx, b)
	cancel()
	r.mu.Lock()
	closing := r.closing
	if err == nil {
		b.name, b.why, b.done = name, "", true
		r.saved = r.version
	} else {
		b.why = whySaving(err)
		b.tries++
		// Nobody may, or the file and its folder are gone: that does not pass.
		b.done = errors.Is(err, ErrMayNot) || errors.Is(err, ErrGone) || r.rooms.ctx.Err() != nil
		if b.done && errors.Is(err, ErrGone) {
			b.why = string(NoAccess)
		}
	}
	r.mu.Unlock()
	if err == nil {
		r.rooms.log.Info("a drawing was changed by something else while it was open; what was drawn is in a copy beside it",
			"place", r.key.Place, "item", r.key.Item)
	} else if b.tries == 1 || b.done {
		r.rooms.log.Warn("a drawing was changed by something else while it was open, and the copy of what was drawn could not be saved",
			"place", r.key.Place, "item", r.key.Item, "again", !b.done, "error", err)
	}
	if b.done || b.tries == besideTries || closing {
		r.rooms.putAside(r)
		r.end(Replaced)
	}
	if b.done {
		return
	}
	wait := min(r.rooms.timing.RetryMost, time.Second<<min(b.tries, 10))
	if closing {
		wait = closingRetry
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		select {
		case <-timer.C:
			return
		case <-r.rooms.ctx.Done():
			return
		case <-r.wake: // perhaps only somebody who left
			r.mu.Lock()
			hurry := r.closing && !closing
			r.mu.Unlock()
			if hurry {
				return
			}
		}
	}
}

// writeBeside saves the copy as the first of those who may put a file there.
func (r *room) writeBeside(ctx context.Context, b *beside) (name string, err error) {
	release, err := r.rooms.turn(ctx)
	if err != nil {
		return "", ErrBusy
	}
	defer release()
	err = ErrMayNot
	for _, s := range b.as {
		body := b.copy.reader()
		name, err = s.person.Beside(ctx, body, b.copy.size, b.at)
		_ = body.Close()
		if !errors.Is(err, ErrMayNot) {
			return name, err
		}
	}
	return "", err
}

type tally struct {
	r io.Reader
	n int64
}

func (t *tally) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	t.n += int64(n)
	return n, err
}

// state is what the people in the room are told of the file. Call it with mu held.
func (r *room) state() (state, why string) {
	switch {
	case r.version == r.saved:
		return "saved", ""
	case r.tries > 0:
		return "failed", r.why
	}
	return "waiting", ""
}

// tellSaved tells everyone whether the file has everything. Call it with mu held.
func (r *room) tellSaved() {
	state, why := r.state()
	for s := range r.members {
		s.saved(state, why)
	}
}

// join makes s a member, to whom the whole drawing is sent first. It says why not when the room is over.
func (r *room) join(s *Session) Reason {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.over != "":
		return r.over
	case r.closing || r.d == nil || r.beside != nil:
		return Restarting
	case s.person.Outsider && !r.outside:
		return r.shut
	}
	if s.person.File != r.name {
		r.looked = time.Time{} // it was renamed, before they opened it or since
		r.look()
	}
	r.members[s] = struct{}{}
	r.joins++
	s.number = r.joins
	if s.who = r.persons[s.person.ID]; s.who == 0 {
		if len(r.persons) >= maxPersons { // a visitor is somebody new each time they open it
			clear(r.persons)
			for s := range r.members {
				r.persons[s.person.ID] = s.who
			}
		}
		r.who++
		s.who = r.who
		r.persons[s.person.ID] = s.who
	}
	s.mu.Lock()
	s.quiet = s.onlyWatches()
	s.mu.Unlock()
	s.joined()
	r.tellPeople()
	return ""
}

// tellPeople tells everyone who is there. Call it with mu held.
func (r *room) tellPeople() {
	for s := range r.members {
		s.peopleChanged()
	}
}

// people are those who are there, in the order they came, with their names in lang. Call it with mu held.
func (r *room) people(lang text.Lang) []personOut {
	people := make([]personOut, 0, len(r.members))
	for s := range r.members {
		people = append(people, personOut{ID: s.number, Who: s.who, Name: s.person.Name(lang), Watches: s.quiet})
	}
	slices.SortFunc(people, func(a, b personOut) int { return cmp.Compare(a.ID, b.ID) })
	return people
}

// point notes where a person points and what they have selected, and passes it on. It is no change to the drawing:
// nothing is saved for it.
func (r *room) point(from *Session, m *fromBrowser) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, in := r.members[from]; !in || from.quiet {
		return
	}
	from.at = m.at
	if m.selected != nil {
		from.selected = *m.selected
	}
	r.tellPointer(from, m.selected != nil)
}

// tellPointer tells the others where s points. Call it with mu held.
func (r *room) tellPointer(from *Session, selected bool) {
	for s := range r.members {
		if s != from {
			s.pointed(from, selected)
		}
	}
}

// quiet makes s one who only watches: what the others see of them but their name goes, and nobody follows them.
func (r *room) quiet(s *Session) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, in := r.members[s]; !in || s.quiet {
		return
	}
	s.quiet, s.at, s.selected = true, nil, []string{}
	r.tellPointer(s, true)
	r.unfollow(s)
	r.tellPeople()
}

// follow has s follow the window with that number, or nobody when nobody there can be followed by it.
func (r *room) follow(s *Session, number int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, in := r.members[s]; !in {
		return
	}
	var whom *Session
	for m := range r.members {
		if m.number == number && m != s && !m.quiet {
			whom = m
		}
	}
	before := s.follows
	if whom == before {
		return
	}
	s.follows = whom
	// Whoever is followed may follow somebody too, and so on. If that comes back to s, the one who follows s stops: each
	// would only see what they show already, a little further away each time.
	for m := whom; m != nil; m = m.follows {
		if m.follows == s {
			m.follows = nil
			m.unfollowed(s.number)
		}
	}
	for _, m := range []*Session{before, whom, s} {
		if m != nil {
			r.tellFollowed(m)
		}
	}
	if whom != nil {
		s.viewed()
	}
}

// unfollow has nobody follow s any more. Their pages know it: s has left, or only watches. Call it with mu held.
func (r *room) unfollow(s *Session) {
	for m := range r.members {
		if m.follows == s {
			m.follows = nil
		}
	}
	r.tellFollowed(s)
}

// tellFollowed tells s whether anybody follows it, if that is another than before. Call it with mu held.
func (r *room) tellFollowed(s *Session) {
	followed := false
	for m := range r.members {
		followed = followed || m.follows == s
	}
	if followed == s.followed {
		return
	}
	s.followed, s.view = followed, nil
	s.followedChanged()
}

// view notes what part of the drawing a window shows, and passes it on to those who follow it.
func (r *room) view(from *Session, v *view) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if v == nil || !from.followed {
		return
	}
	from.view = v
	for s := range r.members {
		if s.follows == from {
			s.viewed()
		}
	}
}

// change puts what from sent into the drawing, and passes it on. What the person may not change, or the drawing has a
// newer copy of, stays as it is.
func (r *room) change(from *Session, m *fromBrowser) {
	r.mu.Lock()
	defer r.mu.Unlock()
	refused := m.refused
	if r.over != "" || r.closing || r.d == nil || r.beside != nil {
		return // they are being told
	}
	if !from.mayChange() {
		from.taken(m.n, r.notTheirs(m))
		return
	}
	var came, moved []*element
	spared := false
	full := func(old *element, more int64) bool {
		return old == nil && len(r.d.elements) >= r.rooms.lim.Elements || more > 0 && r.d.memory+more > r.rooms.lim.Memory
	}
	for _, e := range m.elements {
		old := r.d.elements[e.id]
		if old != nil && !e.newer(old) {
			if e.version != old.version || e.nonce != old.nonce {
				from.behind(e.id) // they may not have seen it yet
			}
			continue
		}
		more := e.size()
		if old != nil {
			more -= old.size()
		}
		if full(old, more) && !spared {
			spared = true
			r.forgetDeleted(time.Now())
		}
		if full(old, more) || !r.rooms.take(more, 0, r.outside, from.person.Outsider) {
			refused = append(refused, refusal{e.id, whyFull})
			continue
		}
		if e.deleted {
			e.gone = time.Now().UnixNano()
		}
		r.d.memory += more
		r.d.elements[e.id] = e
		came = append(came, e)
		if old == nil || old.index != e.index {
			moved = append(moved, e)
		}
		if e.image != "" && !e.deleted && r.d.images[e.image] == nil {
			from.lacks(e.image)
			if _, waits := r.missing[e.image]; !waits && len(r.missing) < maxMissing {
				r.missing[e.image] = time.Now().Add(imageWait)
			}
		}
	}
	settled, more := r.d.settle(moved)
	r.d.memory += more
	r.rooms.count(more, r.outside)
	for _, e := range settled {
		from.behind(e.id)
	}
	changed := make([]string, len(came))
	for i, e := range came {
		changed[i] = e.id
	}
	settings := false
	for _, f := range m.settings {
		r.d.settings = setField(r.d.settings, f.key, f.raw)
		settings = true
	}
	from.taken(m.n, refused)
	if len(changed) == 0 && !settings {
		return
	}
	for s := range r.members {
		if s != from {
			s.changed(changed, settings)
		}
	}
	r.edited(from)
}

// forgetDeleted forgets the elements that were deleted before before, once the file does not have them any more either
// and everyone in the room has been told. A deleted element is kept until then, because someone may come back with a
// copy from before, which would be a new shape to a room that knows nothing of it. After that such a copy is found out
// by the browser itself (web/src/drawings/connection.ts), but for one that was deleted before any save had it.
// Call it with mu held.
func (r *room) forgetDeleted(before time.Time) {
	if r.kept.IsZero() {
		return
	}
	if r.kept.Before(before) {
		before = r.kept
	}
	for id, e := range r.d.elements {
		if !e.deleted || e.gone >= before.UnixNano() {
			continue
		}
		told := true
		for s := range r.members {
			told = told && !s.untold(id)
		}
		if told {
			delete(r.d.elements, id)
			r.d.memory -= e.size()
			r.rooms.count(-e.size(), r.outside)
		}
	}
}

// forgetImages forgets the images that no element shows, the deleted ones included, that a room still knows. When one
// is wanted again after all, the browser that shows it is asked for it. Call it with mu held.
func (r *room) forgetImages() {
	used := map[string]bool{}
	for _, e := range r.d.elements {
		used[e.image] = true
	}
	for id, img := range r.d.images {
		if !used[id] {
			r.d.drop(img)
			r.rooms.take(0, -img.size, r.outside, false)
		}
	}
}

// notTheirs refuses what a person who may only watch sent: it may have been on its way when they became one, and they
// are to know that it is lost. What the drawing has already is not, so that sending it again tells them nothing wrong.
func (r *room) notTheirs(m *fromBrowser) []refusal {
	refused := m.refused
	for _, e := range m.elements {
		if old := r.d.elements[e.id]; old == nil || e.newer(old) {
			refused = append(refused, refusal{e.id, whyView})
		}
	}
	if len(m.settings) > 0 {
		refused = append(refused, refusal{"", whyView})
	}
	return refused
}

// edited notes that the drawing is no longer what the file holds, and who did it. Call it with mu held.
func (r *room) edited(by *Session) {
	r.version++
	r.last = time.Now()
	if r.first.IsZero() {
		r.first = r.last
	}
	if len(r.editors) == 0 || r.editors[0] != by {
		if i := slices.Index(r.editors, by); i > 0 {
			r.editors = slices.Delete(r.editors, i, i+1)
		}
		r.editors = slices.Insert(r.editors, 0, by)
		if len(r.editors) > maxEditors {
			r.editors = slices.Delete(r.editors, maxEditors, len(r.editors))
		}
	}
	r.tellSaved()
	r.look()
}

// shows says whether an element that is not deleted shows an image. Call it with mu held.
func (r *room) shows(image string) bool {
	for _, e := range r.d.elements {
		if e.image == image && !e.deleted {
			return true
		}
	}
	return false
}

// addImage takes an image that from sent, and has it sent to those who asked for it. One the drawing has already is
// the same one: an image's id says what is in it.
func (r *room) addImage(from *Session, img *image) (why string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.over != "" || r.closing || r.d == nil || !from.mayChange() {
		img.remove()
		return "" // they are being told, or know
	}
	if r.d.images[img.id] != nil {
		img.remove()
		return ""
	}
	if r.d.disk+img.size > r.rooms.lim.File {
		r.forgetDeleted(time.Now())
		r.forgetImages()
	}
	if r.d.disk+img.size > r.rooms.lim.File || !r.rooms.take(0, img.size, r.outside, from.person.Outsider) {
		img.remove()
		return whyFull
	}
	r.d.images[img.id] = img
	r.d.disk += img.size
	for s := range r.members {
		s.arrived(img.id)
	}
	if _, waited := r.missing[img.id]; waited || r.shows(img.id) {
		delete(r.missing, img.id)
		r.edited(from) // it came after the element that shows it: the file has to have it
	}
	return ""
}
