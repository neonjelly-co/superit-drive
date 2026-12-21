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

	// changed is the time the storage has for the file as the room read or saved it last. A save replaces only that.
	changed time.Time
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
	persons map[string]int64
}

// written is what a save wrote.
type written struct {
	size int64
	sum  [sha256.Size]byte
}

func newRoom(rs *Rooms, key Key) *room {
	return &room{rooms: rs, key: key, ready: make(chan struct{}), wake: make(chan struct{}, 1), places: 1,
		members: map[*Session]struct{}{}, missing: map[string]time.Time{}, persons: map[string]int64{}}
}

func stack() string { return string(debug.Stack()) }

// enter holds a place in the room. It is refused when the room has ended or is over. leave gives it back.
func (r *room) enter() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ended || r.over != "" || r.closing {
		return false
	}
	r.places++
	return true
}

// leave gives back the place s had.
func (r *room) leave(s *Session) {
	r.rooms.mu.Lock()
	r.rooms.people--
	r.rooms.mu.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.places--
	if _, joined := r.members[s]; joined {
		delete(r.members, s)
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
	if r.d != nil {
		r.d.remove()
		rs.take(-r.d.memory, -r.d.disk)
		r.d = nil
	}
}

// load reads the file. When it cannot, the room is over.
func (r *room) load(person Person) {
	ctx, cancel := context.WithTimeout(r.rooms.ctx, loadMost)
	defer cancel()
	d, changed, err := r.read(ctx, person)
	if err == nil && !r.rooms.take(d.memory, d.disk) {
		d.remove()
		err = ErrBusy
	}
	if err == nil {
		r.mu.Lock()
		r.d, r.changed = d, changed
		r.mu.Unlock()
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

func (r *room) read(ctx context.Context, person Person) (*drawing, time.Time, error) {
	release, err := r.rooms.turn(ctx)
	if err != nil {
		return nil, time.Time{}, ErrBusy
	}
	defer release()
	body, changed, err := person.Load(ctx)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer body.Close()
	d, err := readDrawing(body, r.rooms.dir, r.rooms.lim)
	return d, changed, err
}

// step waits until something is to be done, and does it. It says whether the room is at its end.
func (r *room) step() (done bool) {
	r.mu.Lock()
	unsaved := r.version != r.saved
	due := r.due()
	leaving := r.over != "" || r.closing && !unsaved || r.places == 0 && (!unsaved || r.why == string(NoAccess))
	r.mu.Unlock()
	if leaving {
		return r.finish()
	}
	var timer <-chan time.Time
	if unsaved {
		wait := time.Until(due)
		if wait <= 0 {
			r.save()
			return false
		}
		t := time.NewTimer(wait)
		defer t.Stop()
		timer = t.C
	}
	select {
	case <-r.wake:
	case <-timer:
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
	changed, wrote, err := r.write(ctx, at.as, at.copy, at.unchanged)
	if errors.Is(err, ErrChanged) && at.unsure != nil {
		// Perhaps it is what the room itself wrote, when the storage did not answer.
		if since, ours := r.isThere(ctx, at.as, at.unsure); ours {
			changed, wrote, err = r.write(ctx, at.as, at.copy, since)
		}
	}
	switch {
	case errors.Is(err, ErrChanged):
		r.end(Replaced)
	case errors.Is(err, ErrGone):
		r.end(Gone)
	default:
		r.wrote(at, changed, wrote, err)
	}
}

// saving is what a save begins with.
type saving struct {
	copy      copied
	version   uint64
	first     time.Time
	began     time.Time
	unchanged time.Time
	unsure    *written
	// as are those it may be made as, the first one first.
	as []*Session
}

func (r *room) start() saving {
	r.mu.Lock()
	defer r.mu.Unlock()
	at := saving{copy: r.d.copy(), version: r.version, first: r.first, began: time.Now(), unchanged: r.changed, unsure: r.unsure,
		as: slices.Clone(r.editors)}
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
		r.changed, r.saved, r.kept = changed, at.version, at.began
		r.forgetDeleted(time.Now().Add(-deletedFor))
		r.again, r.tries, r.why, r.unsure = time.Time{}, 0, "", nil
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

// write saves c as the first of those in as who still may. wrote is what it wrote whole, when the storage did not say
// whether it took it.
func (r *room) write(ctx context.Context, as []*Session, c copied, unchanged time.Time) (changed time.Time, wrote *written, err error) {
	release, err := r.rooms.turn(ctx)
	if err != nil {
		return time.Time{}, nil, ErrBusy
	}
	defer release()
	err = ErrMayNot
	for _, s := range as {
		body := c.reader()
		sum := sha256.New()
		out := &tally{r: io.TeeReader(body, sum)}
		changed, err = s.person.Save(ctx, out, c.size, unchanged)
		_ = body.Close()
		if errors.Is(err, ErrMayNot) {
			continue
		}
		if err != nil && whySaving(err) == string(Storage) && out.n == c.size {
			wrote = &written{size: c.size, sum: [sha256.Size]byte(sum.Sum(nil))}
		}
		return changed, wrote, err
	}
	return time.Time{}, nil, err
}

// isThere says whether the file on the storage is what a save wrote, and when it was changed.
func (r *room) isThere(ctx context.Context, as []*Session, w *written) (changed time.Time, yes bool) {
	release, err := r.rooms.turn(ctx)
	if err != nil {
		return time.Time{}, false
	}
	defer release()
	for _, s := range as {
		body, changed, err := s.person.Load(ctx)
		if errors.Is(err, ErrMayNot) {
			continue
		}
		if err != nil {
			return time.Time{}, false
		}
		defer body.Close()
		sum := sha256.New()
		n, err := io.Copy(sum, io.LimitReader(body, w.size+1))
		return changed, err == nil && n == w.size && [sha256.Size]byte(sum.Sum(nil)) == w.sum
	}
	return time.Time{}, false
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
	case r.closing || r.d == nil:
		return Restarting
	}
	r.members[s] = struct{}{}
	r.joins++
	s.number = r.joins
	if s.who = r.persons[s.person.ID]; s.who == 0 {
		s.who = int64(len(r.persons)) + 1
		r.persons[s.person.ID] = s.who
	}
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
		people = append(people, personOut{ID: s.number, Who: s.who, Name: s.person.Name(lang)})
	}
	slices.SortFunc(people, func(a, b personOut) int { return cmp.Compare(a.ID, b.ID) })
	return people
}

// point notes where a person points and what they have selected, and passes it on. It is no change to the drawing:
// nothing is saved for it.
func (r *room) point(from *Session, m *fromBrowser) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, in := r.members[from]; !in {
		return
	}
	from.at = m.at
	if m.selected != nil {
		from.selected = *m.selected
	}
	for s := range r.members {
		if s != from {
			s.pointed(from, m.selected != nil)
		}
	}
}

// change puts what from sent into the drawing, and passes it on. What the person may not change, or the drawing has a
// newer copy of, stays as it is.
func (r *room) change(from *Session, m *fromBrowser) {
	r.mu.Lock()
	defer r.mu.Unlock()
	refused := m.refused
	if r.over != "" || r.closing || r.d == nil {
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
		if full(old, more) || !r.rooms.take(more, 0) {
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
	r.rooms.count(more)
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
			r.rooms.count(-e.size())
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
			r.rooms.take(0, -img.size)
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
	if r.d.disk+img.size > r.rooms.lim.File || !r.rooms.take(0, img.size) {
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
