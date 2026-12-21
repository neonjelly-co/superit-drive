// Package drawings runs the rooms in which people draw together: one for each drawing that somebody has open.
//
// A drawing is an ordinary .excalidraw file on the Drive storage, and that file is what counts. A room reads it when
// the first person opens it, and from then on is the only one that writes it: browsers send what changed, the room
// puts it together (Excalidraw's own rule, element.newer), passes it on, and saves the file. When the last person has
// left and everything is saved, the room is gone.
//
// This package knows nothing of HTTP, or of who may do what. The server (internal/server/drawings.go) brings each
// person, with how to read and save the file as them (Person), and their connection (Conn). It decides again on each
// save whether the person still may. The messages are in message.go, a person's side of a room in session.go, the
// room's own in room.go, and the file in file.go.
//
// Memory is short (the Drive runs in 64 MiB, transfers included), so a room holds each element's text once, whoever it
// is being sent to, and what a slow connection has not been sent yet only by name: when it can take more, it gets the
// elements as they are then. Images are never in memory, but on the Drive's disk while the room is open.
package drawings

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/neonjelly-co/superit-drive/internal/text"
)

// Key names a drawing: the file's place and id, which renaming and moving it within its place do not change. A copy of
// it has another.
type Key struct{ Place, Item int64 }

// Limits are what drawings may take. Those at once, for all rooms together, are what a Drive in 64 MiB has room for
// beside its transfers, of which fewer are let go then (transfers.SpareForDrawings): test/memory measures it.
type Limits struct {
	// File is the longest file that is opened, images included, and as much as a room's images may take on disk.
	File int64
	// Memory is what one drawing's elements may take, and Elements how many there may be, the deleted ones a room still
	// knows of included.
	Memory   int64
	Elements int
	// Message is the longest message with elements, and Image the longest with an image.
	Message int
	Image   int64
	// Rooms is how many drawings may be open at once, and People in how many windows, all drawings together; AllMemory
	// and AllDisk are what all of them may take together.
	Rooms, People      int
	AllMemory, AllDisk int64
	// Outsiders is what drawings may take that a guest or a visitor has open. The rest is for members alone, so that
	// however many outsiders come, and whatever they open, a member can open a drawing.
	Outsiders Share
}

// Share is a part of what all drawings may take together. How many windows outsiders have is for whoever lets them in
// to count (sessions.Limits).
type Share struct {
	Rooms        int
	Memory, Disk int64
}

// DefaultLimits are the Drive's.
var DefaultLimits = Limits{File: 64 << 20, Memory: 6 << 20, Elements: 20_000, Message: 1 << 20, Image: 8 << 20,
	Rooms: 16, People: 50, AllMemory: 8 << 20, AllDisk: 512 << 20,
	Outsiders: Share{Rooms: 8, Memory: 4 << 20, Disk: 256 << 20}}

// Timing is when a room saves.
type Timing struct {
	// Quiet is how long after the last change, and Latest how long after the first one not saved yet, however busy the
	// drawing is.
	Quiet, Latest time.Duration
	// Retry is how long after a save that failed the next is tried; each further one waits twice as long, up to
	// RetryMost.
	Retry, RetryMost time.Duration
	// Look is how often the file is looked at, for what something else did to it.
	Look time.Duration
}

// DefaultTiming is the Drive's.
var DefaultTiming = Timing{Quiet: 10 * time.Second, Latest: time.Minute, Retry: 5 * time.Second, RetryMost: time.Minute, Look: time.Minute}

// Errors of a Person's Load and Save that a room acts on. Any other is the storage not answering: it is tried again.
var (
	// ErrGone: there is no such file any more, or it is in the trash.
	ErrGone = errors.New("the drawing is gone")
	// ErrChanged: the file on the storage is not the one the room read or saved last. Nothing was written.
	ErrChanged = errors.New("the drawing was changed outside its room")
	// ErrMayNot: this person may not do it (any more).
	ErrMayNot = errors.New("the person may not do this with the drawing")
	// ErrFull: the storage has no room.
	ErrFull = errors.New("the storage is full")
	// ErrBusy: the file, or every way to it, is in use at the moment.
	ErrBusy = errors.New("the drawing is busy")
)

// A Person is someone who opens a drawing, and what they do with its file: each is done as them, and decided again
// when it is done.
type Person struct {
	// File is the file's name as it was when they opened it.
	File string
	// ID is who they are, the same in each of their windows. Nobody is told.
	ID string
	// Outsider is true for a guest or a visitor, whose drawings have to fit in Limits.Outsiders. Visitor is true for
	// whoever came with a public link: they are told nothing of any other file.
	Outsider, Visitor bool
	// Name is what the others in the drawing are told they are called, in the language of whoever is told; Lang is
	// their own language, in which they are told the others'.
	Name func(text.Lang) string
	Lang text.Lang
	// Load opens the file, and says when it was changed last.
	Load func(ctx context.Context) (body io.ReadCloser, changed time.Time, err error)
	// Save replaces the file with body, of size bytes, if it is still the one changed at unchanged, and says when it is
	// changed now.
	Save func(ctx context.Context, body io.Reader, size int64, unchanged time.Time) (changed time.Time, err error)
	// Look says what the file is called now, and what the storage has of it.
	Look func(ctx context.Context) (Seen, error)
	// Beside saves body as another file next to the drawing's, whose name says that it is what the room had at the
	// time given, and returns the name. ErrMayNot: this person may not put a file there.
	Beside func(ctx context.Context, body io.Reader, size int64, at time.Time) (name string, err error)
}

// Seen is a drawing's file as it is on the storage.
type Seen struct {
	Name    string
	Changed time.Time
	Size    int64
}

// Rooms are the open drawings. Use New.
type Rooms struct {
	dir    string
	lim    Limits
	timing Timing
	log    *slog.Logger
	// busy lets a few files be read or written at a time, so that many rooms at once do not take the memory and the
	// connections to the storage that transfers need.
	busy chan struct{}

	mu   sync.Mutex // before a room's
	open map[Key]*room
	// aside are rooms whose drawing was replaced, that nobody is in any more, and that still have to save what they had
	// beside it.
	aside  map[*room]struct{}
	lines  lines
	people int
	closed bool
	// memory and disk are what the open drawings take together, under a lock of their own (after a room's).
	taken        sync.Mutex
	memory, disk int64
	// outside is what those of them take that count as the outsiders' (room.outside).
	outside Share
	// running counts the rooms' goroutines.
	running sync.WaitGroup
	// ctx ends when the time to save in has run out.
	ctx  context.Context
	stop context.CancelFunc
}

// atOnce is how many files are read or written at a time.
const atOnce = 4

// New makes the register of open drawings, which keeps what it needs in dir: in images those of the drawings that are
// open, of which what an earlier Drive left is removed, and in lines what it wrote last (type lines).
func New(dir string, lim Limits, timing Timing, log *slog.Logger) (*Rooms, error) {
	lines := lines{filepath.Join(dir, "lines")}
	if err := lines.tidy(); err != nil {
		return nil, err
	}
	dir = filepath.Join(dir, "images")
	if err := os.RemoveAll(dir); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	ctx, stop := context.WithCancel(context.Background())
	return &Rooms{dir: dir, lim: lim, timing: timing, log: log, busy: make(chan struct{}, atOnce), open: map[Key]*room{}, aside: map[*room]struct{}{}, lines: lines,
		ctx: ctx, stop: stop}, nil
}

// Close saves every open drawing, and returns when all are, or when ctx ends. Everyone is disconnected first, told that
// the Drive restarts, and nobody is let in any more.
func (rs *Rooms) Close(ctx context.Context) {
	rs.mu.Lock()
	rs.closed = true
	for _, r := range rs.open {
		r.close()
	}
	for r := range rs.aside {
		r.close()
	}
	rs.mu.Unlock()
	done := make(chan struct{})
	go func() { rs.running.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
	rs.stop()
	// A save under way hears of it at once: what is still not saved is written to the log by its room.
	select {
	case <-done:
	case <-time.After(time.Second):
	}
}

// enter is the room of the drawing key, with one place in it held for whoever asks (room.leave gives it back): the one
// that is open, or a new one, which person's file is read for.
func (rs *Rooms) enter(key Key, person Person) (*room, Reason) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.closed {
		return nil, Restarting
	}
	if rs.people >= rs.lim.People {
		return nil, Busy
	}
	if r := rs.open[key]; r != nil {
		why := r.enter(person.Outsider)
		if why == "" {
			rs.people++
		}
		return r, why
	}
	if len(rs.open) >= rs.lim.Rooms {
		return nil, Busy
	}
	r := newRoom(rs, key, person.File)
	if person.Outsider {
		if why := r.count(); why != "" {
			return nil, why
		}
		r.outsiders++
	}
	rs.open[key] = r
	rs.people++
	rs.running.Add(1)
	go r.run(person)
	return r, ""
}

// putAside takes a room whose drawing was replaced out of the open ones, so that the drawing can be opened again.
func (rs *Rooms) putAside(r *room) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.open[r.key] == r {
		delete(rs.open, r.key)
	}
	rs.aside[r] = struct{}{}
}

// take counts what a room takes more (or less), and says no when all rooms together would take too much. outside is
// true when the room counts as the outsiders', and theirs when an outsider asks: their share is a limit for them only,
// so a member draws on beside them as long as there is room at all.
func (rs *Rooms) take(memory, disk int64, outside, theirs bool) bool {
	rs.taken.Lock()
	defer rs.taken.Unlock()
	if memory > 0 && rs.memory+memory > rs.lim.AllMemory || disk > 0 && rs.disk+disk > rs.lim.AllDisk ||
		theirs && (memory > 0 && rs.outside.Memory+memory > rs.lim.Outsiders.Memory || disk > 0 && rs.outside.Disk+disk > rs.lim.Outsiders.Disk) {
		return false
	}
	rs.add(memory, disk, outside)
	return true
}

// count counts memory that a room has taken, or given back, already.
func (rs *Rooms) count(memory int64, outside bool) {
	rs.taken.Lock()
	defer rs.taken.Unlock()
	rs.add(memory, 0, outside)
}

func (rs *Rooms) add(memory, disk int64, outside bool) {
	rs.memory += memory
	rs.disk += disk
	if outside {
		rs.outside.Memory += memory
		rs.outside.Disk += disk
	}
}

// countOutside counts a room that takes memory and disk already as the outsiders' too, unless their share has no room for
// it: then it says whether it ever has.
func (rs *Rooms) countOutside(memory, disk int64) (why Reason) {
	rs.taken.Lock()
	defer rs.taken.Unlock()
	share := rs.lim.Outsiders
	switch {
	case memory > share.Memory || disk > share.Disk:
		return Large
	case rs.outside.Rooms >= share.Rooms || rs.outside.Memory+memory > share.Memory || rs.outside.Disk+disk > share.Disk:
		return Busy
	}
	rs.outside.Rooms++
	rs.outside.Memory += memory
	rs.outside.Disk += disk
	return ""
}

func (rs *Rooms) uncountOutside(memory, disk int64) {
	rs.taken.Lock()
	defer rs.taken.Unlock()
	rs.outside.Rooms--
	rs.outside.Memory -= memory
	rs.outside.Disk -= disk
}

// turn waits until a file may be read or written.
func (rs *Rooms) turn(ctx context.Context) (release func(), err error) {
	select {
	case rs.busy <- struct{}{}:
		return func() { <-rs.busy }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// guarded does work, and turns a panic in it into an error: whatever goes wrong with one drawing, the Drive and the
// other drawings go on.
func (rs *Rooms) guarded(doing string, key Key, work func()) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("%s: %v", doing, p)
			rs.log.Error("something went wrong in a drawing's room; it is closed", "doing", doing, "place", key.Place,
				"item", key.Item, "error", fmt.Sprint(p), "stack", stack())
		}
	}()
	work()
	return nil
}

// newID is an id for an element that came without one of its own, as Excalidraw makes them.
func newID() string { return rand.Text()[:21] }
